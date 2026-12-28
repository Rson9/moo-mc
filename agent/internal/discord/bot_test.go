package discord

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/bwmarrin/discordgo"
)

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newMockSession(t *testing.T, botID string, fn rtFunc) *discordgo.Session {
	t.Helper()
	dg, err := discordgo.New("Bot fake-token")
	if err != nil {
		t.Fatalf("discordgo.New: %v", err)
	}
	dg.Client = &http.Client{Transport: fn}
	dg.State = discordgo.NewState()
	dg.State.User = &discordgo.User{ID: botID, Username: "moo-bot"}
	return dg
}

func TestNewAndNilSafety(t *testing.T) {
	for _, tok := range []string{"", "   ", "\t\n"} {
		if b := New(Config{Token: tok}); b != nil {
			t.Fatalf("expected nil Bot for blank token %q", tok)
		}
	}

	b := New(Config{Token: "abc"})
	if b == nil {
		t.Fatal("expected non-nil Bot")
	}

	// Nil receiver safety across all public methods
	var nilBot *Bot
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	nilBot.Run(ctx) // must not panic
	b.Run(ctx)      // pre-cancelled ctx must return immediately without dialing

	if err := nilBot.SendText("ch1", "hello"); err != nil {
		t.Fatalf("nilBot.SendText = %v, want nil", err)
	}
	if err := nilBot.SendImage("ch1", "map.png", []byte{1, 2}); err != nil {
		t.Fatalf("nilBot.SendImage = %v, want nil", err)
	}

	// Unconfigured / disconnected session safety
	if err := b.SendText("", "hello"); err != nil {
		t.Fatalf("empty chatID SendText = %v, want nil", err)
	}
	if err := b.SendText("ch1", "   "); err != nil {
		t.Fatalf("blank content SendText = %v, want nil", err)
	}
	if err := b.SendText("ch1", "hello"); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("disconnected SendText = %v, want not connected error", err)
	}

	if err := b.SendImage("", "map.png", []byte{1}); err != nil {
		t.Fatalf("empty chatID SendImage = %v, want nil", err)
	}
	if err := b.SendImage("ch1", "map.png", nil); err != nil {
		t.Fatalf("empty bytes SendImage = %v, want nil", err)
	}
	if err := b.SendImage("ch1", "map.png", []byte{1}); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("disconnected SendImage = %v, want not connected error", err)
	}
}

