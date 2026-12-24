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
	for len(fields) > 0 && strings.EqualFold(stripNamespace(fields[0]), "execute") {
		runIdx := -1
		for i := 1; i < len(fields); i++ {
			if strings.EqualFold(fields[i], "run") {
				runIdx = i
				break
			}
		}
		if runIdx == -1 {
			return true, ""
		}
		fields = fields[runIdx+1:]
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

// RunMayorCmd executes a Minecraft command via RCON for the Mayor role.
func (tb *Toolbox) RunMayorCmd(args map[string]any) map[string]any {
	rawCmd := strings.TrimPrefix(strings.TrimSpace(strArg(args, "command")), "/")
	if rawCmd == "" {
		return map[string]any{"ok": false, "reason": "missing_command", "hint": "请传入 command 参数"}
	}
	if ok, reason := ValidateMayorCommand(rawCmd); !ok {
		return map[string]any{
			"ok":      false,
			"reason":  "blocked_admin_command",
			"detail":  reason,
			"command": rawCmd,
			"hint":    "服管类命令（开关服/封禁/白名单/OP/重载）归服主专用。",
		}
	}
	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法执行命令"}
	}
	resp := strings.TrimSpace(tb.RCON.ExecOne(rawCmd))
	// If the Mayor teleported itself (e.g. into an unloaded chunk or solid stone), auto-unstuck to safe standable ground.
	lowerCmd := strings.ToLower(rawCmd)
	if (strings.HasPrefix(lowerCmd, "tp ") || strings.HasPrefix(lowerCmd, "teleport ")) &&
		strings.Contains(lowerCmd, strings.ToLower(tb.Username)) {
		tb.ensureUnstuckAfterTP()
	}
	return map[string]any{
		"ok":      true,
		"command": rawCmd,
		"output":  truncateRunes(resp, 1200),
	}
}
