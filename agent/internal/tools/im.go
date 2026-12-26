package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/maprender"
)

// IMBackend abstracts an out-of-world IM transport (e.g. WeCom Bot).
type IMBackend interface {
	SendText(chatID, content string) error
	SendImage(chatID, filename string, pngBytes []byte) error
}

// Contact maps an external IM user/chat to an in-world player or human name.
type Contact struct {
	UserID      string `json:"user_id"`
	ChatID      string `json:"chat_id"`
	ChatType    string `json:"chat_type,omitempty"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Note        string `json:"note,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

type contactStoreFile struct {
	LastChatID string    `json:"last_chat_id,omitempty"`
	LastUserID string    `json:"last_user_id,omitempty"`
	Contacts   []Contact `json:"contacts"`
}

// ContactStore persists IM contact bindings atomically to disk.
type ContactStore struct {
	mu         sync.RWMutex
	filePath   string
	lastChatID string
	lastUserID string
	contacts   []Contact
}

func NewContactStore(filePath string) *ContactStore {
	if filePath == "" {
		filePath = "/tmp/moo-agent-contacts.json"
	}
	cs := &ContactStore{filePath: filePath}
	if raw, err := os.ReadFile(filePath); err == nil {
		var data contactStoreFile
		if json.Unmarshal(raw, &data) == nil {
			cs.lastChatID = data.LastChatID
			cs.lastUserID = data.LastUserID
			cs.contacts = data.Contacts
		}
	}
	return cs
}

func (cs *ContactStore) persistLocked() {
	data := contactStoreFile{
		LastChatID: cs.lastChatID,
		LastUserID: cs.lastUserID,
		Contacts:   cs.contacts,
	}
	if raw, err := json.MarshalIndent(data, "", "  "); err == nil {
		_ = os.MkdirAll(filepath.Dir(cs.filePath), 0755)
		tmp := cs.filePath + ".tmp"
		if os.WriteFile(tmp, raw, 0644) == nil {
			_ = os.Rename(tmp, cs.filePath)
		}
	}
}

// RecordInbound tracks the latest inbound IM sender, displayName, and chat_id.
func (cs *ContactStore) RecordInbound(userID, chatID, chatType, displayName string) {
	if cs == nil || (userID == "" && chatID == "") {
		return
	}
	if chatID == "" {
		chatID = userID
	}
	displayName = strings.TrimSpace(displayName)
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.lastChatID = chatID
	if userID != "" {
		cs.lastUserID = userID
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i := range cs.contacts {
		if userID != "" && cs.contacts[i].UserID == userID {
			if chatID != "" {
				cs.contacts[i].ChatID = chatID
			}
			if chatType != "" {
				cs.contacts[i].ChatType = chatType
			}
			if displayName != "" {
				cs.contacts[i].DisplayName = displayName
			}
			cs.contacts[i].UpdatedAt = now
			cs.persistLocked()
			return
		}
	}
	cs.contacts = append(cs.contacts, Contact{
		UserID:      userID,
		ChatID:      chatID,
		ChatType:    chatType,
		DisplayName: displayName,
		UpdatedAt:   now,
	})
	cs.persistLocked()
}

// ResolveName returns the bound display/MC name for userID, or "" if unbound.
func (cs *ContactStore) ResolveName(userID string) string {
	if cs == nil || userID == "" {
		return ""
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	for _, c := range cs.contacts {
		if c.UserID == userID && c.Name != "" {
			return c.Name
		}
	}
	return ""
}

// ResolveTarget turns a contact name, user_id, chat_id, or "" (latest chat) into a target chat_id.
func (cs *ContactStore) ResolveTarget(to string) (chatID string, label string) {
	if cs == nil {
		return strings.TrimSpace(to), strings.TrimSpace(to)
	}
	to = strings.TrimSpace(to)
	cs.mu.RLock()
	defer cs.mu.RUnlock()

	if to == "" {
		if cs.lastChatID != "" {
			for _, c := range cs.contacts {
				if c.ChatID == cs.lastChatID || (c.UserID != "" && c.UserID == cs.lastUserID) {
					if c.Name != "" {
						return cs.lastChatID, c.Name
					}
				}
			}
			return cs.lastChatID, cs.lastChatID
		}
		if len(cs.contacts) > 0 {
			c := cs.contacts[0]
			lbl := c.Name
			if lbl == "" {
				lbl = c.ChatID
			}
			return c.ChatID, lbl
		}
		return "", ""
	}

	low := strings.ToLower(to)
	for _, c := range cs.contacts {
		if (c.Name != "" && strings.ToLower(c.Name) == low) ||
			(c.DisplayName != "" && strings.ToLower(c.DisplayName) == low) ||
			c.UserID == to || c.ChatID == to {
			cid := c.ChatID
			if cid == "" {
				cid = c.UserID
			}
			lbl := c.Name
			if lbl == "" {
				lbl = c.DisplayName
			}
			if lbl == "" {
				lbl = cid
			}
			return cid, lbl
		}
	}
	// If `to` looks like a human nickname (not a numeric Discord snowflake ID), avoid sending
	// an invalid channel_id to Discord: fall back to the latest active channel when available.
	isNumericID := len(to) >= 15
	for _, r := range to {
		if r < '0' || r > '9' {
			isNumericID = false
			break
		}
	}
	if !isNumericID && cs.lastChatID != "" {
		return cs.lastChatID, to
	}
	return to, to
}

// Bind associates an IM user_id with a human/Minecraft player name.
func (cs *ContactStore) Bind(userID, name, note string) map[string]any {
	if cs == nil {
		return map[string]any{"ok": false, "reason": "store_unavailable"}
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return map[string]any{"ok": false, "reason": "missing_name", "hint": "请提供要绑定的玩家名或称呼"}
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	userID = strings.TrimSpace(userID)
	if userID == "" {
		userID = cs.lastUserID
	}
	if userID == "" {
		return map[string]any{"ok": false, "reason": "missing_user_id", "hint": "请提供 user_id，或先收到对方一条 IM 消息"}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for i := range cs.contacts {
		if cs.contacts[i].UserID == userID {
			cs.contacts[i].Name = name
			if note != "" {
				cs.contacts[i].Note = note
			}
			if cs.lastChatID != "" && userID == cs.lastUserID {
				cs.contacts[i].ChatID = cs.lastChatID
			}
			cs.contacts[i].UpdatedAt = now
			cs.persistLocked()
			return map[string]any{"ok": true, "contact": cs.contacts[i]}
		}
	}
	chatID := userID
	chatType := "single"
	if cs.lastChatID != "" && userID == cs.lastUserID {
		chatID = cs.lastChatID
		if chatID != userID {
			chatType = "group"
		}
	}
	entry := Contact{
		UserID:    userID,
		ChatID:    chatID,
		ChatType:  chatType,
		Name:      name,
		Note:      note,
		UpdatedAt: now,
	}
	cs.contacts = append(cs.contacts, entry)
	cs.persistLocked()
	return map[string]any{"ok": true, "contact": entry}
}

func (cs *ContactStore) List() []Contact {
	if cs == nil {
		return nil
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]Contact, len(cs.contacts))
	copy(out, cs.contacts)
	return out
}

func (cs *ContactStore) LastChatID() string {
	if cs == nil {
		return ""
	}
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return cs.lastChatID
}

// IM executes out-of-world IM operations (send / contacts / bind).
func (tb *Toolbox) IM(args map[string]any) map[string]any {
	action := strings.ToLower(strArg(args, "action"))
	if action == "" {
		action = "send"
	}

	switch action {
	case "contacts":
		return map[string]any{
			"ok":           true,
			"last_chat_id": tb.Contacts.LastChatID(),
			"contacts":     tb.Contacts.List(),
		}

	case "bind":
		return tb.Contacts.Bind(strArg(args, "user_id"), strArg(args, "name"), strArg(args, "note"))

	case "send":
		if tb.IMBackend == nil {
			return map[string]any{"ok": false, "reason": "im_not_configured", "hint": "当前未配置 IM 通道"}
		}
		msg := strArg(args, "message")
		attachMap, _ := args["attach_map"].(bool)
		imgMode := strings.ToLower(strings.TrimSpace(strArg(args, "image_mode")))
		if imgMode != "" {
			attachMap = true
		}
		if msg == "" && !attachMap {
			return map[string]any{"ok": false, "reason": "empty", "hint": "请提供 message 或设置 image_mode (pov/third/aerial/map) / attach_map=true"}
		}
		chatID, label := tb.Contacts.ResolveTarget(strArg(args, "to"))
		if chatID == "" {
			return map[string]any{"ok": false, "reason": "no_recipient", "hint": "暂无可发送的 IM 会话，请先指定 to 或等对方联系你"}
		}
		out := map[string]any{"ok": true, "to": label, "chat_id": chatID}
		if msg != "" {
			if err := tb.IMBackend.SendText(chatID, msg); err != nil {
				return map[string]any{"ok": false, "reason": "send_failed", "error": err.Error()}
			}
			out["sent"] = truncateRunes(msg, 200)
		}
		if attachMap && tb.World != nil {
			var pngBytes []byte
			var err error
			var fname string
			switch imgMode {
			case "pov":
				fname = "moo_pov.png"
				pngBytes, err = maprender.RenderPOV(tb.World)
			case "third":
				fname = "moo_third.png"
				pngBytes, err = maprender.RenderThird(tb.World)
			case "map":
				fname = "moo_map.png"
				pngBytes, err = maprender.RenderMap(tb.World)
			default:
				imgMode = "aerial"
				fname = "moo_aerial.png"
				pngBytes, err = maprender.RenderAerial(tb.World)
			}
			if err != nil {
				out["map_sent"] = false
				out["map_error"] = err.Error()
			} else if err := tb.IMBackend.SendImage(chatID, fname, pngBytes); err != nil {
				out["map_sent"] = false
				out["map_error"] = err.Error()
			} else {
				out["map_sent"] = true
				out["image_mode"] = imgMode
			}
		}
		return out

	default:
		return map[string]any{"ok": false, "reason": fmt.Sprintf("unknown_action:%s", action)}
	}
}
