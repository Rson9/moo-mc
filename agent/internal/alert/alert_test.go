package alert

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"mime"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNotifierCooldownAndResolve(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	done := make(chan struct{}, 10)

	n := New(Config{
		SMTPHost: "smtp.example.com",
		SMTPPort: 465,
		From:     "bot@example.com",
		To:       []string{"owner@example.com"},
		Cooldown: 100 * time.Millisecond,
	})
	n.sendFn = func(subject, body string) error {
		mu.Lock()
		sent = append(sent, subject)
		mu.Unlock()
		done <- struct{}{}
		return nil
	}

	// First trigger sends immediately; second within cooldown is deduplicated.
	n.Trigger("llm_quota", "额度耗尽", "429")
	<-done
	n.Trigger("llm_quota", "额度耗尽", "429 again")
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	if len(sent) != 1 {
		t.Fatalf("expected 1 alert within cooldown, got %d: %v", len(sent), sent)
	}
	mu.Unlock()

	// Resolve sends recovery notice once; duplicate resolve is ignored.
	n.Resolve("llm_quota", "额度恢复", "HTTP 200")
	<-done
	n.Resolve("llm_quota", "额度恢复", "duplicate")
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("expected 2 emails (alert + recovery), got %d: %v", len(sent), sent)
	}
}

func TestParseRecipients(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", []string{}},
		{"  , ; ", []string{}},
		{"a@example.com", []string{"a@example.com"}},
		{" a@example.com , b@example.com ; c@example.com ; ", []string{"a@example.com", "b@example.com", "c@example.com"}},
	}
	for _, tc := range cases {
		got := ParseRecipients(tc.in)
		if len(got) != len(tc.want) {
			t.Fatalf("ParseRecipients(%q) = %v, want %v", tc.in, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("ParseRecipients(%q)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
			}
		}
	}
}

func TestEnabledAndSendNowWhenUnconfigured(t *testing.T) {
	var nilNotifier *Notifier
	if nilNotifier.Enabled() {
		t.Fatal("nil notifier should not be Enabled")
	}
	if err := nilNotifier.SendNow("hi", "body"); err == nil {
		t.Fatal("nil notifier SendNow should return error")
	}
	// Trigger/Resolve on nil or unconfigured notifier should not panic.
	nilNotifier.Trigger("k", "t", "b")
	nilNotifier.Resolve("k", "t", "b")

	cases := []Config{
		{SMTPUser: "u@example.com", To: []string{"to@example.com"}},                       // missing SMTPHost
		{SMTPHost: "smtp.example.com", To: []string{"to@example.com"}},                   // missing From & SMTPUser
		{SMTPHost: "smtp.example.com", From: "f@example.com", To: []string{"  ", ""}},    // empty To after trim
	}
	for i, cfg := range cases {
		n := New(cfg)
		if n.Enabled() {
			t.Fatalf("case %d: expected Enabled=false", i)
		}
		err := n.SendNow("test", "body")
		if err == nil || !strings.Contains(err.Error(), "not configured") {
			t.Fatalf("case %d: expected not configured error, got %v", i, err)
		}
	}

	// Defaults & From fallback to SMTPUser
	n := New(Config{
		SMTPHost: "smtp.example.com",
		SMTPUser: "user@example.com",
		To:       []string{" a@example.com ", ""},
	})
	if !n.Enabled() {
		t.Fatal("expected Enabled=true when host, SMTPUser, and valid To provided")
	}
	if n.cfg.From != "user@example.com" || n.cfg.SMTPPort != 465 || n.cfg.Cooldown != 30*time.Minute || n.cfg.SubjectPrefix != "[moo-agent]" {
		t.Fatalf("unexpected defaults: %+v", n.cfg)
	}
	var gotSubj, gotBody string
	n.sendFn = func(subject, body string) error {
		gotSubj, gotBody = subject, body
		return nil
	}
	if err := n.SendNow("测试标题", "hello"); err != nil {
		t.Fatalf("SendNow failed: %v", err)
	}
	if gotSubj != "[moo-agent] 测试标题" || gotBody != "hello" {
		t.Fatalf("unexpected SendNow payload: subj=%q body=%q", gotSubj, gotBody)
	}
}

