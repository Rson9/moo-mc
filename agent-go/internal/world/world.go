package world

import (
	"bytes"
	"encoding/binary"
	"math"
	"regexp"
	"strconv"
	"sync"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
)

type Slot struct {
	ItemID int32
	Name   string
	Count  int32
}

type Entity struct {
	ID         int32
	UUID       uuid.UUID
	TypeID     int32
	TypeName   string
	PlayerName string
	X, Y, Z    float64
	Yaw, Pitch float32
}

type World struct {
	Mu sync.RWMutex

	// Self state
	EntityID       int32
	PositionReady  bool
	LastTeleportAt time.Time
	X, Y, Z        float64
	VX, VY, VZ float64
	Yaw, Pitch float32
	OnGround   bool
	Health     float32
	Food       int32
	Saturation float32
	GameMode   string
	Dimension  string
	HeldSlot   int
	GameTime   int64
	DayTime    int64

	// World & Entities
	Chunks   map[ChunkKey]*Chunk
	Entities map[int32]*Entity
	Players  map[uuid.UUID]string

	// Inventory (player window 0: 0..45)
	Inv [46]Slot

	// Open non-player container
	OpenWindowID   int32
	OpenWindowType int32
	OpenSlots      []Slot

	ChunkParseErrors int
	ChunksLoaded     int
}

func New() *World {
	return &World{
		GameMode:  "survival",
		Dimension: "overworld",
		Health:    20,
		Food:      20,
		Chunks:    make(map[ChunkKey]*Chunk),
		Entities:  make(map[int32]*Entity),
		Players:   make(map[uuid.UUID]string),
	}
}

func (w *World) GetBlockName(x, y, z int) string {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	return w.getBlockNameLocked(x, y, z)
}

func (w *World) getBlockNameLocked(x, y, z int) string {
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	ch, ok := w.Chunks[ChunkKey{X: cx, Z: cz}]
	if !ok {
		return "air"
	}
	st := ch.GetBlockState(x&15, y, z&15)
	return proto.BlockNameByState(st)
}

func (w *World) HasChunkAt(x, z int) bool {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	_, ok := w.Chunks[ChunkKey{X: int32(x >> 4), Z: int32(z >> 4)}]
	return ok
}

func (w *World) Pos() (float64, float64, float64) {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	return w.X, w.Y, w.Z
}

func (w *World) SetPos(x, y, z float64, yaw, pitch float32, onGround bool) {
	w.Mu.Lock()
	w.X, w.Y, w.Z = x, y, z
	w.Yaw, w.Pitch = yaw, pitch
	w.OnGround = onGround
	w.Mu.Unlock()
}

func (w *World) HeldItem() Slot {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	idx := 36 + w.HeldSlot
	if idx < 36 || idx > 44 {
		return Slot{}
	}
	return w.Inv[idx]
}

func (w *World) InvSummary() map[string]int {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	out := make(map[string]int)
	for i := 5; i <= 45; i++ {
		if w.Inv[i].Count > 0 && w.Inv[i].Name != "" {
			out[w.Inv[i].Name] += int(w.Inv[i].Count)
		}
	}
	return out
}

func (w *World) FindHotbarSlot(match func(name string) bool) int {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	for i := 0; i < 9; i++ {
		s := w.Inv[36+i]
		if s.Count > 0 && match(s.Name) {
			return i
		}
	}
	return -1
}

