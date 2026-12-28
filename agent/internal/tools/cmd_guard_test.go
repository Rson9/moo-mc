package tools

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestValidateAdminCommand(t *testing.T) {
	blocked := []string{
		"stop",
		"/op Moo_Agent",
		"minecraft:whitelist remove someone",
		"ban griefplayer",
		"kick player1",
		"reload",
		"datapack disable vanilla",
		"execute as @a run stop",
		"  /STOP  ",
		"OP Moo_Agent",
		"MINECRAFT:BAN griefplayer",
		"Execute As @a RUN Stop",
		"ReTuRn RuN sToP",
		"minecraft:execute as @a run minecraft:deop Moo_Agent",
		"ban_ip 1.2.3.4",
		"ban-ip 1.2.3.4",
		"pardon-ip 1.2.3.4",
		"save-off",
		"publish 25565",
		"transfer 127.0.0.1 25565",
		"perf start",
		"debug start",
		"jfr start",
		"forceload add 0 0",
		"execute as @a run",
		"return run",
		"",
		"   ",
		"/",
		"say hi\nstop",
		"say hi\rstop",
	}
	for _, cmd := range blocked {
		if ok, _ := ValidateAdminCommand(cmd); ok {
			t.Errorf("expected BLOCKED for %q, got allowed", cmd)
		}
	}

	allowed := []string{
		"data get block 311 66 -472 Items",
		"data get entity minorcell equipment",
		"execute if entity @e[type=minecraft:villager]",
		"time set day",
		"weather clear",
		"locate structure mineshaft",
		"setblock 304 67 -468 minecraft:torch",
		"fill 280 65 -490 320 75 -450 stone",
		"clone 0 0 0 10 10 10 20 20 20",
		"summon minecraft:cow 345 66 -468",
		"give player1 minecraft:torch 64",
		"tp player1 304 66 -468",
		"clear player1 minecraft:poppy",
		"kill @e[type=zombie,distance=..16]",
		"gamerule doDaylightCycle true",
		"minecraft:say hello",
		"return 1",
	}
	for _, cmd := range allowed {
		if ok, reason := ValidateAdminCommand(cmd); !ok {
			t.Errorf("expected ALLOWED for %q, got blocked (%s)", cmd, reason)
		}
	}
}

func TestValidateAdminCommandBypassAttempts(t *testing.T) {
	bypasses := []struct {
		name string
		cmd  string
	}{
		{"double_leading_slash", "//op Moo_Agent"},
		{"slash_after_execute_run", "execute as @a run /op Moo_Agent"},
		{"slash_after_return_run", "return run /stop"},
		{"deep_nested_execute_over_8", strings.Repeat("execute as @a run ", 9) + "stop"},
		{"score_holder_named_run", "execute if score run my_obj matches 1 run stop"},
		{"quoted_run_in_selector", `execute as @e[name="a run b"] run op Moo_Agent`},
	}
	for _, tc := range bypasses {
		t.Run(tc.name, func(t *testing.T) {
			if ok, _ := ValidateAdminCommand(tc.cmd); ok {
				t.Errorf("bypass succeeded: ValidateAdminCommand(%q) returned allowed, want blocked", tc.cmd)
			}
		})
	}
}

