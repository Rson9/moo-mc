package tools

import (
	"fmt"
	"strconv"
	"strings"
)

// blockedAdminCommands is the single minimal server-admin safety floor
// (preventing server shutdown, bans, OP/whitelist tampering, or datapack reloads).
// All other Minecraft commands are open to admin command execution.
var blockedAdminCommands = map[string]bool{
	"stop":      true,
	"ban":       true,
	"ban-ip":    true,
	"ban_ip":    true,
	"banlist":   true,
	"pardon":    true,
	"pardon-ip": true,
	"kick":      true,
	"op":        true,
	"deop":      true,
	"whitelist": true,
	"save-off":  true,
	"reload":    true,
	"datapack":  true,
	"publish":   true,
	"transfer":  true,
	"perf":      true,
	"debug":     true,
	"jfr":       true,
	"forceload": true,
}

// splitCmdTokens splits a Minecraft command string by whitespace while keeping quoted strings
// and [...] / {...} selector/NBT segments intact so keywords like "run" inside quotes/selectors
// are never mistaken for top-level command delimiters.
func splitCmdTokens(s string) []string {
	var tokens []string
	var cur strings.Builder
	inQuote := byte(0)
	bracketDepth := 0
	braceDepth := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			cur.WriteByte(c)
			if c == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '[':
			bracketDepth++
			cur.WriteByte(c)
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
			cur.WriteByte(c)
		case '{':
			braceDepth++
			cur.WriteByte(c)
		case '}':
			if braceDepth > 0 {
				braceDepth--
			}
			cur.WriteByte(c)
		case ' ', '\t':
			if bracketDepth == 0 && braceDepth == 0 {
				if cur.Len() > 0 {
					tokens = append(tokens, cur.String())
					cur.Reset()
				}
			} else {
				cur.WriteByte(c)
			}
		default:
			cur.WriteByte(c)
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// ValidateAdminCommand checks whether a Minecraft command is permitted.
// Recursively unwraps `execute ... run <subcmd>` and `return run <subcmd>` chains
// and blocks server-admin commands.
func ValidateAdminCommand(raw string) (bool, string) {
	cmd := strings.TrimSpace(raw)
	if cmd == "" {
		return false, "empty_command"
	}
	if strings.ContainsAny(cmd, "\r\n") {
		return false, "multiline_command_not_allowed"
	}
	cmd = strings.TrimLeft(cmd, "/")
	if cmd == "" {
		return false, "empty_command"
	}

	fields := splitCmdTokens(cmd)
	for len(fields) > 0 {
		head := strings.ToLower(stripNamespace(strings.TrimLeft(fields[0], "/")))
		if head == "" {
			return false, "empty_subcommand"
		}
		if head == "execute" {
			runIdx := -1
			for j := 1; j < len(fields); j++ {
				tok := strings.ToLower(fields[j])
				// `execute (if|unless|store ...) score <target> <objective>` takes 2 positional names
				// that could legally be named "run"; skip them before looking for the `run` clause.
				if tok == "score" {
					j += 2
					continue
				}
				if tok == "run" {
					runIdx = j
					break
				}
			}
			if runIdx == -1 {
				return true, ""
			}
			fields = fields[runIdx+1:]
			continue
		}
		if head == "return" && len(fields) >= 2 && strings.EqualFold(fields[1], "run") {
			fields = fields[2:]
			continue
		}
		break
	}
	if len(fields) == 0 {
		return false, "empty_subcommand"
	}

	root := strings.ToLower(stripNamespace(strings.TrimLeft(fields[0], "/")))
	if root == "" {
		return false, "empty_subcommand"
	}
	if blockedAdminCommands[root] {
		return false, fmt.Sprintf("server-admin command '%s' is reserved for the server owner", root)
	}
	return true, ""
}

func stripNamespace(s string) string {
	if idx := strings.IndexByte(s, ':'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

const maxBatchCommands = 20

// rewriteSelfSelectors replaces bare `@s` and `@p` tokens with the bot's exact username
// before executing over RCON. RCON runs at Overworld (0,0,0) with no entity context, so `@s`
// always fails and bare `@p` targets whichever real player happens to be closest to spawn!
func rewriteSelfSelectors(rawCmd, username string) string {
	user := strings.TrimSpace(username)
	if user == "" {
		return rawCmd
	}
	tokens := splitCmdTokens(rawCmd)
	changed := false
	for i, tok := range tokens {
		if tok == "@s" || tok == "@p" {
			tokens[i] = user
			changed = true
		}
	}
	if !changed {
		return rawCmd
	}
	return strings.Join(tokens, " ")
}

// RunAdminCmd executes one or a batch of Minecraft commands over a single RCON connection.
func (tb *Toolbox) RunAdminCmd(args map[string]any) map[string]any {
	var cmds []string
	if rawList, ok := args["commands"].([]any); ok && len(rawList) > 0 {
		for _, el := range rawList {
			if s, ok := el.(string); ok {
				s = strings.TrimPrefix(strings.TrimSpace(s), "/")
				if s != "" {
					cmds = append(cmds, rewriteSelfSelectors(s, tb.Username))
				}
			}
		}
	}
	if single := strings.TrimPrefix(strings.TrimSpace(strArg(args, "command")), "/"); single != "" {
		cmds = append(cmds, rewriteSelfSelectors(single, tb.Username))
	}
	if len(cmds) == 0 {
		return map[string]any{"ok": false, "reason": "missing_command", "hint": "请传入 command 或 commands 数组"}
	}
	if len(cmds) > maxBatchCommands {
		cmds = cmds[:maxBatchCommands]
	}

	for _, c := range cmds {
		if ok, reason := ValidateAdminCommand(c); !ok {
			return map[string]any{
				"ok":      false,
				"reason":  "blocked_admin_command",
				"detail":  reason,
				"command": c,
				"hint":    "服管类命令（开关服/封禁/白名单/OP/重载）归服主专用。",
			}
		}
	}
	if dryRun, _ := args["dry_run"].(bool); dryRun {
		previews := make([]map[string]any, 0, len(cmds))
		for _, c := range cmds {
			previews = append(previews, tb.previewFillCommand(c))
		}
		return map[string]any{
			"ok":       true,
			"dry_run":  true,
			"previews": previews,
		}
	}

	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法执行命令"}
	}

	// Single command fast path
	if len(cmds) == 1 {
		resp, err := tb.RCON.ExecOne(cmds[0])
		if err != nil {
			return map[string]any{"ok": false, "reason": "rcon_error", "command": cmds[0], "error": err.Error()}
		}
		needInv, unstuckPos := tb.afterAdminCmdCheck(cmds[0])
		if needInv {
			tb.syncInventoryNow()
		}
		out := map[string]any{
			"ok":      true,
			"command": cmds[0],
			"output":  truncateRunes(strings.TrimSpace(resp), 1200),
		}
		if strings.Contains(resp, "No entity was found") && (strings.Contains(cmds[0], "@s") || strings.Contains(cmds[0], "@p")) {
			out["hint"] = fmt.Sprintf("RCON 为服务端控制台上下文，没有 @s；请直接指定玩家名 %s（不要用 @s 或 @p）。", tb.Username)
		} else if unstuckPos != nil {
			out["unstuckTo"] = *unstuckPos
			out["hint"] = "目标坐标卡在实心方块内或悬空在半空中，已自动安全微调至附近地面空位（下次 tp 请直接选有实心方块的地面坐标）。"
		}
		return out
	}

	// Batch execution over one RCON connection in exact order
	resList, err := tb.RCON.ExecBatch(cmds)
	if err != nil {
		return map[string]any{"ok": false, "reason": "rcon_error", "error": err.Error()}
	}
	results := make([]map[string]any, 0, len(cmds))
	needInvSync := false
	for i, c := range cmds {
		out := strings.TrimSpace(resList[i])
		invSync, unstuckPos := tb.afterAdminCmdCheck(c)
		if invSync {
			needInvSync = true
		}
		entry := map[string]any{
			"command": c,
			"output":  truncateRunes(out, 240),
		}
		if unstuckPos != nil {
			entry["unstuckTo"] = *unstuckPos
		}
		results = append(results, entry)
	}
	if needInvSync {
		tb.syncInventoryNow()
	}
	return map[string]any{
		"ok":      true,
		"count":   len(results),
		"results": results,
	}
}

func (tb *Toolbox) afterAdminCmdCheck(rawCmd string) (bool, *[3]int) {
	lowerCmd := strings.ToLower(rawCmd)
	lowerUser := strings.ToLower(strings.TrimSpace(tb.Username))
	targetsSelf := (lowerUser != "" && strings.Contains(lowerCmd, lowerUser)) || strings.Contains(lowerCmd, "@p") || strings.Contains(lowerCmd, "@a")
	var unstuckPos *[3]int
	isTP := strings.HasPrefix(lowerCmd, "tp ") || strings.HasPrefix(lowerCmd, "teleport ") ||
		strings.Contains(lowerCmd, " run tp ") || strings.Contains(lowerCmd, " run teleport ")
	if isTP && targetsSelf {
		if adjusted, pos := tb.ensureUnstuckAfterTP(); adjusted {
			unstuckPos = &pos
		}
	}
	if (strings.HasPrefix(lowerCmd, "give ") || strings.HasPrefix(lowerCmd, "clear ") || strings.HasPrefix(lowerCmd, "item ") ||
		strings.Contains(lowerCmd, " run give ") || strings.Contains(lowerCmd, " run clear ") || strings.Contains(lowerCmd, " run item ")) &&
		targetsSelf {
		return true, unstuckPos
	}
	return false, unstuckPos
}

// previewFillCommand parses a `fill x1 y1 z1 x2 y2 z2 <block> [replace <filter>]` command
// (including `execute ... run fill ...`) and previews affected blocks from loaded chunk memory without mutating the world.
func (tb *Toolbox) previewFillCommand(rawCmd string) map[string]any {
	fields := strings.Fields(rawCmd)
	fillIdx := -1
	for i, f := range fields {
		if strings.ToLower(stripNamespace(strings.TrimLeft(f, "/"))) == "fill" {
			fillIdx = i
			break
		}
	}
	if fillIdx < 0 || fillIdx+7 >= len(fields) {
		return map[string]any{"command": rawCmd, "previewable": false, "hint": "dry_run 仅支持带绝对坐标的 fill 命令"}
	}
	coords := make([]int, 6)
	for i := 0; i < 6; i++ {
		v, err := strconv.Atoi(fields[fillIdx+1+i])
		if err != nil {
			return map[string]any{"command": rawCmd, "previewable": false, "hint": "dry_run 仅支持绝对整数坐标，不支持 ~ 相对坐标"}
		}
		coords[i] = v
	}
	x1, y1, z1, x2, y2, z2 := coords[0], coords[1], coords[2], coords[3], coords[4], coords[5]
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	if z1 > z2 {
		z1, z2 = z2, z1
	}
	vol := (x2 - x1 + 1) * (y2 - y1 + 1) * (z2 - z1 + 1)
	if vol > 32768 {
		return map[string]any{"command": rawCmd, "previewable": false, "volume": vol, "hint": "区域超过 32768 格"}
	}

	filter := ""
	if fillIdx+9 < len(fields) && strings.ToLower(fields[fillIdx+8]) == "replace" {
		filter = strings.TrimPrefix(strings.ToLower(fields[fillIdx+9]), "minecraft:")
		if idx := strings.IndexByte(filter, '['); idx >= 0 {
			filter = filter[:idx]
		}
	}
	targetBlk := strings.TrimPrefix(strings.ToLower(fields[fillIdx+7]), "minecraft:")
	if idx := strings.IndexByte(targetBlk, '['); idx >= 0 {
		targetBlk = targetBlk[:idx]
	}

	counts := map[string]int{}
	affected := 0
	warnings := []string{}
	warnCounts := map[string]int{}
	for x := x1; x <= x2; x++ {
		for z := z1; z <= z2; z++ {
			if tb.World == nil || !tb.World.HasChunkAt(x, z) {
				continue
			}
			for y := y1; y <= y2; y++ {
				cur := tb.World.GetBlockName(x, y, z)
				if filter != "" && cur != filter {
					continue
				}
				if cur == targetBlk {
					continue
				}
				affected++
				counts[cur]++
				if strings.Contains(cur, "_ore") || strings.Contains(cur, "chest") || strings.Contains(cur, "bed") ||
					cur == "furnace" || cur == "blast_furnace" || cur == "hopper" || cur == "crafting_table" || strings.Contains(cur, "glass") {
					warnCounts[cur]++
				}
			}
		}
	}
	for k, n := range warnCounts {
		warnings = append(warnings, fmt.Sprintf("%s×%d", k, n))
	}
	out := map[string]any{
		"command":        rawCmd,
		"previewable":    true,
		"volume":         vol,
		"affectedBlocks": affected,
		"willOverwrite":  counts,
	}
	if len(warnings) > 0 {
		out["warning"] = "将覆盖重要方块：" + strings.Join(warnings, ", ")
	}
	return out
}
