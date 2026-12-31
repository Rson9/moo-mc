package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/tools"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func newTestToolbox(t *testing.T) *tools.Toolbox {
	t.Helper()
	dir := t.TempDir()
	w := world.New()
	w.X, w.Y, w.Z = 10, 64, 20
	return &tools.Toolbox{
		World: w,
		Todos: tools.NewTodoStore(filepath.Join(dir, "todos.json")),
		Marks: tools.NewMarkStore(filepath.Join(dir, "marks.json")),
	}
}

func writeJSONResponse(t *testing.T, w http.ResponseWriter, status int, payload any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		t.Fatalf("encode response: %v", err)
	}
}

func TestStepNormalReplyAndMetrics(t *testing.T) {
	var gotReq map[string]any
	var gotAuth, gotSession string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotSession = r.Header.Get("x-opencode-session")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "  你好，我准备好了。  ",
				},
			}},
			"usage": map[string]any{
				"prompt_tokens":     200,
				"completion_tokens": 20,
				"total_tokens":      220,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 50,
				},
			},
		})
	}))
	defer srv.Close()

	memPath := filepath.Join(t.TempDir(), "sub", "memory.json")
	var logs []string
	b := New(Config{
		BaseURL:    srv.URL,
		Model:      "gpt-test",
		APIKey:     "secret-key",
		SessionID:  "sess-42",
		MemoryPath: memPath,
		Goal:       "打造钻石套",
		OnLog: func(level, msg string) {
			logs = append(logs, level+":"+msg)
		},
	})
	tb := newTestToolbox(t)

	reply, calledTools, err := b.Step(context.Background(), "状态：一切正常", tb)
	if err != nil {
		t.Fatalf("Step error: %v", err)
	}
	if calledTools {
		t.Fatal("expected calledTools=false for plain text reply")
	}
	if reply != "你好，我准备好了。" {
		t.Fatalf("unexpected trimmed reply: %q", reply)
	}
	if gotAuth != "Bearer secret-key" {
		t.Fatalf("unexpected Authorization header: %q", gotAuth)
	}
	if gotSession != "sess-42" {
		t.Fatalf("unexpected x-opencode-session header: %q", gotSession)
	}
	msgs, _ := gotReq["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages (system + user), got %d", len(msgs))
	}
	sysMsg, _ := msgs[0].(map[string]any)
	sysText, _ := sysMsg["content"].(string)
	if !strings.Contains(sysText, "## 当前主线目标\n打造钻石套") {
		t.Fatalf("expected goal in system prompt, got: %q", sysText)
	}

	m := b.GetMetrics()
	if m["model"] != "gpt-test" || m["dailyTokens"] != 220 || m["lastPromptTokens"] != 200 || m["callCountToday"] != 1 || m["avgTokens"] != 220 || m["cacheRate"] != 25 {
		t.Fatalf("unexpected metrics: %+v", m)
	}
	counts := m["actionCounts"].(map[string]int)
	if counts["reply"] != 1 {
		t.Fatalf("expected actionCounts[reply]=1, got %+v", counts)
	}
	// Mutating returned metrics map must not mutate Brain internal state.
	counts["reply"] = 999
	if b.GetMetrics()["actionCounts"].(map[string]int)["reply"] != 1 {
		t.Fatal("GetMetrics returned shared actionCounts map")
	}

	if _, err := os.Stat(memPath); err != nil {
		t.Fatalf("expected memory file persisted at %s: %v", memPath, err)
	}
	if len(logs) == 0 {
		t.Fatal("expected OnLog to receive entries")
	}
}