func TestHandleMessageFilteringAndFormatting(t *testing.T) {
	type msgEvent struct {
		userID, chatID, chatType, displayName, text string
	}

	const botID = "bot-123"
	const allowedChan = "chan-allowed"
	const otherChan = "chan-other"

	tests := []struct {
		name             string
		allowedChannelID string
		botIDOnBot       string
		msg              *discordgo.MessageCreate
		want             *msgEvent
	}{
		{
			name: "nil message",
			msg:  nil,
			want: nil,
		},
		{
			name: "nil author",
			msg:  &discordgo.MessageCreate{Message: &discordgo.Message{Content: "hi"}},
			want: nil,
		},
		{
			name: "ignore bot author",
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				Author:  &discordgo.User{ID: "u-bot", Bot: true, Username: "otherbot"},
				Content: "hi",
			}},
			want: nil,
		},
		{
			name: "ignore self message via session state user",
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				Author:  &discordgo.User{ID: botID, Username: "moo-bot"},
				Content: "echo",
			}},
			want: nil,
		},
		{
			name:             "guild message in other channel without mention is ignored",
			allowedChannelID: allowedChan,
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				GuildID:   "guild-1",
				ChannelID: otherChan,
				Author:    &discordgo.User{ID: "u1", Username: "alice"},
				Content:   "hello",
			}},
			want: nil,
		},
		{
			name:             "guild message in allowed channel without mention is handled",
			allowedChannelID: allowedChan,
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				GuildID:   "guild-1",
				ChannelID: allowedChan,
				Author:    &discordgo.User{ID: "u1", Username: "alice", GlobalName: " Alice W "},
				Content:   "  status?  ",
			}},
			want: &msgEvent{"u1", allowedChan, "group", "Alice W", "status?"},
		},
		{
			name:             "guild message in other channel WITH mention strips both mention formats",
			allowedChannelID: allowedChan,
			botIDOnBot:       botID,
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				GuildID:   "guild-1",
				ChannelID: otherChan,
				Author:    &discordgo.User{ID: "u2", Username: "bob"},
				Mentions:  []*discordgo.User{{ID: botID}},
				Content:   "<@" + botID + "> mine iron <@!" + botID + ">",
			}},
			want: &msgEvent{"u2", otherChan, "group", "bob", "mine iron"},
		},
		{
			name:             "mention-only message produces empty text and is ignored",
			allowedChannelID: allowedChan,
			botIDOnBot:       botID,
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				GuildID:   "guild-1",
				ChannelID: otherChan,
				Author:    &discordgo.User{ID: "u2", Username: "bob"},
				Mentions:  []*discordgo.User{{ID: botID}},
				Content:   " <@" + botID + ">   <@!" + botID + "> ",
			}},
			want: nil,
		},
		{
			name:             "DM bypasses allowed channel check and uses chatType single",
			allowedChannelID: allowedChan,
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				GuildID:   "",
				ChannelID: "dm-99",
				Author:    &discordgo.User{ID: "u3", Username: "carol"},
				Content:   "secret dm",
			}},
			want: &msgEvent{"u3", "dm-99", "single", "carol", "secret dm"},
		},
		{
			name:             "empty AllowedChannelID allows any guild channel",
			allowedChannelID: "",
			msg: &discordgo.MessageCreate{Message: &discordgo.Message{
				GuildID:   "guild-1",
				ChannelID: otherChan,
				Author:    &discordgo.User{ID: "u4", Username: "dave"},
				Content:   "open channel",
			}},
			want: &msgEvent{"u4", otherChan, "group", "dave", "open channel"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got *msgEvent
			b := New(Config{
				Token:            "tok",
				AllowedChannelID: tc.allowedChannelID,
				OnMessage: func(userID, chatID, chatType, displayName, text string) {
					got = &msgEvent{userID, chatID, chatType, displayName, text}
				},
			})
			b.botID = tc.botIDOnBot
			s := newMockSession(t, botID, nil)
			b.handleMessage(s, tc.msg)

			if tc.want == nil {
				if got != nil {
					t.Fatalf("got event %+v, want nil", *got)
				}
				return
			}
			if got == nil || *got != *tc.want {
				t.Fatalf("got event %+v, want %+v", got, *tc.want)
			}
		})
	}

	// Nil OnMessage callback must not panic
	bNoCB := New(Config{Token: "tok"})
	bNoCB.handleMessage(newMockSession(t, botID, nil), &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ChannelID: "c1",
			Author:    &discordgo.User{ID: "u1", Username: "u1"},
			Content:   "hi",
		},
	})
}

func TestHandleMessageWithAttachmentsAndInbox(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			_, _ = w.Write([]byte("PNGDATA"))
		case "/empty":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	inbox := t.TempDir()
	var gotText string
	var logs []string
	b := New(Config{
		Token:    "tok",
		InboxDir: inbox,
		OnLog: func(level, msg string) {
			logs = append(logs, level+":"+msg)
		},
		OnMessage: func(_, _, _, _, text string) {
			gotText = text
		},
	})

	s := newMockSession(t, "bot-1", nil)
	b.handleMessage(s, &discordgo.MessageCreate{
		Message: &discordgo.Message{
			ChannelID: "c1",
			Author:    &discordgo.User{ID: "u1", Username: "alice"},
			Content:   "look at this",
			Attachments: []*discordgo.MessageAttachment{
				{URL: "", Filename: "ignored.png"},
				{URL: srv.URL + "/ok.png", Filename: "../../traversal/shot.png"},
				{URL: srv.URL + "/ok.png", Filename: ""},
				{URL: srv.URL + "/empty", Filename: "empty.bin"},
			},
		},
	})

	// Path traversal stripped via filepath.Base
	expectedShot := filepath.Join(inbox, "shot.png")
	data, err := os.ReadFile(expectedShot)
	if err != nil || string(data) != "PNGDATA" {
		t.Fatalf("saved attachment = (%q, %v), want PNGDATA", string(data), err)
	}
	if !strings.Contains(gotText, "look at this") ||
		!strings.Contains(gotText, "[Discord发来附件: "+expectedShot+"]") ||
		!strings.Contains(gotText, ".bin]") {
		t.Fatalf("unexpected formatted text: %q", gotText)
	}

	// Empty InboxDir skips download cleanly
	bNoInbox := New(Config{Token: "tok"})
	if saved := bNoInbox.downloadAttachment(srv.URL+"/ok.png", "a.png"); saved != "" {
		t.Fatalf("expected empty string when InboxDir unset, got %q", saved)
	}

	// Unreachable URL logs warning and returns empty
	if saved := b.downloadAttachment("http://127.0.0.1:1/bad", "a.png"); saved != "" {
		t.Fatalf("expected empty string on dial error, got %q", saved)
	}
	if len(logs) == 0 || !strings.HasPrefix(logs[0], "WARN:") {
		t.Fatalf("expected WARN log on download failure, got %v", logs)
	}
}

func TestDownloadAttachmentRejectsHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("404 Not Found"))
	}))
	defer srv.Close()

	inbox := t.TempDir()
	b := New(Config{Token: "tok", InboxDir: inbox})
	if saved := b.downloadAttachment(srv.URL+"/missing.png", "missing.png"); saved != "" {
		t.Fatalf("downloadAttachment saved HTTP 404 body to %q; want empty string", saved)
	}
	if _, err := os.Stat(filepath.Join(inbox, "missing.png")); !os.IsNotExist(err) {
		t.Fatalf("HTTP 404 error body should not be written to inbox")
	}
}

func TestSendTextChunkingAndSendImage(t *testing.T) {
	var mu sync.Mutex
	var sentTexts []string
	var uploadBody string
	var uploadCT string

	sess := newMockSession(t, "bot-1", func(r *http.Request) (*http.Response, error) {
		bodyBytes, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(r.Header.Get("Content-Type"), "multipart/form-data") {
			uploadBody = string(bodyBytes)
			uploadCT = r.Header.Get("Content-Type")
		} else {
			var payload struct {
				Content string `json:"content"`
			}
			_ = json.Unmarshal(bodyBytes, &payload)
			sentTexts = append(sentTexts, payload.Content)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"msg-1","channel_id":"ch-1"}`)),
		}, nil
	})

	b := New(Config{Token: "tok"})
	b.session = sess

	// 4000 multi-byte runes -> must split into 1900 + 1900 + 200 without corrupting UTF-8
	longMsg := strings.Repeat("世", 4000)
	if err := b.SendText("ch-1", longMsg); err != nil {
		t.Fatalf("SendText err: %v", err)
	}
	if len(sentTexts) != 3 {
		t.Fatalf("chunk count = %d, want 3", len(sentTexts))
	}
	if utf8.RuneCountInString(sentTexts[0]) != 1900 ||
		utf8.RuneCountInString(sentTexts[1]) != 1900 ||
		utf8.RuneCountInString(sentTexts[2]) != 200 {
		t.Fatalf("unexpected chunk rune counts: %d, %d, %d",
			utf8.RuneCountInString(sentTexts[0]),
			utf8.RuneCountInString(sentTexts[1]),
			utf8.RuneCountInString(sentTexts[2]))
	}
	if strings.Join(sentTexts, "") != longMsg {
		t.Fatal("reassembled chunks do not match original message")
	}

	// SendImage with default filename
	pngData := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a}
	if err := b.SendImage("ch-1", "", pngData); err != nil {
		t.Fatalf("SendImage err: %v", err)
	}
	if !strings.Contains(uploadCT, "multipart/form-data") ||
		!strings.Contains(uploadBody, "moo_agent_map.png") ||
		!strings.Contains(uploadBody, string(pngData)) {
		t.Fatalf("unexpected multipart upload: ct=%q body=%q", uploadCT, uploadBody)
	}

	// Error propagation on API failure
	errSess := newMockSession(t, "bot-1", func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Status:     "403 Forbidden",
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"message":"Missing Permissions"}`)),
		}, nil
	})
	b.session = errSess
	if err := b.SendText("ch-1", "hi"); err == nil {
		t.Fatal("expected error on 403 response")
	}
	if err := b.SendImage("ch-1", "custom.png", pngData); err == nil {
		t.Fatal("expected error on 403 response")
	}
}