func TestCooldownExpiryReAlertAndIndependentKeys(t *testing.T) {
	var mu sync.Mutex
	var subjects []string
	var logs []string
	sentCh := make(chan string, 16)

	n := New(Config{
		SMTPHost:      "smtp.example.com",
		SMTPPort:      587,
		From:          "bot@example.com",
		To:            []string{"ops@example.com"},
		Cooldown:      40 * time.Millisecond,
		SubjectPrefix: "[prod]",
		OnLog: func(level, msg string) {
			mu.Lock()
			logs = append(logs, level+":"+msg)
			mu.Unlock()
		},
	})
	n.sendFn = func(subject, body string) error {
		mu.Lock()
		subjects = append(subjects, subject)
		mu.Unlock()
		sentCh <- subject
		return nil
	}

	// Independent keys fire independently without interfering with each other's cooldown.
	n.Trigger("key_a", "A down", "err A1")
	n.Trigger("key_b", "B down", "err B1")
	s1 := <-sentCh
	s2 := <-sentCh
	if !strings.Contains(s1+s2, "A down") || !strings.Contains(s1+s2, "B down") {
		t.Fatalf("expected both keys to alert independently, got %q and %q", s1, s2)
	}

	// Wait past cooldown so key_a re-alerts.
	time.Sleep(55 * time.Millisecond)
	n.Trigger("key_a", "A still down", "err A2")
	select {
	case s3 := <-sentCh:
		if !strings.Contains(s3, "[prod] [告警] A still down") {
			t.Fatalf("unexpected re-alert subject: %q", s3)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cooldown-expired re-alert")
	}

	// Resolving key_a clears key_a only; immediate re-trigger of key_a fires right away.
	n.Resolve("key_a", "A ok", "recovered")
	select {
	case rec := <-sentCh:
		if !strings.Contains(rec, "[prod] [恢复] A ok") {
			t.Fatalf("unexpected resolve subject: %q", rec)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for resolve email")
	}
	n.Trigger("key_a", "A flapped", "err A3")
	select {
	case flap := <-sentCh:
		if !strings.Contains(flap, "A flapped") {
			t.Fatalf("expected immediate re-alert after resolve, got %q", flap)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for post-resolve re-alert")
	}

	// Error path logs WARN in Trigger and Resolve.
	n.sendFn = func(subject, body string) error {
		sentCh <- "err:" + subject
		return fmt.Errorf("smtp down")
	}
	n.Trigger("key_err", "Err alert", "boom")
	<-sentCh
	n.Resolve("key_err", "Err resolve", "ok")
	<-sentCh
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	warnCount := 0
	for _, l := range logs {
		if strings.HasPrefix(l, "WARN:") {
			warnCount++
		}
	}
	if warnCount < 2 {
		t.Fatalf("expected at least 2 WARN logs on send errors, got logs=%v", logs)
	}
}

type mockSMTPBehavior struct {
	advertiseAuth     bool
	advertiseStartTLS bool
	rejectGreeting    bool
	rejectAuth        bool
	rejectMail        bool
	rejectRcpt        string
	rejectData        bool
	rejectDot         bool
}

type capturedSMTP struct {
	mailFrom string
	rcptTo   []string
	authLine string
	rawData  string
}

func startMockSMTPServer(t *testing.T, beh mockSMTPBehavior) (int, <-chan capturedSMTP, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock smtp: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	capCh := make(chan capturedSMTP, 4)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				rw := bufio.NewReadWriter(bufio.NewReader(c), bufio.NewWriter(c))
				writeLine := func(s string) {
					_, _ = rw.WriteString(s + "\r\n")
					_ = rw.Flush()
				}
				if beh.rejectGreeting {
					writeLine("421 127.0.0.1 Service unavailable")
					return
				}
				writeLine("220 127.0.0.1 ESMTP mock")

				var cap capturedSMTP
				for {
					line, err := rw.ReadString('\n')
					if err != nil {
						return
					}
					line = strings.TrimRight(line, "\r\n")
					upper := strings.ToUpper(line)
					switch {
					case strings.HasPrefix(upper, "EHLO "):
						var exts []string
						if beh.advertiseStartTLS {
							exts = append(exts, "STARTTLS")
						}
						if beh.advertiseAuth {
							exts = append(exts, "AUTH PLAIN")
						}
						if len(exts) == 0 {
							writeLine("250 127.0.0.1")
						} else {
							writeLine("250-127.0.0.1")
							for i, ext := range exts {
								if i == len(exts)-1 {
									writeLine("250 " + ext)
								} else {
									writeLine("250-" + ext)
								}
							}
						}
					case strings.HasPrefix(upper, "STARTTLS"):
						writeLine("502 STARTTLS not implemented")
					case strings.HasPrefix(upper, "AUTH "):
						cap.authLine = line
						if beh.rejectAuth {
							writeLine("535 5.7.8 Authentication failed")
						} else {
							writeLine("235 2.7.0 Authentication successful")
						}
					case strings.HasPrefix(upper, "MAIL FROM:"):
						cap.mailFrom = strings.TrimSpace(line[len("MAIL FROM:"):])
						if beh.rejectMail {
							writeLine("550 5.1.0 Sender rejected")
						} else {
							writeLine("250 2.1.0 OK")
						}
					case strings.HasPrefix(upper, "RCPT TO:"):
						rcpt := strings.TrimSpace(line[len("RCPT TO:"):])
						cap.rcptTo = append(cap.rcptTo, rcpt)
						if beh.rejectRcpt != "" && strings.Contains(rcpt, beh.rejectRcpt) {
							writeLine("550 5.1.1 User unknown")
						} else {
							writeLine("250 2.1.5 OK")
						}
					case upper == "DATA":
						if beh.rejectData {
							writeLine("554 5.5.1 DATA rejected")
							continue
						}
						writeLine("354 End data with <CR><LF>.<CR><LF>")
						var bodyLines []string
						for {
							dl, err := rw.ReadString('\n')
							if err != nil {
								return
							}
							dl = strings.TrimRight(dl, "\r\n")
							if dl == "." {
								break
							}
							if strings.HasPrefix(dl, "..") {
								dl = dl[1:]
							}
							bodyLines = append(bodyLines, dl)
						}
						cap.rawData = strings.Join(bodyLines, "\r\n")
						if beh.rejectDot {
							writeLine("550 5.7.1 Message rejected")
						} else {
							writeLine("250 2.0.0 Queued")
							capCh <- cap
						}
					case upper == "QUIT":
						writeLine("221 2.0.0 Bye")
						return
					default:
						writeLine("500 5.5.2 Unknown command")
					}
				}
			}(conn)
		}
	}()

	cleanup := func() {
		_ = ln.Close()
		<-done
	}
	return port, capCh, cleanup
}

