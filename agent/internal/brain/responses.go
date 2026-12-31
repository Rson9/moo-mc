package brain

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/tools"
)

// chatResponsesAPI executes an OpenAI Responses API (/v1/responses) request over SSE streaming
// (stream: true), translating our internal chat messages & tool definitions cleanly to/from
// Responses API items (instructions, input message/function_call/function_call_output, flat tools).
func (b *Brain) chatResponsesAPI(ctx context.Context, model, effort string, messages []Message, toolDefs []tools.ToolDef, toolChoice string, maxTokens int, timeout time.Duration) (*chatResult, error) {
	t0 := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var sysParts []string
	inputItems := make([]any, 0, len(messages))
	for _, m := range messages {
		switch m.Role {
		case "system":
			if s := messageContentText(m.Content); s != "" {
				sysParts = append(sysParts, s)
			}
		case "user":
			parts := userContentToResponsesParts(m.Content)
			if len(parts) > 0 {
				inputItems = append(inputItems, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": parts,
				})
			}
		case "assistant":
			if s := messageContentText(m.Content); s != "" {
				inputItems = append(inputItems, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": []map[string]any{{"type": "output_text", "text": s}},
				})
			}
			for _, tc := range m.ToolCalls {
				args := tc.Function.Arguments
				if args == "" {
					args = "{}"
				}
				inputItems = append(inputItems, map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Function.Name,
					"arguments": args,
				})
			}
		case "tool":
			inputItems = append(inputItems, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  messageContentText(m.Content),
			})
		}
	}

	bodyMap := map[string]any{
		"model":  model,
		"stream": true,
		"input":  inputItems,
	}
	if len(sysParts) > 0 {
		bodyMap["instructions"] = strings.Join(sysParts, "\n\n")
	}
	if effort != "" && effort != "none" && !strings.Contains(strings.ToLower(model), "reasoner") {
		bodyMap["reasoning"] = map[string]any{"effort": effort}
	}
	if maxTokens > 0 {
		bodyMap["max_output_tokens"] = maxTokens
	}
	if len(toolDefs) > 0 {
		flatTools := make([]map[string]any, 0, len(toolDefs))
		for _, td := range toolDefs {
			flatTools = append(flatTools, map[string]any{
				"type":        "function",
				"name":        td.Function.Name,
				"description": td.Function.Description,
				"parameters":  td.Function.Parameters,
			})
		}
		bodyMap["tools"] = flatTools
		bodyMap["parallel_tool_calls"] = true
		if toolChoice == "" {
			toolChoice = "auto"
		}
		bodyMap["tool_choice"] = toolChoice
	}

	rawBody, _ := json.Marshal(bodyMap)
	endpoint := strings.TrimRight(b.cfg.BaseURL, "/") + "/responses"
	req, err := http.NewRequestWithContext(reqCtx, "POST", endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if b.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+b.cfg.APIKey)
	}
	if b.cfg.SessionID != "" {
		req.Header.Set("x-opencode-session", b.cfg.SessionID)
	}
	for k, v := range b.cfg.ExtraHeaders {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	ttftMs := time.Since(t0).Milliseconds()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		respBytes, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("LLM HTTP %d: %s", resp.StatusCode, truncateRunes(string(respBytes), 200))
	}

	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ctype, "application/json") && !strings.Contains(ctype, "text/event-stream") {
		respBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		totalMs := time.Since(t0).Milliseconds()
		out, err := parseResponsesObject(respBytes, totalMs)
		if out != nil {
			out.TTFTMs = ttftMs
			if totalMs >= ttftMs {
				out.StreamMs = totalMs - ttftMs
			}
		}
		return out, err
	}

	return parseResponsesSSE(resp.Body, t0)
}

func messageContentText(content any) string {
	switch v := content.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func userContentToResponsesParts(content any) []map[string]any {
	switch v := content.(type) {
	case nil:
		return nil
	case string:
		if v == "" {
			return nil
		}
		return []map[string]any{{"type": "input_text", "text": v}}
	case []any:
		var out []map[string]any
		for _, el := range v {
			m, ok := el.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "text", "input_text":
				if txt, _ := m["text"].(string); txt != "" {
					out = append(out, map[string]any{"type": "input_text", "text": txt})
				}
			case "image_url":
				if imgObj, ok := m["image_url"].(map[string]any); ok {
					if u, _ := imgObj["url"].(string); u != "" {
						out = append(out, map[string]any{"type": "input_image", "image_url": u})
					}
				}
			}
		}
		return out
	default:
		s := messageContentText(v)
		if s == "" {
			return nil
		}
		return []map[string]any{{"type": "input_text", "text": s}}
	}
}