func TestPreviewFillCommand(t *testing.T) {
	w := newTestChunkWorld([2]int{0, 0})
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	stoneID := blockStateID("stone")
	chestID := blockStateID("chest")
	oreID := blockStateID("diamond_ore")
	if stoneID == 0 || chestID == 0 || oreID == 0 {
		t.Fatal("missing block state IDs")
	}

	// Build a small region at (1..2, 64..65, 1..2)
	ch.SetBlockState(1, 64, 1, stoneID)
	ch.SetBlockState(2, 64, 1, chestID)
	ch.SetBlockState(1, 65, 1, oreID)
	// (2, 65, 1) and z=2 are air

	tb := &Toolbox{World: w}

	// Reversed coords, target stone -> skips existing stone at (1,64,1), overwrites chest/ore/air (7 blocks), warns chest & ore
	res := tb.previewFillCommand("execute in minecraft:overworld run fill 2 65 2 1 64 1 minecraft:stone[foo=bar]")
	if res["previewable"] != true {
		t.Fatalf("expected previewable=true, got %+v", res)
	}
	if res["volume"] != 8 || res["affectedBlocks"] != 7 {
		t.Fatalf("unexpected volume/affected: %+v", res)
	}
	warn, _ := res["warning"].(string)
	if !strings.Contains(warn, "chest×1") || !strings.Contains(warn, "diamond_ore×1") {
		t.Fatalf("expected chest and diamond_ore warnings, got %q", warn)
	}

	// Filter with replace <block>
	repRes := tb.previewFillCommand("fill 1 64 1 2 65 2 air replace minecraft:diamond_ore[lit=true]")
	if repRes["previewable"] != true || repRes["affectedBlocks"] != 1 {
		t.Fatalf("expected replace filter affectedBlocks=1, got %+v", repRes)
	}

	// Namespaced /fill
	nsRes := tb.previewFillCommand("minecraft:fill 1 64 1 2 64 2 air")
	if nsRes["previewable"] != true {
		t.Errorf("expected minecraft:fill to be previewable, got %+v", nsRes)
	}

	// Relative coords -> not previewable
	relRes := tb.previewFillCommand("fill ~ ~ ~ ~2 ~2 ~2 stone")
	if relRes["previewable"] != false {
		t.Fatalf("expected relative coords previewable=false, got %+v", relRes)
	}

	// Oversized volume > 32768 -> not previewable
	bigRes := tb.previewFillCommand("fill 0 0 0 40 40 40 stone")
	if bigRes["previewable"] != false {
		t.Fatalf("expected oversized previewable=false, got %+v", bigRes)
	}

	// Too few args -> not previewable
	shortRes := tb.previewFillCommand("fill 0 0 0 1 1 1")
	if shortRes["previewable"] != false {
		t.Fatalf("expected short command previewable=false, got %+v", shortRes)
	}
}

func TestAfterAdminCmdCheck(t *testing.T) {
	rc, cmds, mu := startMockRCON(t, "pass", func(cmd string) string { return "" })
	w := newTestChunkWorld([2]int{0, 0})
	stoneID := blockStateID("stone")
	ch := w.Chunks[world.ChunkKey{X: 0, Z: 0}]
	// Safe floor at y=63 (standing y=64) across (0..3, 63, 0..3)
	for x := 0; x <= 3; x++ {
		for z := 0; z <= 3; z++ {
			ch.SetBlockState(x, 63, z, stoneID)
		}
	}
	// Put bot at safe (2.5, 64, 2.5)
	w.X, w.Y, w.Z = 2.5, 64.0, 2.5

	tb := &Toolbox{World: w, RCON: rc, Username: "Moo_Agent"}

	if inv, pos := tb.afterAdminCmdCheck("give moo_agent minecraft:diamond 1"); !inv || pos != nil {
		t.Fatalf("expected inv=true pos=nil for self give, got inv=%v pos=%v", inv, pos)
	}
	if inv, _ := tb.afterAdminCmdCheck("execute as @p run clear @p dirt"); !inv {
		t.Fatal("expected inv=true for execute ... run clear @p")
	}
	if inv, _ := tb.afterAdminCmdCheck("item replace entity @a hotbar.0 with apple"); !inv {
		t.Fatal("expected inv=true for item @a")
	}
	if inv, _ := tb.afterAdminCmdCheck("give OtherPlayer minecraft:diamond 1"); inv {
		t.Fatal("expected inv=false for other player give")
	}

	// Empty Username must NOT match arbitrary other-player commands via strings.Contains(cmd, "")
	tbNoUser := &Toolbox{World: w, Username: ""}
	if inv, _ := tbNoUser.afterAdminCmdCheck("give OtherPlayer minecraft:diamond 1"); inv {
		t.Errorf("empty tb.Username falsely matched OtherPlayer command in afterAdminCmdCheck")
	}

	// Suffocating TP triggers unstuck nudge
	ch.SetBlockState(1, 64, 1, stoneID)
	ch.SetBlockState(1, 65, 1, stoneID)
	w.X, w.Y, w.Z = 1.5, 64.0, 1.5
	inv, pos := tb.afterAdminCmdCheck("tp Moo_Agent 1 64 1")
	if inv || pos == nil {
		t.Fatalf("expected inv=false and non-nil unstuck pos, got inv=%v pos=%v", inv, pos)
	}
	mu.Lock()
	gotCmds := append([]string(nil), (*cmds)...)
	mu.Unlock()
	if len(gotCmds) != 1 || !strings.HasPrefix(gotCmds[0], "tp Moo_Agent ") {
		t.Fatalf("expected unstuck tp command, got %v", gotCmds)
	}
}

