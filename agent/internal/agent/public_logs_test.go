package agent

import (
	"strings"
	"testing"
)

func TestFormatPublicLogHidesInfraAndFormatsReadableActions(t *testing.T) {
	blocked := []struct {
		level string
		msg   string
	}{
		{"BRAIN", "go | 14855 tok (cache 10752, 2645ms)"},
		{"REMINDER", "consecutive_single_tool,hard_mask_observe"},
		{"AUTH", "EasyAuth 请求登录 -> /login"},
		{"ERR", `Loop 执行异常: Post "https://opencode.ai/inference/go/openai/v1/chat/completions": deadline exceeded`},
		{"SYS", "直连 yoo -> 34.92.60.194:25565 (MC 26.4.1 / Protocol 779)..."},
		{"SYS", "moo (Go) 遥测与控制 API 已监听 0.0.0.0:18081"},
		{"SYS", "已热加载 config.json: model=hy4-flash reasoning=high maxCtx=24000"},
		{"SYS", "邮件告警已启用 -> admin@example.com (SMTP smtp.example.com:465)"},
		{"WARN", "上下文压缩摘要请求失败: context deadline exceeded"},
		{"ACT", `查看周边地形与资源 (observe) -> {"entities":[{"ref":"entity:1"}]}`},
		{"ACT", `查看任务状态 (task) -> {"active":true,"ok":true,"task":{"status":"running"}}`},
	}
	for _, tc := range blocked {
		if _, out, keep := formatPublicLog(tc.level, tc.msg); keep {
			t.Fatalf("expected [%s] %q to be hidden from public logs, got %q", tc.level, tc.msg, out)
		}
	}

	// Readable public entries
	lvl, msg, keep := formatPublicLog("SYS", "yoo 已直连进入世界! entityID=480083")
	if !keep || lvl != "SYS" || msg != "已进入世界" {
		t.Fatalf("unexpected login log: keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}

	lvl, msg, keep = formatPublicLog("ACT", `赶往moo等待的位置会合 (go) -> {"arrived":true,"env":{"hp":20},"moved":165.7}`)
	if !keep || lvl != "ACT" || !strings.Contains(msg, "已到达") || strings.Contains(msg, "{") {
		t.Fatalf("unexpected go log: keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}

	lvl, msg, keep = formatPublicLog("ACT", `吃面包回血 (use) -> {"ate":"bread","food":20,"ok":true}`)
	if !keep || lvl != "ACT" || !strings.Contains(msg, "bread") || strings.Contains(msg, "{") {
		t.Fatalf("unexpected eat log: keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}

	lvl, msg, keep = formatPublicLog("ACT", `告知moo已会合 (chat) -> {"ok":true,"said":"已会合，一起出发"}`)
	if !keep || lvl != "CHAT" || !strings.Contains(msg, "已会合，一起出发") {
		t.Fatalf("unexpected chat act log: keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}

	lvl, msg, keep = formatPublicLog("CHAT", "[游戏公屏] <moo> 走！一起往要塞推")
	if !keep || lvl != "CHAT" || msg != "<moo> 走！一起往要塞推" {
		t.Fatalf("unexpected chat log: keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}

	lvl, msg, keep = formatPublicLog("SYS", "[TASK task-2] 启动异步任务 (follow): 跟随moo推进")
	if !keep || lvl != "SYS" || msg != "开始任务：跟随moo推进" {
		t.Fatalf("unexpected task log: keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}

	lvl, msg, keep = formatPublicLog("WARN", "生命值归零，250ms 后自动重生...")
	if !keep || lvl != "WARN" {
		t.Fatalf("expected survival death warning kept, got keep=%v lvl=%q msg=%q", keep, lvl, msg)
	}
}
