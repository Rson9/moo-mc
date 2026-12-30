package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var (
	reIPv4Port = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d{1,5})?\b`)
	reTaskTag  = regexp.MustCompile(`^\[TASK(?: [^\]]+)?\]\s*`)
)

// formatPublicLog transforms an internal agent log line into a concise, human-readable
// entry for the public website "运行日志" panel, preserving the existing LogEntry
// level/type schema (ACT / CHAT / SYS / WARN) while stripping all server infrastructure,
// IPs, ports, URLs, emails, model/token stats, prompt guardrails, and raw tool JSON.
func formatPublicLog(level, msg string) (string, string, bool) {
	lvl := strings.ToUpper(strings.TrimSpace(level))
	m := strings.TrimSpace(msg)
	if m == "" {
		return "", "", false
	}

	// Never expose internal auth, prompt reminders, LLM token/latency lines, or raw HTTP/stack errors.
	switch lvl {
	case "AUTH", "REMINDER", "BRAIN", "ERR":
		return "", "", false
	}

	// Drop internal service/infrastructure/config/LLM messages across all remaining levels.
	low := strings.ToLower(m)
	for _, kw := range []string{
		"已监听", "0.0.0.0", "127.0.0.1", "localhost",
		"smtp", "邮件告警", "config.json", "持久化记忆",
		"http://", "https://", "opencode", "rcon",
		"上下文压缩", "上下文触达", "已热加载", "protocol ",
		"model=", "reasoning=", "maxctx=", "idlethrottle",
		"策略引擎", "loop 执行异常", "llm ", "token", "quota",
		"api 服务", "看门狗", "watchdog",
	} {
		if strings.Contains(low, kw) {
			return "", "", false
		}
	}

	// Rewrite login/connect messages cleanly without exposing IP/port/entityID.
	if strings.Contains(m, "已直连进入世界") {
		return "SYS", "已进入世界", true
	}
	if strings.HasPrefix(m, "直连 ") {
		return "", "", false
	}
	if reIPv4Port.MatchString(m) {
		return "", "", false
	}

	switch lvl {
	case "CHAT":
		cleaned := strings.TrimPrefix(m, "[游戏公屏] ")
		cleaned = strings.TrimSpace(cleaned)
		if cleaned == "" {
			return "", "", false
		}
		return "CHAT", cleaned, true

	case "ACT":
		return formatPublicActionLog(m)

	case "SYS":
		if strings.HasPrefix(m, "[REFLEX] ") {
			return "SYS", strings.TrimSpace(strings.TrimPrefix(m, "[REFLEX] ")), true
		}
		if strings.HasPrefix(m, "[TASK") {
			body := strings.TrimSpace(reTaskTag.ReplaceAllString(m, ""))
			if body == "" {
				return "", "", false
			}
			// Clean verbose internal labels like "启动异步任务 (follow): xxx" -> "开始任务：xxx"
			if idx := strings.Index(body, "): "); idx > 0 {
				prefix := body[:idx]
				rest := strings.TrimSpace(body[idx+3:])
				switch {
				case strings.HasPrefix(prefix, "启动异步任务"):
					return "SYS", "开始任务：" + rest, true
				case strings.HasPrefix(prefix, "已预排队下一任务"):
					return "SYS", "排队任务：" + rest, true
				case strings.HasPrefix(prefix, "completed"):
					return "SYS", "任务完成：" + rest, true
				case strings.HasPrefix(prefix, "failed"):
					return "SYS", "任务中止：" + rest, true
				case strings.HasPrefix(prefix, "cancelled"):
					return "SYS", "任务取消：" + rest, true
				}
			}
			return "SYS", body, true
		}
		if strings.HasPrefix(m, "[TIMER] ") {
			return "SYS", strings.TrimSpace(strings.TrimPrefix(m, "[TIMER] ")), true
		}
		// Keep concise natural gameplay status lines; drop raw JSON if any.
		if strings.HasPrefix(m, "{") || strings.Contains(m, `":"`) {
			return "", "", false
		}
		return "SYS", m, true

	case "WARN":
		// Only surface in-world survival events (death/respawn/disconnected), not internal runtime warnings.
		for _, okKW := range []string{"生命值归零", "死亡", "重生", "断开", "重连"} {
			if strings.Contains(m, okKW) {
				return "WARN", m, true
			}
		}
		return "", "", false
	}

	return "", "", false
}

func formatPublicActionLog(m string) (string, string, bool) {
	// Skip internal aborted/cancelled chatter from brain loop.
	if strings.HasPrefix(m, "取消") || strings.HasPrefix(m, "中止排队动作") || strings.HasPrefix(m, "暂停排队动作") {
		return "", "", false
	}
	left, rawJSON, hasArrow := strings.Cut(m, " -> ")
	left = strings.TrimSpace(left)
	rawJSON = strings.TrimSpace(rawJSON)

	// Extract "<desc> (<tool>)" or bare "<tool>".
	desc := left
	tool := ""
	if openIdx := strings.LastIndex(left, " ("); openIdx > 0 && strings.HasSuffix(left, ")") {
		tool = strings.TrimSpace(left[openIdx+2 : len(left)-1])
		desc = strings.TrimSpace(left[:openIdx])
	} else if !strings.Contains(left, " ") {
		tool = left
		desc = ""
	}

	// Hide noisy read-only observation/internal bookkeeping from human viewer log.
	switch tool {
	case "observe", "todo", "mark", "timer", "wiki", "cmd":
		return "", "", false
	}

	// Parse partial/complete JSON outcome when available (best-effort because brain truncates at 140 runes).
	var parsed map[string]any
	if hasArrow && strings.HasPrefix(rawJSON, "{") {
		_ = json.Unmarshal([]byte(rawJSON), &parsed)
	}
	okVal, hasOK := extractBoolField(parsed, rawJSON, "ok")

	switch tool {
	case "chat":
		if hasOK && !okVal {
			return "", "", false
		}
		if said := extractStringField(parsed, rawJSON, "said"); said != "" {
			return "CHAT", "「" + said + "」", true
		}
		if desc != "" {
			return "CHAT", desc, true
		}
		return "", "", false

	case "task":
		// Skip pure status-polling calls (active:true without queued/started).
		if strings.Contains(rawJSON, `"active":true`) && !strings.Contains(rawJSON, `"queued":true`) && !strings.Contains(rawJSON, "已启动") {
			return "", "", false
		}
		if desc == "" {
			return "", "", false
		}
		if strings.Contains(rawJSON, `"queued":true`) {
			return "ACT", desc + " · 已排队", true
		}
		if hasOK && !okVal {
			return "ACT", desc + " · 未启动", true
		}
		return "ACT", desc + " · 已启动", true

	case "go":
		if desc == "" {
			desc = "移动"
		}
		if strings.Contains(rawJSON, `"arrived":true`) {
			if mv := extractNumString(rawJSON, `"moved":`); mv != "" {
				return "ACT", fmt.Sprintf("%s · 已到达（%s格）", desc, mv), true
			}
			return "ACT", desc + " · 已到达", true
		}
		if hasOK && !okVal {
			return "ACT", desc + " · 受阻", true
		}
		return "ACT", desc, true

	case "use":
		if desc == "" {
			desc = "使用物品"
		}
		if ate := extractStringField(parsed, rawJSON, "ate"); ate != "" {
			return "ACT", fmt.Sprintf("%s · 食用 %s", desc, ate), true
		}
		if crafted := extractStringField(parsed, rawJSON, "crafted"); crafted != "" {
			return "ACT", fmt.Sprintf("%s · 合成 %s", desc, crafted), true
		}
		if strings.Contains(rawJSON, `"defeated":true`) {
			return "ACT", desc + " · 已击败", true
		}
		if hasOK && !okVal {
			return "ACT", desc + " · 暂未成功", true
		}
		return "ACT", desc + " · 完成", true

	default:
		if desc == "" {
			return "", "", false
		}
		if hasOK && !okVal {
			return "ACT", desc + " · 暂未成功", true
		}
		return "ACT", desc + " · 完成", true
	}
}

func extractBoolField(m map[string]any, raw, key string) (bool, bool) {
	if m != nil {
		if v, ok := m[key].(bool); ok {
			return v, true
		}
	}
	if strings.Contains(raw, `"`+key+`":true`) {
		return true, true
	}
	if strings.Contains(raw, `"`+key+`":false`) {
		return false, true
	}
	return false, false
}

func extractStringField(m map[string]any, raw, key string) string {
	if m != nil {
		if v, ok := m[key].(string); ok {
			return v
		}
	}
	needle := `"` + key + `":"`
	idx := strings.Index(raw, needle)
	if idx < 0 {
		return ""
	}
	rest := raw[idx+len(needle):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return strings.TrimSuffix(rest, "...")
	}
	return rest[:end]
}

func extractNumString(raw, needle string) string {
	idx := strings.Index(raw, needle)
	if idx < 0 {
		return ""
	}
	rest := raw[idx+len(needle):]
	end := 0
	for end < len(rest) && ((rest[end] >= '0' && rest[end] <= '9') || rest[end] == '.') {
		end++
	}
	if end == 0 {
		return ""
	}
	return rest[:end]
}
