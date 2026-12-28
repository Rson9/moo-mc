package alert

import (
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config configures SMTP email alerting for moo-agent operational incidents.
type Config struct {
	SMTPHost      string
	SMTPPort      int
	SMTPUser      string
	SMTPPass      string
	From          string
	To            []string
	Cooldown      time.Duration
	SubjectPrefix string
	OnLog         func(level, msg string)
}

type alertState struct {
	active     bool
	lastSentAt time.Time
}

// Notifier sends deduplicated email alerts (and recovery notices) over SMTP.
type Notifier struct {
	cfg    Config
	mu     sync.Mutex
	states map[string]*alertState
	sendFn func(subject, body string) error // overridable in tests
}

func New(cfg Config) *Notifier {
	if cfg.SMTPPort <= 0 {
		cfg.SMTPPort = 465
	}
	if cfg.From == "" {
		cfg.From = cfg.SMTPUser
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 30 * time.Minute
	}
	if cfg.SubjectPrefix == "" {
		cfg.SubjectPrefix = "[moo-agent]"
	}
	var cleaned []string
	for _, r := range cfg.To {
		r = strings.TrimSpace(r)
		if r != "" {
			cleaned = append(cleaned, r)
		}
	}
	cfg.To = cleaned
	n := &Notifier{
		cfg:    cfg,
		states: make(map[string]*alertState),
	}
	n.sendFn = n.sendSMTP
	return n
}

func (n *Notifier) Enabled() bool {
	return n != nil && n.cfg.SMTPHost != "" && n.cfg.From != "" && len(n.cfg.To) > 0
}

func (n *Notifier) log(level, msg string) {
	if n != nil && n.cfg.OnLog != nil {
		n.cfg.OnLog(level, msg)
	}
}

// Trigger fires an alert for key if it has not been sent within Cooldown.
// Delivery is asynchronous so callers (thinkLoop/watchdog) are never blocked.
func (n *Notifier) Trigger(key, title, body string) {
	if !n.Enabled() {
		return
	}
	now := time.Now()
	n.mu.Lock()
	st := n.states[key]
	if st == nil {
		st = &alertState{}
		n.states[key] = st
	}
	if st.active && !st.lastSentAt.IsZero() && now.Sub(st.lastSentAt) < n.cfg.Cooldown {
		n.mu.Unlock()
		return
	}
	st.active = true
	st.lastSentAt = now
	n.mu.Unlock()

	subject := fmt.Sprintf("%s [告警] %s", n.cfg.SubjectPrefix, title)
	fullBody := fmt.Sprintf("时间: %s\n告警类型: %s\n标题: %s\n\n%s\n",
		now.Format("2006-01-02 15:04:05 MST"), key, title, strings.TrimSpace(body))
	go func() {
		if err := n.sendFn(subject, fullBody); err != nil {
			n.log("WARN", fmt.Sprintf("告警邮件发送失败 (%s): %v", key, err))
			return
		}
		n.log("SYS", fmt.Sprintf("已发送告警邮件 (%s) -> %s", key, strings.Join(n.cfg.To, ",")))
	}()
}

// Resolve clears an active alert key and sends a recovery email if the alert had fired.
func (n *Notifier) Resolve(key, title, body string) {
	if !n.Enabled() {
		return
	}
	n.mu.Lock()
	st := n.states[key]
	if st == nil || !st.active {
		n.mu.Unlock()
		return
	}
	st.active = false
	n.mu.Unlock()

	now := time.Now()
	subject := fmt.Sprintf("%s [恢复] %s", n.cfg.SubjectPrefix, title)
	fullBody := fmt.Sprintf("时间: %s\n告警类型: %s\n状态: 已恢复正常\n\n%s\n",
		now.Format("2006-01-02 15:04:05 MST"), key, strings.TrimSpace(body))
	go func() {
		if err := n.sendFn(subject, fullBody); err != nil {
			n.log("WARN", fmt.Sprintf("恢复邮件发送失败 (%s): %v", key, err))
			return
		}
		n.log("SYS", fmt.Sprintf("已发送恢复邮件 (%s) -> %s", key, strings.Join(n.cfg.To, ",")))
	}()
}

// SendNow synchronously sends a one-off email (used by /api/alert/test).
func (n *Notifier) SendNow(title, body string) error {
	if !n.Enabled() {
		return fmt.Errorf("email alert not configured (set SMTP_HOST, SMTP_USER/SMTP_FROM, ALERT_EMAIL_TO)")
	}
	subject := fmt.Sprintf("%s %s", n.cfg.SubjectPrefix, title)
	return n.sendFn(subject, body)
}

func (n *Notifier) sendSMTP(subject, body string) error {
	addr := net.JoinHostPort(n.cfg.SMTPHost, strconv.Itoa(n.cfg.SMTPPort))
	tlsCfg := &tls.Config{ServerName: n.cfg.SMTPHost}
	dialer := &net.Dialer{Timeout: 15 * time.Second}

	var client *smtp.Client
	var err error
	if n.cfg.SMTPPort == 465 {
		conn, dialErr := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if dialErr != nil {
			return fmt.Errorf("smtp tls dial %s: %w", addr, dialErr)
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		client, err = smtp.NewClient(conn, n.cfg.SMTPHost)
		if err != nil {
			_ = conn.Close()
			return fmt.Errorf("smtp new client: %w", err)
		}
	} else {
		conn, dialErr := dialer.Dial("tcp", addr)
		if dialErr != nil {
			return fmt.Errorf("smtp dial %s: %w", addr, dialErr)
		}
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
		client, err = smtp.NewClient(conn, n.cfg.SMTPHost)
		if err != nil {
			_ = conn.Close()
			return fmt.Errorf("smtp new client: %w", err)
		}
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(tlsCfg); err != nil {
				_ = client.Close()
				return fmt.Errorf("smtp starttls: %w", err)
			}
		}
	}
	defer client.Close()

	if n.cfg.SMTPUser != "" && n.cfg.SMTPPass != "" {
		auth := smtp.PlainAuth("", n.cfg.SMTPUser, n.cfg.SMTPPass, n.cfg.SMTPHost)
		if err := client.Auth(auth); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := client.Mail(n.cfg.From); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}
	for _, rcpt := range n.cfg.To {
		if err := client.Rcpt(rcpt); err != nil {
			return fmt.Errorf("smtp rcpt %s: %w", rcpt, err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	encSubj := mime.QEncoding.Encode("utf-8", subject)
	msg := fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s",
		n.cfg.From,
		strings.Join(n.cfg.To, ", "),
		encSubj,
		time.Now().Format(time.RFC1123Z),
		strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"),
	)
	if _, err := w.Write([]byte(msg)); err != nil {
		_ = w.Close()
		return fmt.Errorf("smtp write: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp close data: %w", err)
	}
	return client.Quit()
}

// ParseRecipients splits a comma/semicolon-separated email list.
func ParseRecipients(raw string) []string {
	raw = strings.ReplaceAll(raw, ";", ",")
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