// HandlePacket updates world state from incoming S2C Play packets.
func (w *World) HandlePacket(p pk.Packet) {
	switch p.ID {
	case proto.S2CPlayLevelChunkWithLight:
		ch, err := ParseLevelChunkWithLight(p.Data, OverworldSections, OverworldMinY)
		w.Mu.Lock()
		if err != nil {
			w.ChunkParseErrors++
		}
		if ch != nil {
			w.Chunks[ChunkKey{X: ch.X, Z: ch.Z}] = ch
			w.ChunksLoaded = len(w.Chunks)
		}
		w.Mu.Unlock()

	case proto.S2CPlayForgetLevelChunk:
		var packed pk.Long
		if err := p.Scan(&packed); err == nil {
			cz := int32(packed >> 32)
			cx := int32(packed)
			w.Mu.Lock()
			delete(w.Chunks, ChunkKey{X: cx, Z: cz})
			w.ChunksLoaded = len(w.Chunks)
			w.Mu.Unlock()
		}

	case proto.S2CPlayBlockUpdate:
		var pos pk.Long
		var state pk.VarInt
		if err := p.Scan(&pos, &state); err == nil {
			x, y, z := DecodeBlockPos(int64(pos))
			w.Mu.Lock()
			if ch, ok := w.Chunks[ChunkKey{X: int32(x >> 4), Z: int32(z >> 4)}]; ok {
				ch.SetBlockState(x&15, y, z&15, int32(state))
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlaySectionBlocksUpdate:
		r := bytes.NewReader(p.Data)
		var secPos int64
		if err := binary.Read(r, binary.BigEndian, &secPos); err != nil {
			return
		}
		sx := int(secPos >> 42)
		sz := int((secPos << 22) >> 42)
		sy := int((secPos << 44) >> 44)
		var count pk.VarInt
		if _, err := count.ReadFrom(r); err != nil {
			return
		}
		w.Mu.Lock()
		if ch, ok := w.Chunks[ChunkKey{X: int32(sx), Z: int32(sz)}]; ok {
			for i := 0; i < int(count); i++ {
				var entry pk.VarLong
				if _, err := entry.ReadFrom(r); err != nil {
					break
				}
				state := int32(entry >> 12)
				lx := int((entry >> 8) & 0xF)
				lz := int((entry >> 4) & 0xF)
				ly := int(entry & 0xF)
				ch.SetBlockState(lx, sy*16+ly, lz, state)
			}
		}
		w.Mu.Unlock()

	case proto.S2CPlayAddEntity:
		var (
			id         pk.VarInt
			u          pk.UUID
			typeID     pk.VarInt
			x, y, z    pk.Double
			pitch, yaw pk.Byte
		)
		if err := p.Scan(&id, &u, &typeID, &x, &y, &z); err == nil {
			_ = pitch
			_ = yaw
			tName := proto.EntityTypeNameByID(int32(typeID))
			w.Mu.Lock()
			pName := w.Players[uuid.UUID(u)]
			w.Entities[int32(id)] = &Entity{
				ID:         int32(id),
				UUID:       uuid.UUID(u),
				TypeID:     int32(typeID),
				TypeName:   tName,
				PlayerName: pName,
				X:          float64(x),
				Y:          float64(y),
				Z:          float64(z),
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayRemoveEntities:
		r := bytes.NewReader(p.Data)
		var count pk.VarInt
		if _, err := count.ReadFrom(r); err == nil {
			w.Mu.Lock()
			for i := 0; i < int(count); i++ {
				var id pk.VarInt
				if _, err := id.ReadFrom(r); err != nil {
					break
				}
				delete(w.Entities, int32(id))
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayMoveEntityPos, proto.S2CPlayMoveEntityPosRot:
		var (
			id         pk.VarInt
			dx, dy, dz pk.Short
		)
		if err := p.Scan(&id, &dx, &dy, &dz); err == nil {
			w.Mu.Lock()
			if e, ok := w.Entities[int32(id)]; ok {
				e.X += float64(dx) / 4096.0
				e.Y += float64(dy) / 4096.0
				e.Z += float64(dz) / 4096.0
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayTeleportEntity:
		var (
			id      pk.VarInt
			x, y, z pk.Double
		)
		if err := p.Scan(&id, &x, &y, &z); err == nil {
			w.Mu.Lock()
			if e, ok := w.Entities[int32(id)]; ok {
				e.X, e.Y, e.Z = float64(x), float64(y), float64(z)
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayGameEvent:
		var (
			ev  pk.UnsignedByte
			val pk.Float
		)
		if err := p.Scan(&ev, &val); err == nil && ev == 3 {
			modes := map[int]string{0: "survival", 1: "creative", 2: "adventure", 3: "spectator"}
			if gm, ok := modes[int(math.Round(float64(val)))]; ok {
				w.Mu.Lock()
				w.GameMode = gm
				w.Mu.Unlock()
			}
		}

	case proto.S2CPlaySetTime:
		var gameTime pk.Long
		if err := p.Scan(&gameTime); err == nil {
			w.Mu.Lock()
			w.GameTime = int64(gameTime)
			w.DayTime = int64(gameTime) % 24000
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetHeldSlot:
		var slot pk.VarInt
		if err := p.Scan(&slot); err == nil && slot >= 0 && slot <= 8 {
			w.Mu.Lock()
			w.HeldSlot = int(slot)
			w.Mu.Unlock()
		}

	case proto.S2CPlayContainerSetSlot:
		var (
			winID   pk.VarInt
			stateID pk.VarInt
			slotIdx pk.Short
			count   pk.VarInt
		)
		r := bytes.NewReader(p.Data)
		if _, err := winID.ReadFrom(r); err != nil {
			return
		}
		if _, err := stateID.ReadFrom(r); err != nil {
			return
		}
		if _, err := slotIdx.ReadFrom(r); err != nil {
			return
		}
		if _, err := count.ReadFrom(r); err != nil {
			return
		}
		var slot Slot
		if count > 0 {
			var itemID pk.VarInt
			if _, err := itemID.ReadFrom(r); err == nil {
				slot = Slot{
					ItemID: int32(itemID),
					Name:   proto.ItemNameByID(int32(itemID)),
					Count:  int32(count),
				}
			}
		}
		w.Mu.Lock()
		if winID == 0 && slotIdx >= 0 && int(slotIdx) < len(w.Inv) {
			w.Inv[slotIdx] = slot
		} else if int32(winID) == w.OpenWindowID && slotIdx >= 0 && int(slotIdx) < len(w.OpenSlots) {
			w.OpenSlots[slotIdx] = slot
		}
		w.Mu.Unlock()

	case proto.S2CPlayOpenScreen:
		var (
			winID   pk.VarInt
			winType pk.VarInt
		)
		if err := p.Scan(&winID, &winType); err == nil {
			w.Mu.Lock()
			w.OpenWindowID = int32(winID)
			w.OpenWindowType = int32(winType)
			w.OpenSlots = make([]Slot, 90)
			w.Mu.Unlock()
		}
	}
}

var (
	reSNBTSlot  = regexp.MustCompile(`Slot:\s*(-?\d+)b`)
	reSNBTCount = regexp.MustCompile(`count:\s*(\d+)`)
	reSNBTID    = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
)

// splitTopLevelSNBT extracts top-level `{...}` items from a `[...]` SNBT list, handling nested components.
func splitTopLevelSNBT(s string) []string {
	var out []string
	depth := 0
	start := -1
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '"' && (i == 0 || s[i-1] != '\\') {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			if depth == 0 {
				start = i
			}
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 && start >= 0 {
				out = append(out, s[start:i+1])
				start = -1
			}
		}
	}
	return out
}

// SyncInventoryFromSNBT updates player inventory slots from RCON `data get entity <user> Inventory`.
func (w *World) SyncInventoryFromSNBT(snbt string) {
	if snbt == "" {
		return
	}
	var next [46]Slot
	for _, obj := range splitTopLevelSNBT(snbt) {
		ms := reSNBTSlot.FindStringSubmatch(obj)
		mc := reSNBTCount.FindStringSubmatch(obj)
		mi := reSNBTID.FindStringSubmatch(obj)
		if len(ms) < 2 || len(mc) < 2 || len(mi) < 2 {
			continue
		}
		nbtSlot, _ := strconv.Atoi(ms[1])
		cnt, _ := strconv.Atoi(mc[1])
		name := mi[1]
		var winSlot int
		switch {
		case nbtSlot >= 0 && nbtSlot <= 8:
			winSlot = 36 + nbtSlot
		case nbtSlot >= 9 && nbtSlot <= 35:
			winSlot = nbtSlot
		case nbtSlot == 103:
			winSlot = 5
		case nbtSlot == 102:
			winSlot = 6
		case nbtSlot == 101:
			winSlot = 7
		case nbtSlot == 100:
			winSlot = 8
		case nbtSlot == -106:
			winSlot = 45
		default:
			continue
		}
		next[winSlot] = Slot{Name: name, Count: int32(cnt)}
	}
	w.Mu.Lock()
	w.Inv = next
	w.Mu.Unlock()
}
