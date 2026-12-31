package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const (
	wsFrameWorldState byte = 0x01
	wsFrameLogDelta   byte = 0x02
	wsFrameMetaStatus byte = 0x03
)

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:    1024,
	WriteBufferSize:   16384,
	EnableCompression: true,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
}

type binWriter struct {
	b []byte
}

func newBinWriter(capHint int) *binWriter {
	return &binWriter{b: make([]byte, 0, capHint)}
}

func (w *binWriter) u8(v byte) { w.b = append(w.b, v) }
func (w *binWriter) u16(v uint16) {
	var tmp [2]byte
	binary.LittleEndian.PutUint16(tmp[:], v)
	w.b = append(w.b, tmp[:]...)
}
func (w *binWriter) i16(v int16) { w.u16(uint16(v)) }
func (w *binWriter) u32(v uint32) {
	var tmp [4]byte
	binary.LittleEndian.PutUint32(tmp[:], v)
	w.b = append(w.b, tmp[:]...)
}
func (w *binWriter) i32(v int32) { w.u32(uint32(v)) }
func (w *binWriter) u64(v uint64) {
	var tmp [8]byte
	binary.LittleEndian.PutUint64(tmp[:], v)
	w.b = append(w.b, tmp[:]...)
}
func (w *binWriter) i64(v int64)   { w.u64(uint64(v)) }
func (w *binWriter) f32(v float32) { w.u32(math.Float32bits(v)) }
func (w *binWriter) f64(v float64) { w.u64(math.Float64bits(v)) }
func (w *binWriter) str(s string) {
	if len(s) > 65535 {
		s = s[:65535]
	}
	w.u16(uint16(len(s)))
	w.b = append(w.b, s...)
}

func (w *binWriter) slot(s worldSlotDTO) {
	if s.Count <= 0 || s.Name == "" {
		w.u8(0)
		return
	}
	var fl byte = 1
	if s.Enchanted {
		fl |= 2
	}
	w.u8(fl)
	w.str(s.Name)
	c := s.Count
	if c > 255 {
		c = 255
	}
	w.u8(byte(c))
	dmg := s.Damage
	if dmg < 0 {
		dmg = 0
	} else if dmg > 65535 {
		dmg = 65535
	}
	maxD := s.MaxDmg
	if maxD < 0 {
		maxD = 0
	} else if maxD > 65535 {
		maxD = 65535
	}
	w.u16(uint16(dmg))
	w.u16(uint16(maxD))
}

