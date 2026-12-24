package wecom

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Config struct {
	CorpID       string
	AgentID      int
	Secret       string
	Token        string
	AESKey       string
	DefaultUser  string
	InboxDir     string
	PublicMapURL string
	OnLog        func(level, msg string)
	OnMessage    func(userID, chatID, chatType, text string)
	GetStatus    func() (summary string, mapLink string, pngBytes []byte)
}

type Bridge struct {
	cfg   Config
	crypt *Crypt
	api   *APIClient

	mu          sync.Mutex
	lastUser    string
	lastMsgTime time.Time
}

func NewBridge(cfg Config) (*Bridge, error) {
	if cfg.CorpID == "" || cfg.Secret == "" || cfg.AgentID == 0 {
		return nil, nil // Disabled cleanly when env vars are empty
	}
	var crypt *Crypt
	if cfg.Token != "" && cfg.AESKey != "" {
		c, err := NewCrypt(cfg.Token, cfg.AESKey, cfg.CorpID)
		if err != nil {
			return nil, err
		}
		crypt = c
	}
	return &Bridge{
		cfg:      cfg,
		crypt:    crypt,
		api:      NewAPIClient(cfg.CorpID, cfg.AgentID, cfg.Secret),
		lastUser: cfg.DefaultUser,
	}, nil
}

func (b *Bridge) Enabled() bool {
	return b != nil && b.api != nil
}

func (b *Bridge) log(level, msg string) {
	if b.cfg.OnLog != nil {
		b.cfg.OnLog(level, msg)
	}
}