type responsesPayload struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Error  *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Usage struct {
		InputTokens        int `json:"input_tokens"`
		OutputTokens       int `json:"output_tokens"`
		TotalTokens        int `json:"total_tokens"`
		InputTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

func convertResponsesPayload(p *responsesPayload, latencyMs int64) (*chatResult, error) {
	if p.Error != nil && p.Error.Message != "" {
		return nil, fmt.Errorf("LLM responses error (%s): %s", p.Error.Code, p.Error.Message)
	}
	var textParts []string
	var tcs []ToolCall
	for _, item := range p.Output {
		switch item.Type {
		case "message":
			for _, c := range item.Content {
				if (c.Type == "output_text" || c.Type == "text") && c.Text != "" {
					textParts = append(textParts, c.Text)
				}
			}
		case "function_call":
			var tc ToolCall
			tc.ID = item.CallID
			if tc.ID == "" {
				tc.ID = item.ID
			}
			tc.Type = "function"
			tc.Function.Name = item.Name
			tc.Function.Arguments = item.Arguments
			tcs = append(tcs, tc)
		}
	}
	finish := "stop"
	if len(tcs) > 0 {
		finish = "tool_calls"
	}
	if p.Status == "incomplete" && p.IncompleteDetails != nil && p.IncompleteDetails.Reason == "max_output_tokens" {
		finish = "length"
	}
	tot := p.Usage.TotalTokens
	if tot == 0 {
		tot = p.Usage.InputTokens + p.Usage.OutputTokens
	}
	return &chatResult{
		Content:      strings.Join(textParts, ""),
		ToolCalls:    tcs,
		FinishReason: finish,
		Usage: chatUsage{
			PromptTokens:     p.Usage.InputTokens,
			CompletionTokens: p.Usage.OutputTokens,
			TotalTokens:      tot,
			CachedTokens:     p.Usage.InputTokensDetails.CachedTokens,
		},
		LatencyMs: latencyMs,
	}, nil
}

func parseResponsesObject(raw []byte, latencyMs int64) (*chatResult, error) {
	var errWrap struct {
		Error *struct {
			Message string `json:"message"`
			Type    string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &errWrap) == nil && errWrap.Error != nil && errWrap.Error.Message != "" {
		return nil, fmt.Errorf("LLM responses error (%s): %s", errWrap.Error.Type, errWrap.Error.Message)
	}
	var p responsesPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return convertResponsesPayload(&p, latencyMs)
}

func parseResponsesSSE(r io.Reader, t0 time.Time) (*chatResult, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var (
		completed   *responsesPayload
		textBuf     strings.Builder
		fallbackTCs []ToolCall
		seenCallIDs       = map[string]bool{}
		ttftMs      int64 = -1
	)
	markFirstDelta := func() {
		if ttftMs < 0 {
			ttftMs = time.Since(t0).Milliseconds()
		}
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "event:") {
			continue
		}
		if strings.HasPrefix(line, "{") {
			// Some proxies emit bare JSON error lines instead of SSE "data: " frames.
			var errObj struct {
				Error *struct {
					Message string `json:"message"`
					Type    string `json:"type"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(line), &errObj) == nil && errObj.Error != nil && errObj.Error.Message != "" {
				return nil, fmt.Errorf("LLM responses error (%s): %s", errObj.Error.Type, errObj.Error.Message)
			}
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var env struct {
			Type     string            `json:"type"`
			Delta    string            `json:"delta"`
			Response *responsesPayload `json:"response"`
			Error    *struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
			Item *struct {
				Type      string `json:"type"`
				ID        string `json:"id"`
				CallID    string `json:"call_id"`
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"item"`
		}
		if err := json.Unmarshal([]byte(payload), &env); err != nil {
			continue
		}
		switch env.Type {
		case "error":
			if env.Error != nil {
				return nil, fmt.Errorf("LLM responses stream error (%s): %s", env.Error.Code, env.Error.Message)
			}
			return nil, fmt.Errorf("LLM responses stream error: %s", truncateRunes(payload, 200))
		case "response.failed":
			if env.Response != nil && env.Response.Error != nil {
				return nil, fmt.Errorf("LLM responses failed (%s): %s", env.Response.Error.Code, env.Response.Error.Message)
			}
			return nil, fmt.Errorf("LLM responses failed: %s", truncateRunes(payload, 200))
		case "response.output_text.delta":
			markFirstDelta()
			textBuf.WriteString(env.Delta)
		case "response.function_call_arguments.delta", "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.output_item.added":
			markFirstDelta()
		case "response.output_item.done":
			markFirstDelta()
			if env.Item != nil && env.Item.Type == "function_call" {
				cid := env.Item.CallID
				if cid == "" {
					cid = env.Item.ID
				}
				if !seenCallIDs[cid] {
					seenCallIDs[cid] = true
					var tc ToolCall
					tc.ID = cid
					tc.Type = "function"
					tc.Function.Name = env.Item.Name
					tc.Function.Arguments = env.Item.Arguments
					fallbackTCs = append(fallbackTCs, tc)
				}
			}
		case "response.completed", "response.incomplete":
			if env.Response != nil {
				completed = env.Response
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("LLM responses stream read: %w", err)
	}
	latencyMs := time.Since(t0).Milliseconds()
	if ttftMs < 0 {
		ttftMs = latencyMs
	}
	streamMs := latencyMs - ttftMs
	if streamMs < 0 {
		streamMs = 0
	}
	if completed != nil {
		res, err := convertResponsesPayload(completed, latencyMs)
		if err != nil {
			return nil, err
		}
		res.TTFTMs = ttftMs
		res.StreamMs = streamMs
		if res.Content == "" && textBuf.Len() > 0 {
			res.Content = textBuf.String()
		}
		if len(res.ToolCalls) == 0 && len(fallbackTCs) > 0 {
			res.ToolCalls = fallbackTCs
			res.FinishReason = "tool_calls"
		}
		return res, nil
	}
	if textBuf.Len() > 0 || len(fallbackTCs) > 0 {
		finish := "stop"
		if len(fallbackTCs) > 0 {
			finish = "tool_calls"
		}
		return &chatResult{
			Content:      textBuf.String(),
			ToolCalls:    fallbackTCs,
			FinishReason: finish,
			LatencyMs:    latencyMs,
			TTFTMs:       ttftMs,
			StreamMs:     streamMs,
		}, nil
	}
	return nil, fmt.Errorf("LLM responses stream ended without response.completed")
}