// encodeWorldStateBin encodes worldStateDTO into compact MWST v1 binary frame (type 0x01).
func encodeWorldStateBin(dto *worldStateDTO) []byte {
	w := newBinWriter(1024)
	w.u8(wsFrameWorldState)

	var flags uint16
	if dto.Online {
		flags |= 1 << 0
	}
	if dto.InWater {
		flags |= 1 << 1
	}
	if dto.Sleeping {
		flags |= 1 << 2
	}
	if dto.Eating {
		flags |= 1 << 3
	}
	if dto.Dig != nil {
		flags |= 1 << 4
	}
	if dto.Inv != nil {
		flags |= 1 << 5
	}
	if dto.Chunks != nil {
		flags |= 1 << 6
	}
	if len(dto.Dirty) > 0 {
		flags |= 1 << 7
	}
	if len(dto.Chat) > 0 {
		flags |= 1 << 8
	}
	if len(dto.Sounds) > 0 {
		flags |= 1 << 9
	}
	if len(dto.Effects) > 0 {
		flags |= 1 << 10
	}
	if dto.Sneaking {
		flags |= 1 << 11
	}
	w.u16(flags)

	w.i64(dto.TS)
	w.i64(dto.DayTime)
	w.f64(dto.X)
	w.f64(dto.Y)
	w.f64(dto.Z)
	w.f32(dto.Yaw)
	w.f32(dto.Pitch)
	w.f32(dto.HP)
	w.f32(dto.Exp)
	w.f32(dto.Rain)
	w.f32(dto.Thunder)
	w.i32(dto.Food)
	w.i32(dto.ExpLvl)
	w.i32(dto.Air)
	w.u32(dto.SwingSeq)
	w.u8(byte(dto.HeldSlot))

	w.str(dto.Dim)
	w.str(dto.Action)
	w.str(dto.HeldItem)
	if dto.Sleeping {
		w.str(dto.SleepFacing)
	}

	if dto.Dig != nil {
		w.i32(int32(dto.Dig.X))
		w.i32(int32(dto.Dig.Y))
		w.i32(int32(dto.Dig.Z))
		w.f32(float32(dto.Dig.P))
	}

	if len(dto.Effects) > 0 {
		n := len(dto.Effects)
		if n > 255 {
			n = 255
		}
		w.u16(uint16(n))
		for i := 0; i < n; i++ {
			w.str(dto.Effects[i].Name)
			w.i32(dto.Effects[i].Lvl)
		}
	}

	if dto.Inv != nil {
		w.u16(uint16(dto.Inv.ArmorPoints))
		for i := 0; i < 9; i++ {
			w.slot(dto.Inv.Hotbar[i])
		}
		for i := 0; i < 27; i++ {
			w.slot(dto.Inv.Main[i])
		}
		for i := 0; i < 4; i++ {
			w.slot(dto.Inv.Armor[i])
		}
		w.slot(dto.Inv.Offhand)
	}

	nEnt := len(dto.Entities)
	if nEnt > 65535 {
		nEnt = 65535
	}
	w.u16(uint16(nEnt))
	for i := 0; i < nEnt; i++ {
		e := &dto.Entities[i]
		w.i32(e.ID)
		var ef byte
		if e.Sleeping {
			ef |= 1
		}
		w.u8(ef)
		w.str(e.Type)
		w.str(e.Name)
		w.f64(e.X)
		w.f64(e.Y)
		w.f64(e.Z)
		w.f32(e.Yaw)
		w.f32(e.Pitch)
		if e.Sleeping {
			w.str(e.SleepFacing)
		}
	}

	if len(dto.Chat) > 0 {
		n := len(dto.Chat)
		if n > 255 {
			n = 255
		}
		w.u16(uint16(n))
		for i := 0; i < n; i++ {
			c := &dto.Chat[i]
			w.u64(c.ID)
			w.i64(c.TS)
			var k byte
			switch c.Kind {
			case "self":
				k = 1
			case "sys":
				k = 2
			default:
				k = 0
			}
			w.u8(k)
			w.str(c.Sender)
			w.str(c.Text)
		}
	}

	if len(dto.Sounds) > 0 {
		n := len(dto.Sounds)
		if n > 255 {
			n = 255
		}
		w.u16(uint16(n))
		for i := 0; i < n; i++ {
			s := &dto.Sounds[i]
			w.str(s.Name)
			w.f32(float32(s.X))
			w.f32(float32(s.Y))
			w.f32(float32(s.Z))
			w.f32(s.Vol)
			w.f32(s.Pitch)
		}
	}

	if dto.Chunks != nil {
		w.u16(uint16(len(dto.Chunks)))
		for k, rev := range dto.Chunks {
			parts := strings.Split(k, ",")
			var cx, cz int
			if len(parts) == 2 {
				cx, _ = strconv.Atoi(parts[0])
				cz, _ = strconv.Atoi(parts[1])
			}
			w.i32(int32(cx))
			w.i32(int32(cz))
			w.u32(rev)
		}
	}

	if len(dto.Dirty) > 0 {
		n := len(dto.Dirty)
		if n > 65535 {
			n = 65535
		}
		w.u16(uint16(n))
		for i := 0; i < n; i++ {
			parts := strings.Split(dto.Dirty[i], ",")
			var cx, sy, cz int
			if len(parts) == 3 {
				cx, _ = strconv.Atoi(parts[0])
				sy, _ = strconv.Atoi(parts[1])
				cz, _ = strconv.Atoi(parts[2])
			}
			w.i32(int32(cx))
			w.i16(int16(sy))
			w.i32(int32(cz))
		}
	}

	return w.b
}