func TestStepToolCallExecution(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role":    "assistant",
					"content": "",
					"tool_calls": []map[string]any{{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "todo",
							"arguments": `{"description":"记录挖矿计划","items":[{"text":"挖圆石","status":"in_progress"}]}`,
						},
					}},
				},
			}},
			"usage": map[string]any{
				"prompt_tokens":     150,
				"completion_tokens": 30,
				"total_tokens":      180,
			},
		})
	}))
	defer srv.Close()

	b := New(Config{BaseURL: srv.URL, Model: "gpt-test"})
	tb := newTestToolbox(t)

	reply, calledTools, err := b.Step(context.Background(), "帮我列个计划", tb)
	if err != nil {
		t.Fatalf("Step error: %v", err)
	}
	if !calledTools {
		t.Fatal("expected calledTools=true")
	}
	if reply != "" {
		t.Fatalf("expected empty text reply when tools called, got %q", reply)
	}
	items := tb.Todos.List()
	if len(items) != 1 || items[0].Text != "挖圆石" || items[0].Status != "in_progress" {
		t.Fatalf("expected todo item created by tool call, got %+v", items)
	}
	if len(b.history) != 3 {
		t.Fatalf("expected 3 history messages (user, assistant, tool), got %d", len(b.history))
	}
	if b.history[2].Role != "tool" || b.history[2].ToolCallID != "call_1" || b.history[2].Name != "todo" {
		t.Fatalf("unexpected tool history entry: %+v", b.history[2])
	}
}

func TestStepRetryableAndNonRetryableHTTPErrors(t *testing.T) {
	t.Run("retries_429_and_succeeds", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
				return
			}
			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "stop",
					"message":       map[string]any{"role": "assistant", "content": "recovered"},
				}},
				"usage": map[string]any{"total_tokens": 10},
			})
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "m"})
		reply, _, err := b.Step(context.Background(), "hi", newTestToolbox(t))
		if err != nil {
			t.Fatalf("expected retry to succeed, got err: %v", err)
		}
		if reply != "recovered" || calls.Load() != 2 {
			t.Fatalf("reply=%q calls=%d, want recovered / 2", reply, calls.Load())
		}
	})

	t.Run("retries_503_once_only", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "m"})
		_, _, err := b.Step(context.Background(), "hi", newTestToolbox(t))
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("expected HTTP 503 error, got %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected exactly 2 attempts (1 initial + 1 retry), got %d", calls.Load())
		}
	})

	t.Run("does_not_retry_500_or_400", func(t *testing.T) {
		for _, status := range []int{http.StatusInternalServerError, http.StatusBadRequest} {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				http.Error(w, "fatal error", status)
			}))
			b := New(Config{BaseURL: srv.URL, Model: "m"})
			_, _, err := b.Step(context.Background(), "hi", newTestToolbox(t))
			srv.Close()
			if err == nil {
				t.Fatalf("expected error for HTTP %d", status)
			}
			if calls.Load() != 1 {
				t.Fatalf("HTTP %d should not retry, got %d calls", status, calls.Load())
			}
		}
	})
}

