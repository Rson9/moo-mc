package tools

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const MaxAutoFillVolume = 256

var blockedRootCommands = map[string]bool{
	"kill":        true,
	"stop":        true,
	"ban":         true,
	"ban-ip":      true,
	"banlist":     true,
	"pardon":      true,
	"pardon-ip":   true,
	"kick":        true,
	"op":          true,
	"deop":        true,
	"whitelist":   true,
	"save-off":    true,
	"gamerule":    true,
	"reload":      true,
	"datapack":    true,
	"difficulty":  true,
	"worldborder": true,
	"forceload":   true,
	"publish":     true,
	"transfer":    true,
	"perf":        true,
	"debug":       true,
	"jfr":         true,
	"damage":      true,
	"ban_ip":      true,
}

var blockedBossEntities = map[string]bool{
	"wither":           true,
	"ender_dragon":     true,
	"warden":           true,
	"elder_guardian":   true,
	"tnt":              true,
	"end_crystal":      true,
	"fireball":         true,
	"wither_skull":     true,
	"lightning_bolt":   true,
	"ravager":          true,
}

// ValidateMayorCommand checks whether a Minecraft command is safe for the Mayor to run via RCON.
// Returns (allowed, reason). Unwraps nested `execute ... run <subcmd>` chains recursively.
func ValidateMayorCommand(raw string) (bool, string) {
	cmd := strings.TrimSpace(raw)
	cmd = strings.TrimPrefix(cmd, "/")
	if cmd == "" {
		return false, "empty_command"
	}
	if strings.ContainsAny(cmd, "\r\n") {
		return false, "multiline_command_not_allowed"
	}

	// Unwrap nested `execute ... run <subcmd>`
	fields := strings.Fields(cmd)
	for len(fields) > 0 && strings.EqualFold(stripNamespace(fields[0]), "execute") {
		runIdx := -1
		for i := 1; i < len(fields); i++ {
			if strings.EqualFold(fields[i], "run") {
				runIdx = i
				break
			}
		}
		if runIdx == -1 {
			// Pure `execute if ...` query (read-only) — safe!
			return true, ""
		}
		fields = fields[runIdx+1:]
	}
	if len(fields) == 0 {
		return false, "empty_subcommand"
	}

	root := strings.ToLower(stripNamespace(fields[0]))
	if blockedRootCommands[root] {
		return false, fmt.Sprintf("command '%s' is strictly forbidden", root)
	}

	// Protect minorcell from destructive/overwriting commands (`item replace`, `gamemode`, full `clear`, etc.).
	// Allow `tp minorcell ...` (so Mayor can bring minorcell home when asked) and targeted `clear minorcell <item>`.
	if len(fields) >= 2 {
		lowerAll := strings.ToLower(strings.Join(fields[1:], " "))
		switch root {
		case "clear":
			if strings.Contains(lowerAll, "@a") {
				return false, "cannot run 'clear' targeting @a"
			}
			if strings.Contains(lowerAll, "minorcell") && len(fields) < 3 {
				return false, "refusing full-inventory 'clear minorcell'; specify an exact item name"
			}
		case "tp", "teleport":
			if strings.Contains(lowerAll, "@a") {
				return false, "cannot teleport @a"
			}
		case "item", "gamemode", "effect", "xp", "experience", "attribute", "spectate":
			if strings.Contains(lowerAll, "minorcell") || strings.Contains(lowerAll, "@a") {
				return false, fmt.Sprintf("cannot run '%s' targeting minorcell or @a (prevents overwriting player gear/state)", root)
			}
		}
	}

	// Block boss / explosive summons
	if root == "summon" && len(fields) >= 2 {
		ent := strings.ToLower(stripNamespace(fields[1]))
		if blockedBossEntities[ent] {
			return false, fmt.Sprintf("summoning dangerous entity '%s' is forbidden", ent)
		}
	}

	// Cap `fill` volume so the Mayor cannot accidentally wipe buildings or terrain
	if root == "fill" && len(fields) >= 7 {
		vol, ok := parseFillVolume(fields[1:7])
		if !ok {
			return false, "fill requires explicit integer coordinates (no relative ~ in fill)"
		}
		if vol > MaxAutoFillVolume {
			return false, fmt.Sprintf("fill volume %d exceeds limit %d; ask minorcell before large terrain/building edits", vol, MaxAutoFillVolume)
		}
	}

	// Block `clone` (too easy to overwrite structures)
	if root == "clone" {
		return false, "clone is disabled for safety; ask minorcell before large structural copies"
	}

	return true, ""
}

func stripNamespace(s string) string {
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

func parseFillVolume(coords []string) (int, bool) {
	var vals [6]int
	for i := 0; i < 6; i++ {
		v, err := strconv.Atoi(coords[i])
		if err != nil {
			return 0, false
		}
		vals[i] = v
	}
	dx := int(math.Abs(float64(vals[3]-vals[0]))) + 1
	dy := int(math.Abs(float64(vals[4]-vals[1]))) + 1
	dz := int(math.Abs(float64(vals[5]-vals[2]))) + 1
	return dx * dy * dz, true
}

// RunMayorCmd executes a validated Minecraft command via RCON for the Mayor role.
func (tb *Toolbox) RunMayorCmd(args map[string]any) map[string]any {
	rawCmd := strings.TrimPrefix(strings.TrimSpace(strArg(args, "command")), "/")
	if rawCmd == "" {
		return map[string]any{"ok": false, "reason": "missing_command", "hint": "请传入 command 参数"}
	}
	if ok, reason := ValidateMayorCommand(rawCmd); !ok {
		return map[string]any{
			"ok":      false,
			"reason":  "blocked_by_policy",
			"detail":  reason,
			"command": rawCmd,
			"hint":    "该命令触发了镇长安全红线（如禁止 kill/服管/超大范围修改/直接修改 minorcell）。如确有必要请先用 chat 向 minorcell 说明并征得同意。",
		}
	}
	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法执行命令"}
	}
	resp := strings.TrimSpace(tb.RCON.ExecOne(rawCmd))
	return map[string]any{
		"ok":      true,
		"command": rawCmd,
		"output":  truncateRunes(resp, 1200),
	}
}