func logLevelEnum(lvl string) byte {
	switch strings.ToUpper(lvl) {
	case "ACT":
		return 1
	case "CHAT":
		return 2
	case "WARN", "ERR":
		return 3
	default:
		return 0 // SYS
	}
}

// encodeLogDeltaBin encodes sanitized public logs into binary frame (type 0x02).
// mode: 0=snapshot (initial batch), 1=append (incremental new lines only).
func encodeLogDeltaBin(mode byte, entries []LogEntry) []byte {
	w := newBinWriter(64 + len(entries)*48)
	w.u8(wsFrameLogDelta)
	w.u8(mode)
	n := len(entries)
	if n > 65535 {
		n = 65535
	}
	w.u16(uint16(n))
	for i := 0; i < n; i++ {
		tsMs := entries[i].TSMs
		if tsMs == 0 && entries[i].TS != "" {
			if t, err := time.Parse(time.RFC3339, entries[i].TS); err == nil {
				tsMs = t.UnixMilli()
			}
		}
		w.i64(tsMs)
		w.u8(logLevelEnum(entries[i].Level))
		w.str(entries[i].Msg)
	}
	return w.b
}

// encodeMetaStatusBin encodes topbar identity/TPS/strategy into binary frame (type 0x03).
func encodeMetaStatusBin(online bool, hasTPS bool, tps float32, username, action, stage, strategy string) []byte {
	w := newBinWriter(128)
	w.u8(wsFrameMetaStatus)
	var fl byte
	if online {
		fl |= 1
	}
	if hasTPS {
		fl |= 2
	}
	w.u8(fl)
	w.f32(tps)
	w.str(username)
	w.str(action)
	w.str(stage)
	w.str(strategy)
	return w.b
}