func TestStepRejectsTruncatedToolJSONOnLengthFinishReason(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "length",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "call_trunc",
						"type": "function",
						"function": map[string]any{
							"name":      "todo",
							"arguments": `{"items":[{"text":"incomplete`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	b := New(Config{BaseURL: srv.URL, Model: "m"})
	tb := newTestToolbox(t)

	_, called, err := b.Step(context.Background(), "hi", tb)
	if err == nil || !strings.Contains(err.Error(), "finish_reason=length") {
		t.Fatalf("expected finish_reason=length error, got err=%v", err)
	}
	if called {
		t.Fatal("expected calledTools=false on truncated tool JSON")
	}
	if len(b.history) != 0 {
		t.Fatalf("expected history untouched on error, got %d entries", len(b.history))
	}
	if b.GetMetrics()["callCountToday"] != 0 {
		t.Fatalf("expected no usage recorded on truncated response")
	}
}

func TestStepDeathAndCrisisCancelStalePreThinkTools(t *testing.T) {
	t.Run("death_during_think_cancels_all_tools", func(t *testing.T) {
		tb := newTestToolbox(t)
		tb.World.X, tb.World.Y, tb.World.Z = 100, 70, -200
		tb.World.Health = 20

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Simulate player dying & respawning while LLM request is in flight.
			tb.World.Mu.Lock()
			tb.World.DeathSeq++
			tb.World.X, tb.World.Y, tb.World.Z = 0, 64, 0
			tb.World.Health = 20
			tb.World.Mu.Unlock()

			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{
							{
								"id":   "c1",
								"type": "function",
								"function": map[string]any{
									"name":      "todo",
									"arguments": `{"items":[{"text":"should not run","status":"pending"}]}`,
								},
							},
							{
								"id":   "c2",
								"type": "function",
								"function": map[string]any{
									"name":      "observe",
									"arguments": `{"mode":"scan"}`,
								},
							},
						},
					},
				}},
			})
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "m"})
		_, called, err := b.Step(context.Background(), "go", tb)
		if err != nil || !called {
			t.Fatalf("unexpected Step result: called=%v err=%v", called, err)
		}
		if len(tb.Todos.List()) != 0 {
			t.Fatal("todo tool should have been cancelled after death during think")
		}
		if len(b.history) != 4 {
			t.Fatalf("expected 4 history entries (user, assistant, 2 cancelled tool outputs), got %d", len(b.history))
		}
		for _, idx := range []int{2, 3} {
			out, _ := b.history[idx].Content.(string)
			if !strings.Contains(out, `"reason":"respawned"`) {
				t.Fatalf("expected respawned cancellation at history[%d], got %s", idx, out)
			}
		}
	})

	t.Run("crisis_during_think_cancels_action_tools_only", func(t *testing.T) {
		tb := newTestToolbox(t)
		tb.World.Health = 20

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Simulate crisis reflex firing while LLM is thinking.
			tb.World.Mu.Lock()
			tb.World.CrisisSeq++
			tb.World.Retreating = true
			tb.World.Health = 8
			tb.World.Mu.Unlock()

			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{
							{
								"id":   "c_go",
								"type": "function",
								"function": map[string]any{
									"name":      "go",
									"arguments": `{"mode":"point","x":5,"y":64,"z":5}`,
								},
							},
							{
								"id":   "c_todo",
								"type": "function",
								"function": map[string]any{
									"name":      "todo",
									"arguments": `{"items":[{"text":"先回血","status":"in_progress"}]}`,
								},
							},
						},
					},
				}},
			})
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "m"})
		_, called, err := b.Step(context.Background(), "go", tb)
		if err != nil || !called {
			t.Fatalf("unexpected Step result: called=%v err=%v", called, err)
		}
		goOut, _ := b.history[2].Content.(string)
		if !strings.Contains(goOut, `"reason":"crisis_reflex_active"`) {
			t.Fatalf("expected go tool cancelled with crisis_reflex_active, got %s", goOut)
		}
		// Non-action tool (todo) still executes.
		if len(tb.Todos.List()) != 1 || tb.Todos.List()[0].Text != "先回血" {
			t.Fatalf("expected todo tool to execute during crisis, got %+v", tb.Todos.List())
		}
	})
}

func TestStepInterruptedByDamageAndChatMidBatch(t *testing.T) {
	t.Run("damage_aborts_remaining_tools", func(t *testing.T) {
		tb := newTestToolbox(t)
		tb.OnAction = func(label string) {
			if label == "step1" {
				tb.World.Mu.Lock()
				tb.World.DamageSeq++
				tb.World.Mu.Unlock()
			}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{
							{"id": "1", "type": "function", "function": map[string]any{"name": "todo", "arguments": `{"description":"step1","action":"list"}`}},
							{"id": "2", "type": "function", "function": map[string]any{"name": "todo", "arguments": `{"description":"step2","items":[{"text":"x","status":"pending"}]}`}},
						},
					},
				}},
			})
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "m"})
		_, _, err := b.Step(context.Background(), "run", tb)
		if err != nil {
			t.Fatalf("Step error: %v", err)
		}
		out2, _ := b.history[3].Content.(string)
		if !strings.Contains(out2, `"reason":"interrupted_by_damage"`) {
			t.Fatalf("expected interrupted_by_damage, got %s", out2)
		}
		if len(tb.Todos.List()) != 0 {
			t.Fatal("second tool should not have executed after damage")
		}
	})

	t.Run("chat_aborts_non_chat_tools", func(t *testing.T) {
		tb := newTestToolbox(t)
		tb.OnAction = func(label string) {
			if label == "step1" {
				tb.World.Mu.Lock()
				tb.World.ChatSeq++
				tb.World.Mu.Unlock()
			}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{
							{"id": "1", "type": "function", "function": map[string]any{"name": "todo", "arguments": `{"description":"step1","action":"list"}`}},
							{"id": "2", "type": "function", "function": map[string]any{"name": "observe", "arguments": `{"mode":"scan"}`}},
						},
					},
				}},
			})
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "m"})
		_, _, err := b.Step(context.Background(), "run", tb)
		if err != nil {
			t.Fatalf("Step error: %v", err)
		}
		out2, _ := b.history[3].Content.(string)
		if !strings.Contains(out2, `"reason":"interrupted_by_chat"`) {
			t.Fatalf("expected interrupted_by_chat, got %s", out2)
		}
	})
}

