package tools

import (
	"fmt"
	"strings"
)

// blockedAdminCommands is the single minimal server-admin safety floor
// (preventing server shutdown, bans, OP/whitelist tampering, or datapack reloads).
// All other Minecraft commands are open to the Mayor.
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

// ValidateMayorCommand checks whether a Minecraft command is permitted.
// Recursively unwraps `execute ... run <subcmd>` chains and blocks only server-admin commands.
func ValidateMayorCommand(raw string) (bool, string) {
	cmd := strings.TrimSpace(raw)
	cmd = strings.TrimPrefix(cmd, "/")
	if cmd == "" {
		return false, "empty_command"
	}
	if strings.ContainsAny(cmd, "\r\n") {
		return false, "multiline_command_not_allowed"
	}

	fields := strings.Fields(cmd)
	for i := 0; i < 8 && len(fields) > 0; i++ {
		head := strings.ToLower(stripNamespace(fields[0]))
		if head == "execute" {
			runIdx := -1
			for j := 1; j < len(fields); j++ {
				if strings.EqualFold(fields[j], "run") {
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
		if head == "return" && len(fields) >= 3 && strings.EqualFold(fields[1], "run") {
			fields = fields[2:]
			continue
		}
		break
	}
	if len(fields) == 0 {
		return false, "empty_subcommand"
	}

	root := strings.ToLower(stripNamespace(fields[0]))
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

// RunMayorCmd executes one or a batch of Minecraft commands over a single RCON connection.
func (tb *Toolbox) RunMayorCmd(args map[string]any) map[string]any {
	var cmds []string
	if rawList, ok := args["commands"].([]any); ok && len(rawList) > 0 {
		for _, el := range rawList {
			if s, ok := el.(string); ok {
				s = strings.TrimPrefix(strings.TrimSpace(s), "/")
				if s != "" {
					cmds = append(cmds, s)
				}
			}
		}
	}
	if single := strings.TrimPrefix(strings.TrimSpace(strArg(args, "command")), "/"); single != "" {
		cmds = append(cmds, single)
	}
	if len(cmds) == 0 {
		return map[string]any{"ok": false, "reason": "missing_command", "hint": "请传入 command 或 commands 数组"}
	}
	if len(cmds) > maxBatchCommands {
		cmds = cmds[:maxBatchCommands]
	}

	for _, c := range cmds {
		if ok, reason := ValidateMayorCommand(c); !ok {
			return map[string]any{
				"ok":      false,
				"reason":  "blocked_admin_command",
				"detail":  reason,
				"command": c,
				"hint":    "服管类命令（开关服/封禁/白名单/OP/重载）归服主专用。",
			}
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
		if tb.afterMayorCmdCheck(cmds[0]) {
			tb.syncInventoryNow()
		}
		return map[string]any{
			"ok":      true,
			"command": cmds[0],
			"output":  truncateRunes(strings.TrimSpace(resp), 1200),
		}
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
		if tb.afterMayorCmdCheck(c) {
			needInvSync = true
		}
		results = append(results, map[string]any{
			"command": c,
			"output":  truncateRunes(out, 240),
		})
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

func (tb *Toolbox) afterMayorCmdCheck(rawCmd string) bool {
	lowerCmd := strings.ToLower(rawCmd)
	lowerUser := strings.ToLower(tb.Username)
	if (strings.HasPrefix(lowerCmd, "tp ") || strings.HasPrefix(lowerCmd, "teleport ")) &&
		strings.Contains(lowerCmd, lowerUser) {
		tb.ensureUnstuckAfterTP()
	}
	if (strings.HasPrefix(lowerCmd, "give ") || strings.HasPrefix(lowerCmd, "clear ") || strings.HasPrefix(lowerCmd, "item ")) &&
		strings.Contains(lowerCmd, lowerUser) {
		return true
	}
	return false
}