// handleWorldWS upgrades the connection to a unified binary WebSocket pushing:
//   - 0x01: 20Hz WorldState (pose, entities, inv, chunks, dirty, chat, sounds)
//   - 0x02: Incremental sanitized public logs (0 polling!)
//   - 0x03: Meta/topbar status (username, online, TPS, currentAction, strategy)
func (a *MooAgent) handleWorldWS(ctx context.Context, rw http.ResponseWriter, r *http.Request) {
	conn, err := wsUpgrader.Upgrade(rw, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	a.webViewers.Add(1)
	defer a.webViewers.Add(-1)

	// Drain client frames (ping/pong/close) in background so close notifications arrive promptly.
	closedCh := make(chan struct{})
	go func() {
		defer close(closedCh)
		conn.SetReadLimit(4096)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	var nextAllowedWorldEmit time.Time
	writeBin := func(payload []byte) bool {
		t0 := time.Now()
		_ = conn.SetWriteDeadline(t0.Add(8 * time.Second))
		err := conn.WriteMessage(websocket.BinaryMessage, payload)
		if dur := time.Since(t0); dur > 35*time.Millisecond {
			backoff := dur * 2
			if backoff > 250*time.Millisecond {
				backoff = 250 * time.Millisecond
			}
			nextAllowedWorldEmit = time.Now().Add(backoff)
		}
		return err == nil
	}

	var (
		lastWorldCore []byte
		lastMetaFrame []byte
		lastChunkHash uint64
		lastInvHash   uint64
		lastDirtySeq  uint64
		lastChatID    uint64
		lastSoundSeq  uint64
		lastLogSeq    uint64
		lastWorldEmit time.Time
	)

	emitMeta := func(force bool) bool {
		a.mu.RLock()
		online := a.online
		username := a.cfg.Username
		action := a.currentAction
		tpsPtr := a.telemetry.TPS
		a.mu.RUnlock()
		hasTPS := tpsPtr != nil
		var tpsVal float32
		if hasTPS {
			tpsVal = float32(*tpsPtr)
		}
		st := a.brain.GetStrategyPlan()
		frame := encodeMetaStatusBin(online, hasTPS, tpsVal, username, action, st.Stage, st.Strategy)
		if !force && bytes.Equal(frame, lastMetaFrame) {
			return true
		}
		lastMetaFrame = frame
		return writeBin(frame)
	}

	emitLogs := func(snapshot bool) bool {
		var entries []LogEntry
		var latest uint64
		if snapshot {
			entries, latest = a.publicLogsSnapshot(80)
			lastLogSeq = latest
			return writeBin(encodeLogDeltaBin(0, entries))
		}
		entries, latest = a.publicLogsSince(lastLogSeq)
		if len(entries) == 0 {
			return true
		}
		lastLogSeq = latest
		return writeBin(encodeLogDeltaBin(1, entries))
	}

	emitWorld := func(force bool) bool {
		if !force && !nextAllowedWorldEmit.IsZero() && time.Now().Before(nextAllowedWorldEmit) {
			return true
		}
		dto, chunkHash, invHash, latestSeq := a.buildWorldStateDTO(force, force, lastDirtySeq)
		chunksChanged := force || chunkHash != lastChunkHash
		invChanged := force || invHash != lastInvHash
		if (chunksChanged && dto.Chunks == nil) || (invChanged && dto.Inv == nil) {
			dto, chunkHash, invHash, latestSeq = a.buildWorldStateDTO(chunksChanged, invChanged, lastDirtySeq)
		}
		chats, latestChatID := a.gameChatsSince(lastChatID)
		if len(chats) > 0 {
			dto.Chat = chats
		}
		a.mu.RLock()
		wRef := a.world
		a.mu.RUnlock()
		latestSoundSeq := lastSoundSeq
		if wRef != nil {
			if force && lastSoundSeq == 0 {
				_, latestSoundSeq = wRef.SoundsSince(^uint64(0))
			} else {
				var evs []world.SoundEvent
				evs, latestSoundSeq = wRef.SoundsSince(lastSoundSeq)
				if len(evs) > 0 {
					dto.Sounds = make([]worldSoundDTO, 0, len(evs))
					for _, se := range evs {
						dto.Sounds = append(dto.Sounds, worldSoundDTO{
							Name:  se.Name,
							X:     math.Round(se.X*10) / 10,
							Y:     math.Round(se.Y*10) / 10,
							Z:     math.Round(se.Z*10) / 10,
							Vol:   float32(math.Round(float64(se.Vol)*100) / 100),
							Pitch: float32(math.Round(float64(se.Pitch)*100) / 100),
						})
					}
				}
			}
		}

		savedTS := dto.TS
		dto.TS = 0
		core := encodeWorldStateBin(&dto)
		if !force && !chunksChanged && !invChanged && len(dto.Dirty) == 0 && len(dto.Chat) == 0 && len(dto.Sounds) == 0 &&
			bytes.Equal(core, lastWorldCore) && time.Since(lastWorldEmit) < 250*time.Millisecond {
			return true
		}
		lastWorldCore = core
		lastChunkHash = chunkHash
		lastInvHash = invHash
		lastDirtySeq = latestSeq
		lastChatID = latestChatID
		lastSoundSeq = latestSoundSeq
		lastWorldEmit = time.Now()

		// Patch real TS directly into bytes [3..11] (skipping 1B type + 2B flags) without re-encoding!
		binary.LittleEndian.PutUint64(core[3:11], uint64(savedTS))
		return writeBin(core)
	}

	// Send initial meta, log snapshot, and world snapshot immediately upon connect.
	if !emitMeta(true) || !emitLogs(true) || !emitWorld(true) {
		return
	}

	worldTick := time.NewTicker(50 * time.Millisecond)
	metaTick := time.NewTicker(400 * time.Millisecond)
	pingTick := time.NewTicker(25 * time.Second)
	defer worldTick.Stop()
	defer metaTick.Stop()
	defer pingTick.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-closedCh:
			return
		case <-worldTick.C:
			if !emitWorld(false) {
				return
			}
		case <-metaTick.C:
			if !emitMeta(false) || !emitLogs(false) {
				return
			}
		case <-pingTick.C:
			_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