func TestStepDuplicateToolCallGuardAndHashOutput(t *testing.T) {
	// hashOutput must ignore volatile "env" object (ticking world clock etc.)
	h1 := hashOutput(`{"ok":false,"reason":"invalid_params","env":{"time":100,"hp":20}}`)
	h2 := hashOutput(`{"ok":false,"reason":"invalid_params","env":{"time":999,"hp":20}}`)
	if h1 != h2 {
		t.Fatalf("expected hashOutput to ignore volatile env, got %d vs %d", h1, h2)
	}
	h3 := hashOutput(`{"ok":false,"reason":"other","env":{"time":999}}`)
	if h1 == h3 {
		t.Fatal("expected distinct outputs to hash differently")
	}

	// Non-repeatable tool (unknown/observe) with identical non-env output twice gets blocked on 3rd call,
	// even if "description" varies and even if world env changes.
	var callNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := callNum.Add(1)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "dup_tc",
						"type": "function",
						"function": map[string]any{
							"name":      "observe",
							"arguments": `{"description":"try ` + string(rune('0'+n)) + `","x2":1}`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	b := New(Config{BaseURL: srv.URL, Model: "m"})
	tb := newTestToolbox(t)

	for i := 1; i <= 2; i++ {
		if _, _, err := b.Step(context.Background(), "", tb); err != nil {
			t.Fatalf("step %d error: %v", i, err)
		}
		lastOut, _ := b.history[len(b.history)-1].Content.(string)
		if !strings.Contains(lastOut, `"reason":"invalid_params"`) {
			t.Fatalf("step %d expected invalid_params, got %s", i, lastOut)
		}
	}

	// 3rd call in same 2-block area must be guarded as duplicate_call
	if _, _, err := b.Step(context.Background(), "", tb); err != nil {
		t.Fatalf("step 3 error: %v", err)
	}
	thirdOut, _ := b.history[len(b.history)-1].Content.(string)
	if !strings.Contains(thirdOut, `"reason":"duplicate_call"`) {
		t.Fatalf("step 3 expected duplicate_call guard, got %s", thirdOut)
	}

	// Moving > 2 blocks away lifts the spatial duplicate guard
	tb.World.Mu.Lock()
	tb.World.X += 10
	tb.World.Mu.Unlock()
	if _, _, err := b.Step(context.Background(), "", tb); err != nil {
		t.Fatalf("step 4 error: %v", err)
	}
	fourthOut, _ := b.history[len(b.history)-1].Content.(string)
	if strings.Contains(fourthOut, `"reason":"duplicate_call"`) {
		t.Fatalf("step 4 at new position should not hit duplicate_call, got %s", fourthOut)
	}
}

func TestStepWithNilWorldDoesNotPanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Brain.Step panicked with nil World: %v", r)
		}
	}()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "tc_nil_world",
						"type": "function",
						"function": map[string]any{
							"name":      "todo",
							"arguments": `{"items":[{"text":"offline todo","status":"in_progress"}]}`,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	b := New(Config{BaseURL: srv.URL, Model: "m"})
	tb := &tools.Toolbox{
		Todos: tools.NewTodoStore(filepath.Join(t.TempDir(), "todos.json")),
	}
	_, called, err := b.Step(context.Background(), "add todo", tb)
	if err != nil || !called {
		t.Fatalf("expected Step to succeed with nil World, got called=%v err=%v", called, err)
	}
}

