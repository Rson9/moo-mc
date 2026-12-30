package agent

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

const chunkPayloadCacheCap = 320

var (
	zstdEncoderOnce sync.Once
	zstdEncoder     *zstd.Encoder

	chunkPayloadCacheMu sync.RWMutex
	chunkPayloadCache   = make(map[chunkCacheKey][]byte, chunkPayloadCacheCap)
	chunkCacheFIFO      = make([]chunkCacheKey, 0, chunkPayloadCacheCap)
	chunkCacheHead      int
)

func putChunkCacheFIFO(key chunkCacheKey, bin []byte) {
	chunkPayloadCacheMu.Lock()
	defer chunkPayloadCacheMu.Unlock()
	if _, exists := chunkPayloadCache[key]; exists {
		chunkPayloadCache[key] = bin
		return
	}
	if len(chunkCacheFIFO) < chunkPayloadCacheCap {
		chunkCacheFIFO = append(chunkCacheFIFO, key)
	} else {
		oldest := chunkCacheFIFO[chunkCacheHead]
		delete(chunkPayloadCache, oldest)
		chunkCacheFIFO[chunkCacheHead] = key
		chunkCacheHead = (chunkCacheHead + 1) % chunkPayloadCacheCap
	}
	chunkPayloadCache[key] = bin
}

type chunkCacheKey struct {
	dim string
	cx  int32
	cz  int32
	rev uint32
}

func getZstdEncoder() *zstd.Encoder {
	zstdEncoderOnce.Do(func() {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest))
		if err == nil {
			zstdEncoder = enc
		}
	})
	return zstdEncoder
}

const (
	worldStreamChunkRadius = 5  // 11x11 chunks (176x176 blocks) around Moo
	worldMaxChunksPerReq   = 25 // cap per HTTP request
)

type worldEntityDTO struct {
	ID          int32   `json:"id"`
	Type        string  `json:"t"`
	Name        string  `json:"name,omitempty"`
	X           float64 `json:"x"`
	Y           float64 `json:"y"`
	Z           float64 `json:"z"`
	Yaw         float32 `json:"yaw"`
	Pitch       float32 `json:"pitch,omitempty"`
	Sleeping    bool    `json:"sleeping,omitempty"`
	SleepFacing string  `json:"sleepFacing,omitempty"`
}

type worldDigDTO struct {
	X int     `json:"x"`
	Y int     `json:"y"`
	Z int     `json:"z"`
	P float64 `json:"p"` // 0.0 .. 1.0
}

type worldSlotDTO struct {
	Name      string `json:"n,omitempty"`
	Count     int32  `json:"c,omitempty"`
	Damage    int32  `json:"d,omitempty"`
	MaxDmg    int32  `json:"m,omitempty"`
	Enchanted bool   `json:"e,omitempty"`
}

type worldInvDTO struct {
	Hotbar      [9]worldSlotDTO  `json:"hotbar"`
	Main        [27]worldSlotDTO `json:"main"`
	Armor       [4]worldSlotDTO  `json:"armor"` // head, chest, legs, feet
	Offhand     worldSlotDTO     `json:"offhand"`
	ArmorPoints int              `json:"armorPts"`
}

type worldEffectDTO struct {
	Name string `json:"n"`
	Lvl  int32  `json:"l"`
}

