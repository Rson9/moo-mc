package discord

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bwmarrin/discordgo"
)

type Config struct {
	Token            string
	AllowedChannelID string // Optional: if set, non-@ messages are only handled in this channel (DMs & @mentions always work)
	InboxDir         string
	OnLog            func(level, msg string)
	OnMessage        func(userID, chatID, chatType, displayName, text string)
}

type Bot struct {
	cfg Config

	mu      sync.RWMutex
	session *discordgo.Session
	botID   string
}

func New(cfg Config) *Bot {
	if strings.TrimSpace(cfg.Token) == "" {
		return nil
	}
	return &Bot{cfg: cfg}
}

func (b *Bot) log(level, msg string) {
	if b.cfg.OnLog != nil {
		b.cfg.OnLog(level, msg)
	}
}

// Run opens a persistent Discord Gateway WebSocket session with auto-reconnect until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) {
	if b == nil {
		return
	}
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := b.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		b.log("WARN", fmt.Sprintf("Discord 网关断开 (%v)，%v 后重连...", err, backoff))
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

func (b *Bot) runOnce(ctx context.Context) error {
	dg, err := discordgo.New("Bot " + strings.TrimSpace(b.cfg.Token))
	if err != nil {
		return err
	}
	dg.Identify.Intents = discordgo.IntentsGuildMessages | discordgo.IntentsDirectMessages | discordgo.IntentMessageContent

	dg.AddHandler(func(s *discordgo.Session, r *discordgo.Ready) {
		b.mu.Lock()
		if r.User != nil {
			b.botID = r.User.ID
		}
		b.mu.Unlock()
		_ = s.UpdateGameStatus(0, "Minecraft · 生存世界")
		tag := "Discord Bot"
		if r.User != nil {
			tag = r.User.Username
			if r.User.Discriminator != "" && r.User.Discriminator != "0" {
				tag += "#" + r.User.Discriminator
			}
		}
		b.log("SYS", fmt.Sprintf("Discord 机器人已上线: %s", tag))
	})

	dg.AddHandler(func(s *discordgo.Session, m *discordgo.MessageCreate) {
		b.handleMessage(s, m)
	})

	if err := dg.Open(); err != nil {
		return err
	}
	b.mu.Lock()
	b.session = dg
	if dg.State != nil && dg.State.User != nil {
		b.botID = dg.State.User.ID
	}
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		if b.session == dg {
			b.session = nil
		}
		b.mu.Unlock()
		_ = dg.Close()
	}()

	<-ctx.Done()
	return ctx.Err()
}

func (b *Bot) handleMessage(s *discordgo.Session, m *discordgo.MessageCreate) {
	if m == nil || m.Author == nil || m.Author.Bot {
		return
	}
	b.mu.RLock()
	botID := b.botID
	b.mu.RUnlock()
	if botID == "" && s.State != nil && s.State.User != nil {
		botID = s.State.User.ID
	}
	if m.Author.ID == botID {
		return
	}

	isDM := m.GuildID == ""
	mentioned := false
	for _, u := range m.Mentions {
		if u.ID == botID {
			mentioned = true
			break
		}
	}

	// If AllowedChannelID is explicitly configured, ignore non-@ messages in other guild channels.
	if !isDM && b.cfg.AllowedChannelID != "" && m.ChannelID != b.cfg.AllowedChannelID && !mentioned {
		return
	}

	content := strings.TrimSpace(m.Content)
	if botID != "" {
		content = strings.ReplaceAll(content, "<@"+botID+">", "")
		content = strings.ReplaceAll(content, "<@!"+botID+">", "")
		content = strings.TrimSpace(content)
	}

	var parts []string
	if content != "" {
		parts = append(parts, content)
	}
	for idx, att := range m.Attachments {
		if att.URL == "" {
			continue
		}
		fname := att.Filename
		if fname == "" {
			fname = fmt.Sprintf("discord_%d_%d.bin", time.Now().Unix(), idx)
		}
		if saved := b.downloadAttachment(att.URL, fname); saved != "" {
			parts = append(parts, "[Discord发来附件: "+saved+"]")
		}
	}

	fullText := strings.TrimSpace(strings.Join(parts, " "))
	if fullText == "" {
		return
	}

	displayName := strings.TrimSpace(m.Author.GlobalName)
	if displayName == "" {
		displayName = strings.TrimSpace(m.Author.Username)
	}
	chatType := "group"
	if isDM {
		chatType = "single"
	}

	if b.cfg.OnMessage != nil {
		b.cfg.OnMessage(m.Author.ID, m.ChannelID, chatType, displayName, fullText)
	}
}

func (b *Bot) downloadAttachment(rawURL, filename string) string {
	if b.cfg.InboxDir == "" || rawURL == "" {
		return ""
	}
	cli := &http.Client{Timeout: 20 * time.Second}
	resp, err := cli.Get(rawURL)
	if err != nil {
		b.log("WARN", "Discord 下载附件失败: "+err.Error())
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b.log("WARN", fmt.Sprintf("Discord 下载附件失败: HTTP %d", resp.StatusCode))
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 25<<20))
	if err != nil || len(data) == 0 {
		return ""
	}
	_ = os.MkdirAll(b.cfg.InboxDir, 0755)
	dst := filepath.Join(b.cfg.InboxDir, filepath.Base(filename))
	if err := os.WriteFile(dst, data, 0644); err != nil {
		return ""
	}
	return dst
}

// SendText implements tools.IMBackend, splitting messages safely under Discord's 2000-rune limit.
func (b *Bot) SendText(chatID, content string) error {
	if b == nil || chatID == "" || strings.TrimSpace(content) == "" {
		return nil
	}
	b.mu.RLock()
	s := b.session
	b.mu.RUnlock()
	if s == nil {
		return fmt.Errorf("discord session not connected")
	}

	runes := []rune(content)
	const maxChunk = 1900
	for len(runes) > 0 {
		n := len(runes)
		if n > maxChunk {
			n = maxChunk
		}
		if _, err := s.ChannelMessageSend(chatID, string(runes[:n])); err != nil {
			return err
		}
		runes = runes[n:]
	}
	return nil
}

// SendImage implements tools.IMBackend by attaching a PNG directly to the Discord channel/DM.
func (b *Bot) SendImage(chatID, filename string, pngBytes []byte) error {
	if b == nil || chatID == "" || len(pngBytes) == 0 {
		return nil
	}
	b.mu.RLock()
	s := b.session
	b.mu.RUnlock()
	if s == nil {
		return fmt.Errorf("discord session not connected")
	}
	if filename == "" {
		filename = "moo_agent_map.png"
	}
	_, err := s.ChannelMessageSendComplex(chatID, &discordgo.MessageSend{
		Files: []*discordgo.File{
			{
				Name:        filename,
				ContentType: "image/png",
				Reader:      bytes.NewReader(pngBytes),
			},
		},
	})
	return err
}