func TestStepRepeatableToolsAndReminderEphemeralInjection(t *testing.T) {
	// Repeatable tools (e.g. todo) can succeed >2 times in a row, but still block after >=2 failures.
	if !isRepeatableActionTool("todo", `{}`) || !isRepeatableActionTool("use", `{"action":"craft"}`) || isRepeatableActionTool("observe", `{}`) || isRepeatableActionTool("use", `{"action":"sleep"}`) {
		t.Fatal("unexpected isRepeatableActionTool classification")
	}
	if got := normalizedToolSig("dig", "  not-json  "); got != "dig:not-json" {
		t.Fatalf("unexpected fallback normalizedToolSig: %q", got)
	}

	var reqMsgs []Message
	var callMode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []Message `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		reqMsgs = body.Messages

		args := `{"action":"list"}`
		if callMode.Load() == 1 {
			args = `{"items":[{"text":"a","status":"in_progress"},{"text":"b","status":"in_progress"}]}` // fails with multiple_in_progress
		}
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "tool_calls",
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []map[string]any{{
						"id":   "tc_rep",
						"type": "function",
						"function": map[string]any{
							"name":      "todo",
							"arguments": args,
						},
					}},
				},
			}},
		})
	}))
	defer srv.Close()

	b := New(Config{BaseURL: srv.URL, Model: "m"})
	tb := newTestToolbox(t)

	// 3 identical successful repeatable todo calls are allowed
	for i := 0; i < 3; i++ {
		if _, _, err := b.Step(context.Background(), "", tb); err != nil {
			t.Fatalf("step %d error: %v", i, err)
		}
		out, _ := b.history[len(b.history)-1].Content.(string)
		if strings.Contains(out, "duplicate_call") {
			t.Fatalf("repeatable tool should not hit duplicate_call on success (step %d): %s", i, out)
		}
	}

	// Failing repeatable todo twice triggers duplicate_call on 3rd failure
	callMode.Store(1)
	for i := 0; i < 2; i++ {
		if _, _, err := b.Step(context.Background(), "", tb); err != nil {
			t.Fatalf("fail step %d error: %v", i, err)
		}
	}
	if _, _, err := b.Step(context.Background(), "", tb); err != nil {
		t.Fatalf("fail step 3 error: %v", err)
	}
	dupOut, _ := b.history[len(b.history)-1].Content.(string)
	if !strings.Contains(dupOut, `"reason":"duplicate_call"`) {
		t.Fatalf("expected duplicate_call after 2 failures of repeatable tool, got %s", dupOut)
	}

	// Inject 2 consecutive single dig turns into history -> Step injects ephemeral <system-reminder>
	// into outgoing request without saving it into b.history.
	b.ClearHistory()
	b.history = []Message{
		{Role: "user", Content: "start"},
		makeToolTurn("dig"),
		{Role: "tool", Name: "dig", Content: `{"ok":true}`},
		makeToolTurn("dig"),
		{Role: "tool", Name: "dig", Content: `{"ok":true}`},
	}
	if _, _, err := b.Step(context.Background(), "继续", tb); err != nil {
		t.Fatalf("Step with reminder error: %v", err)
	}
	lastReqUser, _ := reqMsgs[len(reqMsgs)-1].Content.(string)
	if !strings.Contains(lastReqUser, "<system-reminder>") || !strings.Contains(lastReqUser, "继续") {
		t.Fatalf("expected ephemeral reminder in request user msg, got %q", lastReqUser)
	}
	// Stored user message at index 5 must NOT include <system-reminder>
	storedUser, _ := b.history[5].Content.(string)
	if strings.Contains(storedUser, "<system-reminder>") || storedUser != "继续" {
		t.Fatalf("expected stored user msg without reminder, got %q", storedUser)
	}
}

func TestFlattenMessagesForSummaryWithPriorCheckpoint(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: summaryPrefix + "\n旧的检查点目标"},
		{Role: "assistant", Content: "收到旧检查点", ToolCalls: []ToolCall{{ID: "1", Type: "function"}}},
		{Role: "tool", Name: "observe", Content: strings.Repeat("观察数据", 300)},
		{Role: "user", Content: "最新玩家请求：" + strings.Repeat("abc", 500)},
	}
	flat := flattenMessagesForSummary(msgs, 1200)
	if !strings.HasPrefix(flat, "PriorCheckpoint:\n"+summaryPrefix) {
		t.Fatalf("expected PriorCheckpoint header preserved, got %q", flat)
	}
	if !strings.Contains(flat, "最新玩家请求") {
		t.Fatalf("expected recent tail preserved after truncation, got %q", flat)
	}
}

func TestCompactPreservesHistoryOnSummarizerFailureAndUsesProviders(t *testing.T) {
	var failSummary atomic.Bool
	failSummary.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failSummary.Load() {
			http.Error(w, "summarizer down", http.StatusInternalServerError)
			return
		}
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"choices": []map[string]any{{
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "已总结：继续建家。"},
			}},
			"usage": map[string]any{"prompt_tokens": 500, "total_tokens": 550},
		})
	}))
	defer srv.Close()

	memPath := filepath.Join(t.TempDir(), "mem.json")
	var warnLogs []string
	b := New(Config{
		BaseURL:          srv.URL,
		Model:            "m",
		MaxContextTokens: 1000,
		MemoryPath:       memPath,
		OnLog: func(level, msg string) {
			if level == "WARN" {
				warnLogs = append(warnLogs, msg)
			}
		},
	})
	b.SetTodoProvider(func() string { return "1. [in_progress] 建木屋" })
	b.SetMarkProvider(func() string { return "- home: [10,64,20]" })
	b.SetMilestoneProvider(func() string { return "已入铁器时代" })

	b.history = []Message{
		{Role: "user", Content: "状态：{}\n收到消息：\n[游戏公屏 | Alice] 帮我建个木屋"},
		{Role: "assistant", Content: "好的"},
		{Role: "user", Content: "状态：{\"pos\":[1,64,1]}"},
		{Role: "assistant", Content: "收到"},
		{Role: "user", Content: "继续"},
		{Role: "assistant", Content: "明白"},
	}
	b.lastPromptTokens = 800 // exact 80% threshold

	// 1. Summarizer HTTP 500 failure must preserve existing history & lastPromptTokens
	b.compactIfNeeded(context.Background(), 12)
	if len(b.history) != 6 || b.lastPromptTokens != 800 {
		t.Fatalf("expected history & lastPromptTokens preserved on failure, got len=%d tok=%d", len(b.history), b.lastPromptTokens)
	}
	if len(warnLogs) == 0 {
		t.Fatal("expected WARN log when summarizer fails")
	}

	// 2. Summarizer recovery creates single checkpoint incorporating providers and persists
	failSummary.Store(false)
	b.compactIfNeeded(context.Background(), 12)
	if len(b.history) != 1 || b.lastPromptTokens != 0 {
		t.Fatalf("expected len=1 and lastPromptTokens=0 after compaction, got len=%d tok=%d", len(b.history), b.lastPromptTokens)
	}
	cp, _ := b.history[0].Content.(string)
	for _, want := range []string{"帮我建个木屋", "建木屋", "- home: [10,64,20]", "已入铁器时代", "已总结：继续建家。"} {
		if !strings.Contains(cp, want) {
			t.Fatalf("checkpoint missing %q:\n%s", want, cp)
		}
	}
	if b.GetMetrics()["actionCounts"].(map[string]int)["compact"] != 1 {
		t.Fatalf("expected compact metric recorded")
	}
}

func TestLoadSaveMemoryAndClearHistory(t *testing.T) {
	dir := t.TempDir()
	memPath := filepath.Join(dir, "memory.json")

	// Seed file with leading assistant & tool messages that must be trimmed on load.
	initial := []Message{
		{Role: "assistant", Content: "stale assistant"},
		{Role: "tool", ToolCallID: "old", Name: "observe", Content: "{}"},
		{Role: "user", Content: "real user start"},
		{Role: "assistant", Content: "ok"},
	}
	raw, err := json.Marshal(initial)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memPath, raw, 0644); err != nil {
		t.Fatal(err)
	}

	b := New(Config{MemoryPath: memPath})
	if len(b.history) != 2 || b.history[0].Role != "user" || b.history[0].Content != "real user start" {
		t.Fatalf("expected leading non-user messages trimmed, got %+v", b.history)
	}

	// ClearHistory wipes in-memory history and updates disk
	b.lastPromptTokens = 500
	b.recentOutcomes = []toolOutcome{{Sig: "x"}}
	b.ClearHistory()
	if len(b.history) != 0 || b.lastPromptTokens != 0 || len(b.recentOutcomes) != 0 {
		t.Fatalf("expected ClearHistory to reset state")
	}
	b2 := New(Config{MemoryPath: memPath})
	if len(b2.history) != 0 {
		t.Fatalf("expected cleared memory on disk, got %+v", b2.history)
	}

	// Corrupted JSON file does not panic or fail New
	if err := os.WriteFile(memPath, []byte("{corrupt"), 0644); err != nil {
		t.Fatal(err)
	}
	b3 := New(Config{MemoryPath: memPath})
	if len(b3.history) != 0 {
		t.Fatalf("expected empty history on corrupt memory file, got %+v", b3.history)
	}
}

func TestUpdateRuntimeConfigAndDayRolloverMetrics(t *testing.T) {
	b := New(Config{
		Model:            "model-a",
		ReasoningEffort:  "low",
		MaxContextTokens: 100000,
		Goal:             "old goal",
	})

	// Empty model/effort and <=0 maxContextTokens preserve prior values; goal is trimmed and can be cleared.
	b.UpdateRuntimeConfig("", "", 0, "   new goal   ")
	if b.cfg.Model != "model-a" || b.cfg.ReasoningEffort != "low" || b.cfg.MaxContextTokens != 100000 || b.cfg.Goal != "new goal" {
		t.Fatalf("unexpected cfg after partial update: %+v", b.cfg)
	}

	b.UpdateRuntimeConfig("model-b", "high", 250000, "   ")
	if b.cfg.Model != "model-b" || b.cfg.ReasoningEffort != "high" || b.cfg.MaxContextTokens != 250000 || b.cfg.Goal != "" {
		t.Fatalf("unexpected cfg after full update: %+v", b.cfg)
	}

	// Verify recordUsage caps callHistory at 40 and day rollover resets daily stats.
	for i := 0; i < 45; i++ {
		b.recordUsage(chatUsage{PromptTokens: 100, TotalTokens: 120, CachedTokens: 50}, 15, "observe", "observe")
	}
	m := b.GetMetrics()
	hist := m["history"].([]HistoryEntry)
	if len(hist) != 40 {
		t.Fatalf("expected callHistory capped at 40, got %d", len(hist))
	}
	if m["callCountToday"] != 45 || m["dailyTokens"] != 45*120 || m["cacheRate"] != 50 {
		t.Fatalf("unexpected metrics before rollover: %+v", m)
	}

	// Simulate UTC day change.
	b.mu.Lock()
	b.day = "2000-01-01"
	b.mu.Unlock()
	mAfter := b.GetMetrics()
	if mAfter["callCountToday"] != 0 || mAfter["dailyTokens"] != 0 || mAfter["avgTokens"] != 0 || mAfter["cacheRate"] != 0 {
		t.Fatalf("expected daily counters reset on new UTC day, got %+v", mAfter)
	}
	if mAfter["lastPromptTokens"] != 100 {
		t.Fatalf("expected lastPromptTokens preserved across day rollover, got %v", mAfter["lastPromptTokens"])
	}

	// Concurrent safety under -race
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.UpdateRuntimeConfig("model-c", "medium", 300000, "survive")
			_ = b.GetMetrics()
			b.ClearRecentToolSigs()
			b.SetMaxContextTokens(320000)
			_ = time.Millisecond
		}()
	}
	wg.Wait()
}

func TestChatCompletionsSSEStreamingTextAndParallelToolCalls(t *testing.T) {
	t.Run("streaming_text_with_ttft_stream_ms_and_usage", func(t *testing.T) {
		var gotStream any
		var gotStreamOpts map[string]any
		var gotAccept string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAccept = r.Header.Get("Accept")
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatalf("decode req: %v", err)
			}
			gotStream = req["stream"]
			gotStreamOpts, _ = req["stream_options"].(map[string]any)
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"你好\"}}]}\n\n")
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(25 * time.Millisecond)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"世界\"},\"finish_reason\":\"stop\"}]}\n\n")
			if fl != nil {
				fl.Flush()
			}
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":12,\"total_tokens\":112,\"prompt_tokens_details\":{\"cached_tokens\":80}}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			if fl != nil {
				fl.Flush()
			}
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "hy4-flash"})
		res, err := b.chatWithModel(context.Background(), "hy4-flash", "none", []Message{{Role: "user", Content: "hi"}}, nil, "auto", 256, 5*time.Second)
		if err != nil {
			t.Fatalf("chatWithModel SSE error: %v", err)
		}
		if gotStream != true || gotStreamOpts["include_usage"] != true || !strings.Contains(gotAccept, "text/event-stream") {
			t.Fatalf("expected stream=true & include_usage=true & Accept SSE, got stream=%v opts=%v accept=%q", gotStream, gotStreamOpts, gotAccept)
		}
		if res.Content != "你好世界" || res.FinishReason != "stop" {
			t.Fatalf("unexpected streamed content=%q finish=%q", res.Content, res.FinishReason)
		}
		if res.Usage.PromptTokens != 100 || res.Usage.CompletionTokens != 12 || res.Usage.TotalTokens != 112 || res.Usage.CachedTokens != 80 {
			t.Fatalf("unexpected streamed usage: %+v", res.Usage)
		}
		if res.TTFTMs < 15 || res.StreamMs < 15 || res.LatencyMs < res.TTFTMs+res.StreamMs-1 {
			t.Fatalf("expected real TTFT & StreamMs split, got latency=%d ttft=%d stream=%d", res.LatencyMs, res.TTFTMs, res.StreamMs)
		}
	})

	t.Run("streaming_parallel_tool_calls_and_duplicate_index_guard", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"todo","arguments":"{\"desc"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ription\":\"计划\",\"items\":[]}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"mark","arguments":"{\"action\":\"list\"}"}}]}}]}`,
				// Also test buggy proxy emitting index=0 with a distinct new call ID
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_c","type":"function","function":{"name":"timer","arguments":"{\"action\":\"list\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			}
			for _, c := range chunks {
				fmt.Fprintf(w, "data: %s\n\n", c)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "hy4-flash"})
		res, err := b.chatWithModel(context.Background(), "hy4-flash", "none", []Message{{Role: "user", Content: "go"}}, nil, "auto", 256, 5*time.Second)
		if err != nil {
			t.Fatalf("parallel tool_calls SSE error: %v", err)
		}
		if len(res.ToolCalls) != 3 {
			t.Fatalf("expected 3 assembled tool calls, got %d: %+v", len(res.ToolCalls), res.ToolCalls)
		}
		if res.ToolCalls[0].ID != "call_a" || res.ToolCalls[0].Function.Name != "todo" || res.ToolCalls[0].Function.Arguments != `{"description":"计划","items":[]}` {
			t.Fatalf("unexpected tc[0]: %+v", res.ToolCalls[0])
		}
		if res.ToolCalls[1].ID != "call_b" || res.ToolCalls[1].Function.Name != "mark" {
			t.Fatalf("unexpected tc[1]: %+v", res.ToolCalls[1])
		}
		if res.ToolCalls[2].ID != "call_c" || res.ToolCalls[2].Function.Name != "timer" {
			t.Fatalf("unexpected tc[2]: %+v", res.ToolCalls[2])
		}
	})

	t.Run("crisis_allows_survival_use_eat_while_cancelling_go", func(t *testing.T) {
		tb := newTestToolbox(t)
		tb.World.Health = 5
		tb.World.Food = 14
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Simulate reflex bumping CrisisSeq while LLM is thinking
			tb.World.Mu.Lock()
			tb.World.CrisisSeq++
			tb.World.Mu.Unlock()
			writeJSONResponse(t, w, http.StatusOK, map[string]any{
				"choices": []map[string]any{{
					"finish_reason": "tool_calls",
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{
							{"id": "c_eat", "type": "function", "function": map[string]any{"name": "use", "arguments": `{"description":"紧急进食","action":"eat"}`}},
							{"id": "c_go", "type": "function", "function": map[string]any{"name": "go", "arguments": `{"description":"走路","x":20,"y":64,"z":20}`}},
						},
					},
				}},
			})
		}))
		defer srv.Close()

		b := New(Config{BaseURL: srv.URL, Model: "hy4-flash"})
		if _, _, err := b.Step(context.Background(), "着火残血", tb); err != nil {
			t.Fatalf("Step error: %v", err)
		}
		var eatOut, goOut string
		for _, m := range b.history {
			if m.Role == "tool" && m.ToolCallID == "c_eat" {
				eatOut, _ = m.Content.(string)
			}
			if m.Role == "tool" && m.ToolCallID == "c_go" {
				goOut, _ = m.Content.(string)
			}
		}
		if strings.Contains(eatOut, "crisis_reflex_active") {
			t.Fatalf("survival use(eat) must NOT be cancelled by crisis_reflex_active, got %s", eatOut)
		}
		if !strings.Contains(goOut, "crisis_reflex_active") {
			t.Fatalf("stale go must still be cancelled by crisis_reflex_active, got %s", goOut)
		}
	})
}