// HandleCallback serves GET (URL verification) and POST (encrypted incoming text/image/file messages) for WeCom.
func (b *Bridge) HandleCallback(w http.ResponseWriter, r *http.Request) {
	if b == nil || b.crypt == nil {
		http.Error(w, "wecom callback not configured", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	sig := q.Get("msg_signature")
	ts := q.Get("timestamp")
	nonce := q.Get("nonce")

	if r.Method == http.MethodGet {
		echostr := q.Get("echostr")
		if !b.crypt.Verify(sig, ts, nonce, echostr) {
			http.Error(w, "invalid signature", http.StatusForbidden)
			return
		}
		plain, err := b.crypt.Decrypt(echostr)
		if err != nil {
			http.Error(w, "decrypt failed", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(plain)
		return
	}

	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	var env struct {
		Encrypt string `xml:"Encrypt"`
	}
	if err := xml.Unmarshal(rawBody, &env); err != nil || env.Encrypt == "" {
		http.Error(w, "bad xml", http.StatusBadRequest)
		return
	}
	if !b.crypt.Verify(sig, ts, nonce, env.Encrypt) {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	plain, err := b.crypt.Decrypt(env.Encrypt)
	if err != nil {
		http.Error(w, "decrypt failed", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("success"))

	go b.processDecryptedXML(plain)
}

func (b *Bridge) processDecryptedXML(plain []byte) {
	var msg struct {
		FromUserName string `xml:"FromUserName"`
		MsgType      string `xml:"MsgType"`
		Content      string `xml:"Content"`
		MediaId      string `xml:"MediaId"`
		PicUrl       string `xml:"PicUrl"`
		FileName     string `xml:"FileName"`
	}
	if err := xml.Unmarshal(plain, &msg); err != nil || msg.FromUserName == "" {
		return
	}

	b.mu.Lock()
	b.lastUser = msg.FromUserName
	b.lastMsgTime = time.Now()
	b.mu.Unlock()

	switch msg.MsgType {
	case "text":
		text := strings.TrimSpace(msg.Content)
		if text == "" {
			return
		}
		b.log("CHAT", fmt.Sprintf("[企微:%s] %s", msg.FromUserName, text))
		if b.cfg.OnMessage != nil {
			b.cfg.OnMessage(msg.FromUserName, msg.FromUserName, "single", text)
		}

	case "image", "file":
		savedPath := ""
		if msg.MediaId != "" && b.cfg.InboxDir != "" {
			if data, ctype, err := b.api.DownloadMedia(msg.MediaId); err == nil && len(data) > 0 {
				_ = os.MkdirAll(b.cfg.InboxDir, 0755)
				fname := msg.FileName
				if fname == "" {
					ext := ".bin"
					if msg.MsgType == "image" || strings.Contains(ctype, "png") {
						ext = ".png"
					} else if strings.Contains(ctype, "jpeg") || strings.Contains(ctype, "jpg") {
						ext = ".jpg"
					}
					fname = fmt.Sprintf("%s_%d%s", msg.MsgType, time.Now().Unix(), ext)
				}
				fname = filepath.Base(fname)
				savedPath = filepath.Join(b.cfg.InboxDir, fname)
				_ = os.WriteFile(savedPath, data, 0644)
			}
		}
		note := fmt.Sprintf("[企微发来%s: %s]", msg.MsgType, savedPath)
		b.log("CHAT", fmt.Sprintf("[企微:%s] %s", msg.FromUserName, note))
		if b.cfg.OnMessage != nil {
			b.cfg.OnMessage(msg.FromUserName, msg.FromUserName, "single", note)
		}
	}
}

// SendSnapshot sends current text status + clickable BlueMap 3D link + live minimap PNG to WeCom.
func (b *Bridge) SendSnapshot(toUser string) {
	if !b.Enabled() || b.cfg.GetStatus == nil {
		return
	}
	if toUser == "" {
		b.mu.Lock()
		toUser = b.lastUser
		b.mu.Unlock()
	}
	if toUser == "" {
		return
	}
	summary, mapLink, pngBytes := b.cfg.GetStatus()
	text := summary
	if mapLink != "" {
		text += "\n3D 实景视角: " + mapLink
	}
	if text != "" {
		if err := b.api.SendText(toUser, text); err != nil {
			b.log("WARN", "企微发送文字失败: "+err.Error())
		}
	}
	if len(pngBytes) > 0 {
		if err := b.api.SendImage(toUser, "moo_agent_map.png", pngBytes); err != nil {
			b.log("WARN", "企微发送地图快照失败: "+err.Error())
		}
	}
}

// ForwardAgentReply mirrors Moo_Agent's reply back to WeCom if the user recently messaged from WeCom (within 10m).
func (b *Bridge) ForwardAgentReply(reply string) {
	if !b.Enabled() || strings.TrimSpace(reply) == "" {
		return
	}
	b.mu.Lock()
	toUser := b.lastUser
	recent := time.Since(b.lastMsgTime) <= 10*time.Minute
	b.mu.Unlock()
	if !recent || toUser == "" {
		return
	}
	go func() {
		if err := b.api.SendText(toUser, reply); err != nil {
			b.log("WARN", "企微回发消息失败: "+err.Error())
		}
	}()
}

// SendText implements tools.IMBackend.
func (b *Bridge) SendText(chatID, content string) error {
	if !b.Enabled() {
		return fmt.Errorf("wecom not enabled")
	}
	return b.api.SendText(chatID, content)
}

// SendImage implements tools.IMBackend.
func (b *Bridge) SendImage(chatID, filename string, pngBytes []byte) error {
	if !b.Enabled() {
		return fmt.Errorf("wecom not enabled")
	}
	return b.api.SendImage(chatID, filename, pngBytes)
}

// SendFile sends an arbitrary file (e.g. logs, world report) to the user on WeCom.
func (b *Bridge) SendFile(toUser, filename string, data []byte) error {
	if !b.Enabled() {
		return fmt.Errorf("wecom not enabled")
	}
	if toUser == "" {
		b.mu.Lock()
		toUser = b.lastUser
		b.mu.Unlock()
	}
	return b.api.SendFile(toUser, filename, data)
}