type worldSoundDTO struct {
	Name  string  `json:"n"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Z     float64 `json:"z"`
	Vol   float32 `json:"v"`
	Pitch float32 `json:"p"`
}

type worldStateDTO struct {
	TS       int64             `json:"ts"`
	Online   bool              `json:"online"`
	Action   string            `json:"action,omitempty"`
	X        float64           `json:"x"`
	Y        float64           `json:"y"`
	Z        float64           `json:"z"`
	Yaw      float32           `json:"yaw"`
	Pitch    float32           `json:"pitch"`
	Dim      string            `json:"dim"`
	DayTime  int64             `json:"dayTime"`
	HP       float32           `json:"hp"`
	Food     int32             `json:"food"`
	Exp      float32           `json:"exp"`
	ExpLvl   int32             `json:"expLvl"`
	Air      int32             `json:"air"`
	InWater  bool              `json:"inWater,omitempty"`
	Rain        float32           `json:"rain,omitempty"`
	Thunder     float32           `json:"thunder,omitempty"`
	Sleeping    bool              `json:"sleeping,omitempty"`
	SleepFacing string            `json:"sleepFacing,omitempty"`
	HeldSlot    int               `json:"heldSlot"`
	HeldItem string            `json:"heldItem,omitempty"`
	SwingSeq uint32            `json:"swingSeq,omitempty"`
	Dig      *worldDigDTO      `json:"dig,omitempty"`
	Eating   bool              `json:"eating,omitempty"`
	Effects  []worldEffectDTO  `json:"effects,omitempty"`
	Inv      *worldInvDTO      `json:"inv,omitempty"`
	Entities []worldEntityDTO  `json:"entities"`
	Chat     []GameChatMsg     `json:"chat,omitempty"`
	Sounds   []worldSoundDTO   `json:"sounds,omitempty"`
	Chunks   map[string]uint32 `json:"chunks,omitempty"`
	Dirty    []string          `json:"dirty,omitempty"`
}

func armorDefensePoints(name string) int {
	if p, ok := proto.ItemProps(name); ok && p.Armor > 0 {
		return int(p.Armor)
	}
	return 0
}

func (a *MooAgent) buildWorldStateDTO(includeChunks bool, includeInv bool, sinceDirtySeq uint64) (worldStateDTO, uint64, uint64, uint64) {
	a.mu.RLock()
	w := a.world
	online := a.online
	action := a.currentAction
	a.mu.RUnlock()
	nowMs := time.Now().UnixMilli()
	if w == nil {
		return worldStateDTO{TS: nowMs, Online: false, Action: action, Dim: "overworld", Chunks: map[string]uint32{}}, 0, 0, sinceDirtySeq
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()

	heldSlot := w.HeldSlot
	if heldSlot < 0 || heldSlot > 8 {
		heldSlot = 0
	}
	heldItem := ""
	if s := w.Inv[36+heldSlot]; s.Count > 0 {
		heldItem = s.Name
	}

	var digDTO *worldDigDTO
	if w.DigActive {
		p := 1.0
		if w.DigDurMs > 0 {
			p = float64(nowMs-w.DigStartMs) / float64(w.DigDurMs)
			if p < 0 {
				p = 0
			} else if p > 1 {
				p = 1
			}
		}
		digDTO = &worldDigDTO{X: w.DigX, Y: w.DigY, Z: w.DigZ, P: math.Round(p*100) / 100}
	}

	var effectsDTO []worldEffectDTO
	for effID, lvl := range w.Effects {
		if lvl > 0 {
			if name := world.EffectNameByID(effID); name != "" {
				effectsDTO = append(effectsDTO, worldEffectDTO{Name: name, Lvl: lvl})
			}
		}
	}

	// Fast FNV hash of inventory + armor + offhand so we only serialize full inv when it actually changes
	var invHash uint64 = 14695981039346656037
	hashSlot := func(s world.Slot) {
		for i := 0; i < len(s.Name); i++ {
			invHash ^= uint64(s.Name[i])
			invHash *= 1099511628211
		}
		invHash ^= uint64(s.Count)
		invHash *= 1099511628211
		invHash ^= uint64(s.Damage)
		invHash *= 1099511628211
		if s.Enchanted {
			invHash ^= 1
			invHash *= 1099511628211
		}
	}
	for i := 5; i <= 8; i++ {
		hashSlot(w.Inv[i])
	}
	for i := 9; i <= 45; i++ {
		hashSlot(w.Inv[i])
	}

	makeSlotDTO := func(s world.Slot) worldSlotDTO {
		if s.Count <= 0 || s.Name == "" {
			return worldSlotDTO{}
		}
		dto := worldSlotDTO{Name: s.Name, Count: s.Count, Enchanted: s.Enchanted}
		if s.Damage > 0 {
			if mx := world.ItemMaxDamage(s.Name); mx > 0 {
				dto.Damage = s.Damage
				dto.MaxDmg = mx
			}
		}
		return dto
	}

	var invDTO *worldInvDTO
	if includeInv {
		inv := &worldInvDTO{}
		for i := 0; i < 9; i++ {
			inv.Hotbar[i] = makeSlotDTO(w.Inv[36+i])
		}
		for i := 0; i < 27; i++ {
			inv.Main[i] = makeSlotDTO(w.Inv[9+i])
		}
		for i := 0; i < 4; i++ {
			s := w.Inv[5+i]
			inv.Armor[i] = makeSlotDTO(s)
			if s.Count > 0 && s.Name != "" {
				inv.ArmorPoints += armorDefensePoints(s.Name)
			}
		}
		inv.Offhand = makeSlotDTO(w.Inv[45])
		invDTO = inv
	}

	headBlk := w.GetBlockNameLocked(int(math.Floor(w.X)), int(math.Floor(w.Y+1.62)), int(math.Floor(w.Z)))
	inWater := headBlk == "water" || headBlk == "bubble_column"

	bedFacingAtLocked := func(x, y, z float64) string {
		bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
		for _, dy := range []int{0, -1} {
			if st := w.GetBlockStateLocked(bx, by+dy, bz); st != 0 {
				if strings.HasSuffix(proto.BlockNameByState(st), "_bed") {
					if f := proto.StateFacing(st); f != "" {
						return f
					}
				}
			}
		}
		return ""
	}

	selfSleepFacing := ""
	if w.Sleeping {
		selfSleepFacing = bedFacingAtLocked(w.X, w.Y, w.Z)
	}

	dto := worldStateDTO{
		TS:          nowMs,
		Online:      online,
		Action:      action,
		X:           math.Round(w.X*1000) / 1000,
		Y:           math.Round(w.Y*1000) / 1000,
		Z:           math.Round(w.Z*1000) / 1000,
		Yaw:         float32(math.Round(float64(w.Yaw)*100) / 100),
		Pitch:       float32(math.Round(float64(w.Pitch)*100) / 100),
		Dim:         strings.TrimPrefix(w.Dimension, "minecraft:"),
		DayTime:     w.DayTime,
		HP:          w.Health,
		Food:        w.Food,
		Exp:         float32(math.Round(float64(w.ExpProgress)*1000) / 1000),
		ExpLvl:      w.ExpLevel,
		Air:         w.Air,
		InWater:     inWater,
		Rain:        float32(math.Round(float64(w.RainLevel)*100) / 100),
		Thunder:     float32(math.Round(float64(w.ThunderLvl)*100) / 100),
		Sleeping:    w.Sleeping,
		SleepFacing: selfSleepFacing,
		HeldSlot:    heldSlot,
		HeldItem:    heldItem,
		SwingSeq:    w.SwingSeq,
		Dig:         digDTO,
		Eating:      w.EatingUntilMs > nowMs,
		Effects:     effectsDTO,
		Inv:         invDTO,
		Entities:    make([]worldEntityDTO, 0, 16),
	}

	// Collect nearby entities within 64 blocks (and dropped items / XP orbs / arrows within 28 blocks!)
	for _, e := range w.Entities {
		if e == nil || e.ID == w.EntityID {
			continue
		}
		dx := e.X - w.X
		dy := e.Y - w.Y
		dz := e.Z - w.Z
		distSq := dx*dx + dy*dy + dz*dz
		if e.TypeName == "item" || e.TypeName == "experience_orb" || e.TypeName == "arrow" {
			if distSq > 28*28 {
				continue
			}
		} else if distSq > 64*64 {
			continue
		}
		entName := e.PlayerName
		if (e.TypeName == "item" || e.TypeName == "item_frame" || e.TypeName == "glow_item_frame") && e.ItemName != "" {
			entName = e.ItemName
		}
		entSleepFacing := ""
		if e.Sleeping {
			entSleepFacing = bedFacingAtLocked(e.X, e.Y, e.Z)
		}
		dto.Entities = append(dto.Entities, worldEntityDTO{
			ID:          e.ID,
			Type:        e.TypeName,
			Name:        entName,
			X:           math.Round(e.X*100) / 100,
			Y:           math.Round(e.Y*100) / 100,
			Z:           math.Round(e.Z*100) / 100,
			Yaw:         float32(math.Round(float64(e.Yaw)*10) / 10),
			Pitch:       float32(math.Round(float64(e.Pitch)*10) / 10),
			Sleeping:    e.Sleeping,
			SleepFacing: entSleepFacing,
		})
	}

	// Hash ONLY chunk presence (cx, cz) so single-block edits emit lightweight "dirty" section keys
	// instead of forcing a full 121-chunk map resend and full-column re-fetch!
	pcx := int32(math.Floor(w.X)) >> 4
	pcz := int32(math.Floor(w.Z)) >> 4
	var chunkHash uint64 = 14695981039346656037
	for i := 0; i < len(w.Dimension); i++ {
		chunkHash ^= uint64(w.Dimension[i])
		chunkHash *= 1099511628211
	}
	var chunks map[string]uint32
	if includeChunks {
		chunks = make(map[string]uint32, 121)
	}
	for dz := int32(-worldStreamChunkRadius); dz <= worldStreamChunkRadius; dz++ {
		for dx := int32(-worldStreamChunkRadius); dx <= worldStreamChunkRadius; dx++ {
			cx, cz := pcx+dx, pcz+dz
			if ch, ok := w.Chunks[world.ChunkKey{X: cx, Z: cz}]; ok && ch != nil {
				h := (uint64(uint32(cx)) << 32) ^ uint64(uint32(cz))
				chunkHash ^= h
				chunkHash *= 1099511628211
				if includeChunks {
					rev := ch.Rev
					if rev == 0 {
						rev = 1
					}
					chunks[fmt.Sprintf("%d,%d", cx, cz)] = rev
				}
			}
		}
	}
	if includeChunks {
		dto.Chunks = chunks
	}

	// Collect fine-grained 16x16x16 dirty sections since sinceDirtySeq
	latestSeq := w.DirtySeq
	if sinceDirtySeq > 0 && latestSeq > sinceDirtySeq {
		seen := map[string]struct{}{}
		for _, ds := range w.DirtySections {
			if ds.Seq <= sinceDirtySeq {
				continue
			}
			if ds.CX < pcx-worldStreamChunkRadius || ds.CX > pcx+worldStreamChunkRadius ||
				ds.CZ < pcz-worldStreamChunkRadius || ds.CZ > pcz+worldStreamChunkRadius {
				continue
			}
			k := fmt.Sprintf("%d,%d,%d", ds.CX, ds.SY, ds.CZ)
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				dto.Dirty = append(dto.Dirty, k)
			}
		}
	}

	return dto, chunkHash, invHash, latestSeq
}

// handleWorldStream streams lightweight timestamped pose & entities at 20 Hz (matching MC 20 TPS)
// and only includes the chunk revision map when chunks actually change (~85% less SSE traffic).
func (a *MooAgent) handleWorldStream(ctx context.Context, rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	flusher, ok := rw.(http.Flusher)
	if !ok {
		http.Error(rw, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	rw.Header().Set("Connection", "keep-alive")
	rw.Header().Set("X-Accel-Buffering", "no")

	// Persistent streaming zstd sliding-window (128KB FIFO history across 20Hz SSE frames -> ~85-90% smaller stream!)
	var zstdStream *zstd.Encoder
	if enc, err := zstd.NewWriter(rw, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithWindowSize(128<<10)); err == nil {
		rw.Header().Set("Content-Encoding", "zstd")
		zstdStream = enc
		defer zstdStream.Close()
	}

	if a.webViewers.Add(1) >= 1 {
		select {
		case a.triggerCh <- struct{}{}:
		default:
		}
	}
	defer a.webViewers.Add(-1)

	reqCtx := r.Context()
	ticker := time.NewTicker(50 * time.Millisecond) // 20 Hz matching MC server tick rate
	defer ticker.Stop()

	var lastCore string
	var lastChunkHash uint64
	var lastInvHash uint64
	var lastDirtySeq uint64
	var lastChatID uint64
	var lastSoundSeq uint64
	var lastEmit time.Time

	emit := func(force bool) bool {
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

		// Compare pose/action/entities/chunks without timestamp to avoid redundant sends when idle
		savedTS := dto.TS
		dto.TS = 0
		coreBytes, err := json.Marshal(dto)
		if err != nil {
			return true
		}
		coreStr := string(coreBytes)
		if !force && !chunksChanged && !invChanged && len(dto.Dirty) == 0 && len(dto.Chat) == 0 && len(dto.Sounds) == 0 && coreStr == lastCore && time.Since(lastEmit) < 1200*time.Millisecond {
			return true
		}
		lastCore = coreStr
		lastChunkHash = chunkHash
		lastInvHash = invHash
		lastDirtySeq = latestSeq
		lastChatID = latestChatID
		lastSoundSeq = latestSoundSeq
		lastEmit = time.Now()

		dto.TS = savedTS
		raw, err := json.Marshal(dto)
		if err != nil {
			return true
		}
		if zstdStream != nil {
			if _, err := fmt.Fprintf(zstdStream, "data: %s\n\n", raw); err != nil {
				return false
			}
			if err := zstdStream.Flush(); err != nil {
				return false
			}
		} else {
			if _, err := fmt.Fprintf(rw, "data: %s\n\n", raw); err != nil {
				return false
			}
		}
		flusher.Flush()
		return true
	}

	if !emit(true) {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-reqCtx.Done():
			return
		case <-ticker.C:
			if !emit(false) {
				return
			}
		}
	}
}

type rawSectionSnap struct {
	sy          int
	singleState uint16
	blocks      []uint16
}

type rawChunkSnap struct {
	cx, cz   int32
	rev      uint32
	minY     int
	sections []rawSectionSnap
}

func writeCompressedBin(rw http.ResponseWriter, raw []byte) {
	rw.Header().Set("Content-Type", "application/octet-stream")
	rw.Header().Set("Cache-Control", "no-store")
	if enc := getZstdEncoder(); enc != nil {
		compressed := enc.EncodeAll(raw, make([]byte, 0, len(raw)/3+16))
		rw.Header().Set("Content-Encoding", "zstd")
		_, _ = rw.Write(compressed)
		return
	}
	_, _ = rw.Write(raw)
}

// buildMCHKFrame wraps encoded per-chunk binary blobs into a compact little-endian MCHK v1 frame:
// Header (8B): "MCHK" + u16 version(1) + u16 numChunks, followed by each chunk blob.
func buildMCHKFrame(chunks [][]byte) []byte {
	total := 8
	for _, c := range chunks {
		total += len(c)
	}
	buf := make([]byte, 8, total)
	copy(buf[0:4], "MCHK")
	binary.LittleEndian.PutUint16(buf[4:6], 1)
	binary.LittleEndian.PutUint16(buf[6:8], uint16(len(chunks)))
	for _, c := range chunks {
		buf = append(buf, c...)
	}
	return buf
}

// handleWorldChunks returns zstd-compressed, zero-JSON binary MCHK v1 RLE-encoded chunk sections
// with raw MC 26.4.1 stateID palettes. Supports full chunks (?c=cx,cz;...) OR single sections (?s=cx,sy,cz;...).
func (a *MooAgent) handleWorldChunks(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		rw.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	keysParam := strings.TrimSpace(r.URL.Query().Get("c"))
	secParam := strings.TrimSpace(r.URL.Query().Get("s"))
	if keysParam == "" && secParam == "" {
		http.Error(rw, "missing c or s param", http.StatusBadRequest)
		return
	}

	a.mu.RLock()
	w := a.world
	a.mu.RUnlock()
	if w == nil {
		writeCompressedBin(rw, buildMCHKFrame(nil))
		return
	}

	// Fast single-section mode: ?s=cx,sy,cz;... (95% smaller payload on block edits!)
	if secParam != "" {
		parts := strings.Split(secParam, ";")
		if len(parts) > 32 {
			parts = parts[:32]
		}
		snaps := make([]rawChunkSnap, 0, len(parts))
		w.Mu.RLock()
		for _, p := range parts {
			xyz := strings.Split(strings.TrimSpace(p), ",")
			if len(xyz) != 3 {
				continue
			}
			cx, err1 := strconv.Atoi(xyz[0])
			sy, err2 := strconv.Atoi(xyz[1])
			cz, err3 := strconv.Atoi(xyz[2])
			if err1 != nil || err2 != nil || err3 != nil {
				continue
			}
			ch, ok := w.Chunks[world.ChunkKey{X: int32(cx), Z: int32(cz)}]
			if !ok || ch == nil {
				continue
			}
			secIdx := sy - (ch.MinY >> 4)
			if secIdx < 0 || secIdx >= len(ch.Sections) {
				continue
			}
			sec := ch.Sections[secIdx]
			rev := ch.Rev
			if rev == 0 {
				rev = 1
			}
			snap := rawChunkSnap{cx: ch.X, cz: ch.Z, rev: rev, minY: ch.MinY}
			if sec != nil {
				if sec.Blocks == nil {
					snap.sections = []rawSectionSnap{{sy: sy, singleState: sec.SingleState}}
				} else {
					cp := make([]uint16, len(sec.Blocks))
					copy(cp, sec.Blocks)
					snap.sections = []rawSectionSnap{{sy: sy, blocks: cp}}
				}
			}
			snaps = append(snaps, snap)
		}
		w.Mu.RUnlock()

		out := make([][]byte, 0, len(snaps))
		for _, snap := range snaps {
			out = append(out, encodeChunkPayloadBin(snap))
		}
		writeCompressedBin(rw, buildMCHKFrame(out))
		return
	}

	parts := strings.Split(keysParam, ";")
	if len(parts) > worldMaxChunksPerReq {
		parts = parts[:worldMaxChunksPerReq]
	}

	type reqCoord struct {
		cx, cz int32
	}
	coords := make([]reqCoord, 0, len(parts))
	for _, p := range parts {
		xy := strings.Split(strings.TrimSpace(p), ",")
		if len(xy) != 2 {
			continue
		}
		cx, err1 := strconv.Atoi(xy[0])
		cz, err2 := strconv.Atoi(xy[1])
		if err1 != nil || err2 != nil {
			continue
		}
		coords = append(coords, reqCoord{cx: int32(cx), cz: int32(cz)})
	}

	// First check chunk revision under w.Mu.RLock and serve pre-encoded binary blobs without copying blocks.
	type needSnap struct {
		key  chunkCacheKey
		snap rawChunkSnap
	}
	out := make([][]byte, 0, len(coords))
	var misses []needSnap

	w.Mu.RLock()
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	for _, cc := range coords {
		ch, ok := w.Chunks[world.ChunkKey{X: cc.cx, Z: cc.cz}]
		if !ok || ch == nil {
			continue
		}
		rev := ch.Rev
		if rev == 0 {
			rev = 1
		}
		ck := chunkCacheKey{dim: dim, cx: ch.X, cz: ch.Z, rev: rev}
		chunkPayloadCacheMu.RLock()
		cachedBin, hit := chunkPayloadCache[ck]
		chunkPayloadCacheMu.RUnlock()
		if hit {
			out = append(out, cachedBin)
			continue
		}
		snap := rawChunkSnap{
			cx:   ch.X,
			cz:   ch.Z,
			rev:  rev,
			minY: ch.MinY,
		}
		for i, sec := range ch.Sections {
			if sec == nil {
				continue
			}
			if sec.Blocks == nil && sec.SingleState == 0 {
				continue
			}
			sy := (ch.MinY >> 4) + i
			if sec.Blocks == nil {
				snap.sections = append(snap.sections, rawSectionSnap{
					sy:          sy,
					singleState: sec.SingleState,
				})
			} else {
				cp := make([]uint16, len(sec.Blocks))
				copy(cp, sec.Blocks)
				snap.sections = append(snap.sections, rawSectionSnap{
					sy:     sy,
					blocks: cp,
				})
			}
		}
		misses = append(misses, needSnap{key: ck, snap: snap})
	}
	w.Mu.RUnlock()

	if len(misses) > 0 {
		for _, m := range misses {
			bin := encodeChunkPayloadBin(m.snap)
			out = append(out, bin)
			putChunkCacheFIFO(m.key, bin)
		}
	}

	writeCompressedBin(rw, buildMCHKFrame(out))
}

// encodeChunkPayloadBin serializes one chunk directly into MCHK v1 little-endian binary:
// [cx:i32][cz:i32][rev:u32][minY:i16][nStates:u16][nSections:u16]
// [states: u16 * nStates]
// repeat nSections: [sy:i16][rleLen:u16][rle: u16 * rleLen]
func encodeChunkPayloadBin(snap rawChunkSnap) []byte {
	states := []uint16{0}
	stateToPal := map[uint16]uint16{0: 0}

	resolveState := func(st uint16) uint16 {
		if idx, ok := stateToPal[st]; ok {
			return idx
		}
		idx := uint16(len(states))
		states = append(states, st)
		stateToPal[st] = idx
		return idx
	}

	type binSec struct {
		sy  int16
		rle []uint16
	}
	sections := make([]binSec, 0, len(snap.sections))
	totalRLE := 0
	for _, sec := range snap.sections {
		if sec.blocks == nil {
			palIdx := resolveState(sec.singleState)
			if palIdx == 0 {
				continue
			}
			sections = append(sections, binSec{
				sy:  int16(sec.sy),
				rle: []uint16{palIdx, world.BlocksPerSection},
			})
			totalRLE += 2
			continue
		}

		rle := make([]uint16, 0, 256)
		curVal := resolveState(sec.blocks[0])
		var curRun uint16 = 1
		nonEmpty := curVal != 0
		for i := 1; i < len(sec.blocks); i++ {
			v := resolveState(sec.blocks[i])
			if v != 0 {
				nonEmpty = true
			}
			if v == curVal {
				curRun++
			} else {
				rle = append(rle, curVal, curRun)
				curVal = v
				curRun = 1
			}
		}
		if !nonEmpty {
			continue
		}
		rle = append(rle, curVal, curRun)
		sections = append(sections, binSec{
			sy:  int16(sec.sy),
			rle: rle,
		})
		totalRLE += len(rle)
	}

	size := 18 + len(states)*2 + len(sections)*4 + totalRLE*2
	buf := make([]byte, size)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(snap.cx))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(snap.cz))
	binary.LittleEndian.PutUint32(buf[8:12], snap.rev)
	binary.LittleEndian.PutUint16(buf[12:14], uint16(int16(snap.minY)))
	binary.LittleEndian.PutUint16(buf[14:16], uint16(len(states)))
	binary.LittleEndian.PutUint16(buf[16:18], uint16(len(sections)))
	off := 18
	for _, st := range states {
		binary.LittleEndian.PutUint16(buf[off:off+2], st)
		off += 2
	}
	for _, sec := range sections {
		binary.LittleEndian.PutUint16(buf[off:off+2], uint16(sec.sy))
		binary.LittleEndian.PutUint16(buf[off+2:off+4], uint16(len(sec.rle)))
		off += 4
		for _, v := range sec.rle {
			binary.LittleEndian.PutUint16(buf[off:off+2], v)
			off += 2
		}
	}
	return buf
}