func TestRunAdminCmdDryRunBatchAndMockRCON(t *testing.T) {
	rc, cmds, mu := startMockRCON(t, "secret", func(cmd string) string {
		if strings.HasPrefix(cmd, "say @s") {
			return "No entity was found"
		}
		if strings.HasPrefix(cmd, "data get entity Moo_Agent Inventory") {
			return `Moo_Agent has the following entity data: [{Slot: 0b, count: 5, id: "minecraft:diamond"}]`
		}
		return "ok:" + cmd
	})
	w := newTestChunkWorld([2]int{0, 0})
	tb := &Toolbox{World: w, RCON: rc, Username: "Moo_Agent"}

	// Missing command
	if res := tb.RunAdminCmd(map[string]any{}); res["ok"] != false || res["reason"] != "missing_command" {
		t.Fatalf("expected missing_command, got %+v", res)
	}

	// Blocked command
	if res := tb.RunAdminCmd(map[string]any{"command": "execute as @a run op bad"}); res["ok"] != false || res["reason"] != "blocked_admin_command" {
		t.Fatalf("expected blocked_admin_command, got %+v", res)
	}

	// Dry run
	dry := tb.RunAdminCmd(map[string]any{"command": "fill 0 64 0 1 64 1 stone", "dry_run": true})
	if dry["ok"] != true || dry["dry_run"] != true {
		t.Fatalf("expected dry_run ok, got %+v", dry)
	}

	// RCON unavailable
	tbNoRcon := &Toolbox{World: w, Username: "Moo_Agent"}
	if res := tbNoRcon.RunAdminCmd(map[string]any{"command": "time set day"}); res["ok"] != false || res["reason"] != "rcon_unavailable" {
		t.Fatalf("expected rcon_unavailable, got %+v", res)
	}

	// Single command fast path: bare @s / @p are automatically rewritten to tb.Username so RCON never mis-targets another player
	single := tb.RunAdminCmd(map[string]any{"command": "/say @s hello"})
	if single["ok"] != true || single["command"] != "say Moo_Agent hello" {
		t.Fatalf("expected @s rewritten to Moo_Agent, got %+v", single)
	}
	tpSelf := tb.RunAdminCmd(map[string]any{"command": "tp @p 10 64 10"})
	if tpSelf["ok"] != true || tpSelf["command"] != "tp Moo_Agent 10 64 10" {
		t.Fatalf("expected @p rewritten to Moo_Agent, got %+v", tpSelf)
	}

	// Batch > maxBatchCommands (25 -> capped to 20) + give triggers inventory sync
	batchList := make([]any, 25)
	for i := 0; i < 25; i++ {
		batchList[i] = fmt.Sprintf("say msg%d", i)
	}
	batchList[0] = "give Moo_Agent diamond 5"
	batchRes := tb.RunAdminCmd(map[string]any{"commands": batchList})
	if batchRes["ok"] != true || batchRes["count"] != maxBatchCommands {
		t.Fatalf("expected batch count=%d, got %+v", maxBatchCommands, batchRes)
	}
	if inv := w.InvSummary(); inv["diamond"] != 5 {
		t.Fatalf("expected synced diamond=5 in inventory, got %+v", inv)
	}
	mu.Lock()
	totalExecuted := len(*cmds)
	mu.Unlock()
	// 1 (say @s) + 1 (tp @p) + 20 (batch) + 2 (Inventory + equipment sync) = 24
	if totalExecuted != 24 {
		t.Fatalf("expected 24 RCON commands executed, got %d", totalExecuted)
	}
}
