package wecom

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const defaultWSURL = "wss://openws.work.weixin.qq.com"

type WSBotConfig struct {
	BotID        string
	Secret       string
	InboxDir     string
	PublicMapURL string
	OnLog        func(level, msg string)
	OnMessage    func(sender, text string)
	GetStatus    func() (summary string, mapLink string, pngBytes []byte)
}

type wsFrame struct {
	Cmd     string            `json:"cmd,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
	ErrCode int               `json:"errcode,omitempty"`
	ErrMsg  string            `json:"errmsg,omitempty"`
}

type WSBot struct {
	cfg WSBotConfig

	reqSeq atomic.Uint64

	connMu   sync.Mutex
	conn     *websocket.Conn
	writeMu  sync.Mutex
	authed   bool

	pendMu  sync.Mutex
	pending map[string]chan wsFrame

	chatMu      sync.Mutex
	lastChatID  string
	lastMsgTime time.Time
}

func NewWSBot(cfg WSBotConfig) *WSBot {
	if cfg.BotID == "" || cfg.Secret == "" {
		return nil
	}
	return &WSBot{
		cfg:     cfg,
		pending: make(map[string]chan wsFrame),
	}
}

func (b *WSBot) log(level, msg string) {
	if b.cfg.OnLog != nil {
		b.cfg.OnLog(level, msg)
	}
}

func (b *WSBot) nextReqID(prefix string) string {
	return fmt.Sprintf("%s_%d_%d", prefix, time.Now().UnixMilli(), b.reqSeq.Add(1))
}

// Run maintains a persistent WebSocket connection to wss://openws.work.weixin.qq.com with auto-reconnect.
func (b *WSBot) Run(ctx context.Context) {
	if b == nil {
		return
	}
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := b.connectOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		b.log("WARN", fmt.Sprintf("企微长连接断开 (%v)，%v 后重连...", err, backoff))
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (b *WSBot) connectOnce(ctx context.Context) error {
	dialer := websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	conn, _, err := dialer.DialContext(ctx, defaultWSURL, nil)
	if err != nil {
		return err
	}

	b.connMu.Lock()
	b.conn = conn
	b.authed = false
	b.connMu.Unlock()

	defer func() {
		b.connMu.Lock()
		b.authed = false
		if b.conn == conn {
			b.conn = nil
		}
		b.connMu.Unlock()
		_ = conn.Close()
		b.failAllPending()
	}()

	// Start read loop in goroutine so subscribe can await its ack
	readErrCh := make(chan error, 1)
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				readErrCh <- err
				return
			}
			var f wsFrame
			if json.Unmarshal(raw, &f) != nil {
				continue
			}
			b.dispatchFrame(f)
		}
	}()

	// Step 1: Subscribe / authenticate
	ack, err := b.sendRequest(ctx, "aibot_subscribe", map[string]any{
		"bot_id": b.cfg.BotID,
		"secret": b.cfg.Secret,
	})
	if err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}
	if ack.ErrCode != 0 {
		return fmt.Errorf("subscribe errcode=%d errmsg=%s", ack.ErrCode, ack.ErrMsg)
	}
	b.connMu.Lock()
	b.authed = true
	b.connMu.Unlock()
	b.log("SYS", "企业微信智能机器人长连接已认证上线!")

	// Step 2: Heartbeat loop (every 25s)
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-readErrCh:
			return err
		case <-ticker.C:
			pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, perr := b.sendRequest(pingCtx, "ping", nil)
			cancel()
			if perr != nil {
				return fmt.Errorf("heartbeat failed: %w", perr)
			}
		}
	}
}

func (b *WSBot) failAllPending() {
	b.pendMu.Lock()
	for id, ch := range b.pending {
		close(ch)
		delete(b.pending, id)
	}
	b.pendMu.Unlock()
}

func (b *WSBot) sendRequest(ctx context.Context, cmd string, body any) (wsFrame, error) {
	b.connMu.Lock()
	conn := b.conn
	b.connMu.Unlock()
	if conn == nil {
		return wsFrame{}, fmt.Errorf("wecom ws not connected")
	}

	reqID := b.nextReqID(cmd)
	ch := make(chan wsFrame, 1)
	b.pendMu.Lock()
	b.pending[reqID] = ch
	b.pendMu.Unlock()
	defer func() {
		b.pendMu.Lock()
		delete(b.pending, reqID)
		b.pendMu.Unlock()
	}()

	payload := map[string]any{
		"cmd":     cmd,
		"headers": map[string]string{"req_id": reqID},
	}
	if body != nil {
		payload["body"] = body
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return wsFrame{}, err
	}

	b.writeMu.Lock()
	err = conn.WriteMessage(websocket.TextMessage, raw)
	b.writeMu.Unlock()
	if err != nil {
		return wsFrame{}, err
	}

	timeout := time.NewTimer(12 * time.Second)
	defer timeout.Stop()
	select {
	case <-ctx.Done():
		return wsFrame{}, ctx.Err()
	case <-timeout.C:
		return wsFrame{}, fmt.Errorf("%s ack timeout", cmd)
	case f, ok := <-ch:
		if !ok {
			return wsFrame{}, fmt.Errorf("connection closed")
		}
		return f, nil
	}
}

func (b *WSBot) dispatchFrame(f wsFrame) {
	if f.Cmd == "aibot_msg_callback" {
		go b.handleMsgCallback(f)
		return
	}
	if f.Cmd == "aibot_event_callback" {
		return
	}
	reqID := f.Headers["req_id"]
	if reqID == "" {
		return
	}
	b.pendMu.Lock()
	ch, ok := b.pending[reqID]
	b.pendMu.Unlock()
	if ok {
		select {
		case ch <- f:
		default:
		}
	}
}

func (b *WSBot) handleMsgCallback(f wsFrame) {
	var body struct {
		MsgID    string `json:"msgid"`
		ChatID   string `json:"chatid"`
		ChatType string `json:"chattype"`
		From     struct {
			UserID string `json:"userid"`
		} `json:"from"`
		MsgType string `json:"msgtype"`
		Text    *struct {
			Content string `json:"content"`
		} `json:"text"`
		Image *struct {
			URL    string `json:"url"`
			AESKey string `json:"aeskey"`
		} `json:"image"`
		File *struct {
			URL      string `json:"url"`
			AESKey   string `json:"aeskey"`
			FileName string `json:"filename"`
		} `json:"file"`
		Mixed *struct {
			MsgItem []struct {
				MsgType string `json:"msgtype"`
				Text    *struct {
					Content string `json:"content"`
				} `json:"text"`
				Image *struct {
					URL    string `json:"url"`
					AESKey string `json:"aeskey"`
				} `json:"image"`
			} `json:"msg_item"`
		} `json:"mixed"`
	}
	if err := json.Unmarshal(f.Body, &body); err != nil {
		return
	}

	sender := body.From.UserID
	if sender == "" {
		sender = "wecom_user"
	}
	chatID := body.ChatID
	if chatID == "" || body.ChatType == "single" {
		chatID = sender
	}

	b.chatMu.Lock()
	b.lastChatID = chatID
	b.lastMsgTime = time.Now()
	b.chatMu.Unlock()

	var textParts []string
	if body.Text != nil && body.Text.Content != "" {
		textParts = append(textParts, strings.TrimSpace(body.Text.Content))
	}
	if body.Image != nil && body.Image.URL != "" {
		if saved := b.downloadAndSave(body.Image.URL, body.Image.AESKey, fmt.Sprintf("img_%d.png", time.Now().Unix())); saved != "" {
			textParts = append(textParts, "[企微发来图片: "+saved+"]")
		}
	}
	if body.File != nil && body.File.URL != "" {
		fname := body.File.FileName
		if fname == "" {
			fname = fmt.Sprintf("file_%d.bin", time.Now().Unix())
		}
		if saved := b.downloadAndSave(body.File.URL, body.File.AESKey, fname); saved != "" {
			textParts = append(textParts, "[企微发来文件: "+saved+"]")
		}
	}
	if body.Mixed != nil {
		for idx, it := range body.Mixed.MsgItem {
			if it.Text != nil && strings.TrimSpace(it.Text.Content) != "" {
				textParts = append(textParts, strings.TrimSpace(it.Text.Content))
			}
			if it.Image != nil && it.Image.URL != "" {
				if saved := b.downloadAndSave(it.Image.URL, it.Image.AESKey, fmt.Sprintf("img_%d_%d.png", time.Now().Unix(), idx)); saved != "" {
					textParts = append(textParts, "[企微发来图片: "+saved+"]")
				}
			}
		}
	}

	content := strings.TrimSpace(strings.Join(textParts, " "))
	if content == "" {
		return
	}
	// Strip leading @Bot mention in group chats
	if strings.HasPrefix(content, "@") {
		if sp := strings.IndexAny(content, " \u00a0"); sp > 0 {
			content = strings.TrimSpace(content[sp+1:])
		}
	}

	b.log("CHAT", fmt.Sprintf("[企微:%s] %s", sender, content))

	low := strings.ToLower(content)
	if low == "/status" || low == "/map" || strings.Contains(content, "截个图") || strings.Contains(content, "截图") ||
		strings.Contains(content, "发张图") || strings.Contains(content, "看看你在哪") || strings.Contains(content, "发个图") {
		b.SendSnapshot(chatID)
		if low == "/status" || low == "/map" {
			return
		}
	}

	if b.cfg.OnMessage != nil {
		b.cfg.OnMessage(sender, content)
	}
}

func (b *WSBot) downloadAndSave(rawURL, aesKeyB64, filename string) string {
	if b.cfg.InboxDir == "" || rawURL == "" {
		return ""
	}
	cli := &http.Client{Timeout: 20 * time.Second}
	resp, err := cli.Get(rawURL)
	if err != nil {
		b.log("WARN", "企微下载媒体失败: "+err.Error())
		return ""
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 25<<20))
	if err != nil || len(data) == 0 {
		return ""
	}
	if aesKeyB64 != "" {
		if dec, derr := decryptMediaAES(data, aesKeyB64); derr == nil && len(dec) > 0 {
			data = dec
		}
	}
	_ = os.MkdirAll(b.cfg.InboxDir, 0755)
	dst := filepath.Join(b.cfg.InboxDir, filepath.Base(filename))
	if err := os.WriteFile(dst, data, 0644); err != nil {
		return ""
	}
	return dst
}

func decryptMediaAES(ciphertext []byte, aesKeyB64 string) ([]byte, error) {
	padKey := aesKeyB64
	if m := len(padKey) % 4; m != 0 {
		padKey += strings.Repeat("=", 4-m)
	}
	key, err := base64.StdEncoding.DecodeString(padKey)
	if err != nil || len(key) < 16 {
		return nil, fmt.Errorf("invalid aeskey")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < aes.BlockSize || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("invalid ciphertext len")
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, key[:16]).CryptBlocks(plain, ciphertext)
	pad := int(plain[len(plain)-1])
	if pad >= 1 && pad <= 32 && pad <= len(plain) {
		plain = plain[:len(plain)-pad]
	}
	return plain, nil
}

// UploadMedia uploads image/file bytes via the 3-step WeCom WS chunked upload protocol.
func (b *WSBot) UploadMedia(ctx context.Context, mediaType, filename string, data []byte) (string, error) {
	const chunkSize = 512 * 1024
	totalChunks := (len(data) + chunkSize - 1) / chunkSize
	if totalChunks == 0 {
		totalChunks = 1
	}
	sum := md5.Sum(data)
	md5Hex := hex.EncodeToString(sum[:])

	initAck, err := b.sendRequest(ctx, "aibot_upload_media_init", map[string]any{
		"type":         mediaType,
		"filename":     filename,
		"total_size":   len(data),
		"total_chunks": totalChunks,
		"md5":          md5Hex,
	})
	if err != nil {
		return "", err
	}
	if initAck.ErrCode != 0 {
		return "", fmt.Errorf("upload_init err %d: %s", initAck.ErrCode, initAck.ErrMsg)
	}
	var initBody struct {
		UploadID string `json:"upload_id"`
	}
	_ = json.Unmarshal(initAck.Body, &initBody)
	if initBody.UploadID == "" {
		return "", fmt.Errorf("upload_init returned empty upload_id")
	}

	for i := 0; i < totalChunks; i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunkAck, err := b.sendRequest(ctx, "aibot_upload_media_chunk", map[string]any{
			"upload_id":   initBody.UploadID,
			"chunk_index": i,
			"base64_data": base64.StdEncoding.EncodeToString(data[start:end]),
		})
		if err != nil {
			return "", err
		}
		if chunkAck.ErrCode != 0 {
			return "", fmt.Errorf("upload_chunk %d err %d: %s", i, chunkAck.ErrCode, chunkAck.ErrMsg)
		}
	}

	finAck, err := b.sendRequest(ctx, "aibot_upload_media_finish", map[string]any{
		"upload_id": initBody.UploadID,
	})
	if err != nil {
		return "", err
	}
	if finAck.ErrCode != 0 {
		return "", fmt.Errorf("upload_finish err %d: %s", finAck.ErrCode, finAck.ErrMsg)
	}
	var finBody struct {
		MediaID string `json:"media_id"`
	}
	_ = json.Unmarshal(finAck.Body, &finBody)
	if finBody.MediaID == "" {
		return "", fmt.Errorf("upload_finish returned empty media_id")
	}
	return finBody.MediaID, nil
}

func (b *WSBot) SendMarkdown(chatID, content string) error {
	if b == nil || chatID == "" || content == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	ack, err := b.sendRequest(ctx, "aibot_send_msg", map[string]any{
		"chatid":   chatID,
		"msgtype":  "markdown",
		"markdown": map[string]string{"content": content},
	})
	if err != nil {
		return err
	}
	if ack.ErrCode != 0 {
		return fmt.Errorf("aibot_send_msg err %d: %s", ack.ErrCode, ack.ErrMsg)
	}
	return nil
}

func (b *WSBot) SendImage(chatID, filename string, pngBytes []byte) error {
	if b == nil || chatID == "" || len(pngBytes) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	mediaID, err := b.UploadMedia(ctx, "image", filename, pngBytes)
	if err != nil {
		return err
	}
	ack, err := b.sendRequest(ctx, "aibot_send_msg", map[string]any{
		"chatid":  chatID,
		"msgtype": "image",
		"image":   map[string]string{"media_id": mediaID},
	})
	if err != nil {
		return err
	}
	if ack.ErrCode != 0 {
		return fmt.Errorf("aibot_send_msg(image) err %d: %s", ack.ErrCode, ack.ErrMsg)
	}
	return nil
}

func (b *WSBot) SendFile(chatID, filename string, data []byte) error {
	if b == nil || chatID == "" || len(data) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	mediaID, err := b.UploadMedia(ctx, "file", filename, data)
	if err != nil {
		return err
	}
	ack, err := b.sendRequest(ctx, "aibot_send_msg", map[string]any{
		"chatid":  chatID,
		"msgtype": "file",
		"file":    map[string]string{"media_id": mediaID},
	})
	if err != nil {
		return err
	}
	if ack.ErrCode != 0 {
		return fmt.Errorf("aibot_send_msg(file) err %d: %s", ack.ErrCode, ack.ErrMsg)
	}
	return nil
}

// SendSnapshot sends live status markdown + clickable BlueMap 3D link + live PNG minimap.
func (b *WSBot) SendSnapshot(chatID string) {
	if b == nil || b.cfg.GetStatus == nil {
		return
	}
	if chatID == "" {
		b.chatMu.Lock()
		chatID = b.lastChatID
		b.chatMu.Unlock()
	}
	if chatID == "" {
		return
	}
	summary, mapLink, pngBytes := b.cfg.GetStatus()
	md := summary
	if mapLink != "" {
		md += fmt.Sprintf("\n\n[点击查看 3D 实时实景地图](%s)", mapLink)
	}
	if err := b.SendMarkdown(chatID, md); err != nil {
		b.log("WARN", "企微发送状态失败: "+err.Error())
	}
	if len(pngBytes) > 0 {
		if err := b.SendImage(chatID, "moo_agent_map.png", pngBytes); err != nil {
			b.log("WARN", "企微发送小地图失败: "+err.Error())
		}
	}
}

// ForwardAgentReply mirrors Moo_Agent's chat replies back to the active WeCom conversation.
func (b *WSBot) ForwardAgentReply(reply string) {
	if b == nil || strings.TrimSpace(reply) == "" {
		return
	}
	b.chatMu.Lock()
	chatID := b.lastChatID
	recent := time.Since(b.lastMsgTime) <= 15*time.Minute
	b.chatMu.Unlock()
	if !recent || chatID == "" {
		return
	}
	go func() {
		if err := b.SendMarkdown(chatID, reply); err != nil {
			b.log("WARN", "企微回发消息失败: "+err.Error())
		}
	}()
}