func TestSendSMTPPlainMultiRecipientAndUTF8Headers(t *testing.T) {
	port, capCh, cleanup := startMockSMTPServer(t, mockSMTPBehavior{advertiseAuth: true})
	defer cleanup()

	n := New(Config{
		SMTPHost:      "127.0.0.1",
		SMTPPort:      port,
		SMTPUser:      "bot@example.com",
		SMTPPass:      "s3cr3t",
		From:          "alert@example.com",
		To:            ParseRecipients("alice@example.com; bob@example.com"),
		SubjectPrefix: "[moo]",
	})

	err := n.SendNow("服务器告警：血量危急", "第一行\n第二行")
	if err != nil {
		t.Fatalf("SendNow over mock SMTP failed: %v", err)
	}

	var got capturedSMTP
	select {
	case got = <-capCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mock SMTP capture")
	}

	if got.mailFrom != "<alert@example.com>" {
		t.Fatalf("unexpected MAIL FROM: %q", got.mailFrom)
	}
	if len(got.rcptTo) != 2 || got.rcptTo[0] != "<alice@example.com>" || got.rcptTo[1] != "<bob@example.com>" {
		t.Fatalf("unexpected RCPT TO list: %v", got.rcptTo)
	}
	// Verify AUTH PLAIN sent \x00bot@example.com\x00s3cr3t
	wantAuth := "AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00bot@example.com\x00s3cr3t"))
	if got.authLine != wantAuth {
		t.Fatalf("unexpected AUTH line: %q, want %q", got.authLine, wantAuth)
	}

	// Verify headers and MIME Q-encoded UTF-8 subject + CRLF-normalized body.
	parts := strings.SplitN(got.rawData, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("expected header/body separator in rawData: %q", got.rawData)
	}
	headers, body := parts[0], parts[1]
	if !strings.Contains(headers, "From: alert@example.com\r\n") {
		t.Fatalf("missing From header: %s", headers)
	}
	if !strings.Contains(headers, "To: alice@example.com, bob@example.com\r\n") {
		t.Fatalf("missing multi-recipient To header: %s", headers)
	}
	if !strings.Contains(headers, "MIME-Version: 1.0\r\n") || !strings.Contains(headers, "Content-Type: text/plain; charset=UTF-8") {
		t.Fatalf("missing MIME/Content-Type headers: %s", headers)
	}
	var rawSubj string
	for _, line := range strings.Split(headers, "\r\n") {
		if strings.HasPrefix(line, "Subject: ") {
			rawSubj = strings.TrimPrefix(line, "Subject: ")
		}
	}
	if !strings.Contains(rawSubj, "=?utf-8?") {
		t.Fatalf("expected RFC 2047 UTF-8 encoded Subject, got %q", rawSubj)
	}
	dec := new(mime.WordDecoder)
	decodedSubj, err := dec.DecodeHeader(rawSubj)
	if err != nil {
		t.Fatalf("DecodeHeader(%q) error: %v", rawSubj, err)
	}
	if decodedSubj != "[moo] 服务器告警：血量危急" {
		t.Fatalf("decoded subject = %q, want %q", decodedSubj, "[moo] 服务器告警：血量危急")
	}
	if body != "第一行\r\n第二行" {
		t.Fatalf("expected CRLF-normalized body, got %q", body)
	}
}

func TestSendSMTPErrorPaths(t *testing.T) {
	// 1. Dial failure on closed port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	nClosed := New(Config{
		SMTPHost: "127.0.0.1",
		SMTPPort: closedPort,
		From:     "a@example.com",
		To:       []string{"b@example.com"},
	})
	if err := nClosed.SendNow("t", "b"); err == nil || !strings.Contains(err.Error(), "smtp dial") {
		t.Fatalf("expected smtp dial error, got %v", err)
	}

	errCases := []struct {
		name    string
		beh     mockSMTPBehavior
		user    string
		pass    string
		wantSub string
	}{
		{"bad_greeting", mockSMTPBehavior{rejectGreeting: true}, "", "", "smtp new client"},
		{"starttls_fail", mockSMTPBehavior{advertiseStartTLS: true}, "", "", "smtp starttls"},
		{"auth_fail", mockSMTPBehavior{advertiseAuth: true, rejectAuth: true}, "u", "p", "smtp auth"},
		{"mail_from_fail", mockSMTPBehavior{rejectMail: true}, "", "", "smtp mail from"},
		{"rcpt_fail", mockSMTPBehavior{rejectRcpt: "bob@"}, "", "", "smtp rcpt bob@example.com"},
		{"data_cmd_fail", mockSMTPBehavior{rejectData: true}, "", "", "smtp data"},
		{"data_dot_fail", mockSMTPBehavior{rejectDot: true}, "", "", "smtp close data"},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			port, _, cleanup := startMockSMTPServer(t, tc.beh)
			defer cleanup()
			n := New(Config{
				SMTPHost: "127.0.0.1",
				SMTPPort: port,
				SMTPUser: tc.user,
				SMTPPass: tc.pass,
				From:     "a@example.com",
				To:       []string{"alice@example.com", "bob@example.com"},
			})
			err := n.SendNow("subj", "body")
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("expected error containing %q, got %v", tc.wantSub, err)
			}
		})
	}
}

