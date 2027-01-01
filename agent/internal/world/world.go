package world

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tnze/go-mc/nbt"
	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
	"github.com/minorcell/moo-mc/agent/internal/proto"
)

type Slot struct {
	ItemID            int32
	Name              string
	Count             int32
	Damage            int32
	Enchanted         bool
	HasComps          bool
	Enchants          map[string]int
	Potion            string
	HasFireworkStar   bool // true if minecraft:fireworks contains any explosion (lethal if used for Elytra boost!)
	ChargedProjectile bool // true if minecraft:charged_projectiles contains >= 1 loaded arrow/firework
}

type Entity struct {
	ID         int32
	UUID       uuid.UUID
	TypeID     int32
	TypeName   string
	PlayerName string
	ItemName   string
	Sleeping   bool
	Aiming     bool // true when skeleton/pillager drawing bow or blaze charged (from entity metadata)
	X, Y, Z    float64
	VX, VY, VZ float64 // smoothed velocity in blocks/tick
	LastMoveAt time.Time
	Yaw, Pitch float32
}

func updateEntityVelocityLocked(e *Entity, oldX, oldY, oldZ float64) {
	now := time.Now()
	if !e.LastMoveAt.IsZero() {
		dtTicks := now.Sub(e.LastMoveAt).Seconds() * 20.0
		if dtTicks >= 0.25 && dtTicks <= 15.0 {
			vx := (e.X - oldX) / dtTicks
			vy := (e.Y - oldY) / dtTicks
			vz := (e.Z - oldZ) / dtTicks
			// Ignore teleports / implausible spikes (>2.0 blocks/tick).
			if vx*vx+vy*vy+vz*vz <= 4.0 {
				e.VX = 0.5*e.VX + 0.5*vx
				e.VY = 0.5*e.VY + 0.5*vy
				e.VZ = 0.5*e.VZ + 0.5*vz
			}
		} else if dtTicks > 15.0 {
			e.VX, e.VY, e.VZ = 0, 0, 0
		}
	}
	e.LastMoveAt = now
}

type damageSample struct {
	at     time.Time
	amount float32
}

// MerchantOffer represents a single villager trade from S2CPlayMerchantOffers (0x36).
type MerchantOffer struct {
	Index            int
	BuyA             string
	BuyACount        int
	BuyB             string
	BuyBCount        int
	Sell             string
	SellCount        int
	Uses             int
	MaxUses          int
	SpecialPriceDiff int
	OutOfStock       bool
}

// ChunkEvent identifies a chunk lifecycle transition emitted to World.ChunkEvents.
type ChunkEvent uint8

const (
	ChunkLoaded ChunkEvent = iota + 1
	ChunkChanged
	ChunkForgotten
)

type World struct {
	Mu sync.RWMutex

	// Self state
	EntityID       int32
	PositionReady  bool
	LastTeleportAt time.Time
	X, Y, Z        float64
	VX, VY, VZ     float64
	Yaw, Pitch     float32
	OnGround       bool
	Health         float32
	Food           int32
	Saturation     float32
	ExpProgress    float32
	ExpLevel       int32
	Air            int32 // 0..300 (300 = full air / 10 bubbles)
	OnFire         bool
	RidingID       int32 // Vehicle entity ID when riding horse/boat/minecart (0 = not riding)
	FallFlying     bool  // True while actively gliding with Elytra (C2SPlayPlayerCommand START_FALL_FLYING=6)
	RainLevel      float32
	ThunderLvl     float32
	Sleeping       bool
	Sneaking       bool
	GameMode       string
	Dimension      string
	HeldSlot       int
	GameTime       int64
	DayTime        int64

	// Latest damage & death causality (from S2CPlayDamageEvent & S2CPlayPlayerCombatKill)
	LastDamageAttackerID int32
	LastDamageSourcePos  *[3]float64
	LastDamageAt         time.Time
	AggroUntil           map[int32]time.Time
	LastDeathMsg         string
	LastDeathAt          time.Time

	// Sign texts cached from S2CPlayBlockEntityData (keyed by [x,y,z])
	SignTexts map[[3]int]string

	// World & Entities
	Chunks map[ChunkKey]*Chunk
	// ChunkEvents (optional) is notified, never blocking, when chunks load / change / are forgotten.
	ChunkEvents   func(kind ChunkEvent, dim string, key ChunkKey, ch *Chunk)
	VisitedChunks map[string]map[ChunkKey]bool // dim -> visited ChunkKeys (persisted for frontier exploration)
	visitedPath   string
	visitedDirty  bool
	Entities      map[int32]*Entity
	Players       map[uuid.UUID]string
	PlayerSkins   map[uuid.UUID]string

	// Inventory (player window 0: 0..45)
	Inv       [46]Slot
	InvSynced bool

	// Open non-player container
	OpenWindowID        int32
	OpenWindowType      int32
	WindowStateID       int32
	PlayerWindowStateID int32
	OpenSlotCount       int
	OpenSlots           []Slot
	OpenWindowProps     map[int16]int16
	MerchantOffers      []MerchantOffer

	// Active potion/mob effects on self (MC 26.4.1 registry ID -> level 1..N, i.e., amplifier+1)
	Effects map[int32]int32

	// Live player action telemetry for real-time 3D WebGL viewer
	SwingSeq      uint32
	DamageSeq     uint64
	DeathSeq      uint64
	CrisisSeq     uint64
	ChatSeq       uint64
	damageHistory []damageSample
	DigActive     bool
	DigX          int
	DigY          int
	DigZ          int
	DigStartMs    int64
	DigDurMs      int
	EatingUntilMs int64

	ChunkParseErrors int
	ChunksLoaded     int
	chunkRevSeq      uint32
	DirtySeq         uint64
	DirtySections    []DirtySectionEntry

	// Real-time vanilla MC sound events decoded from S2CPlaySound / S2CPlaySoundEntity
	SoundSeq     uint64
	RecentSounds []SoundEvent

	LastOverlayMsg string
	LastOverlayAt  time.Time
	UsingMainHand  bool
	ReflexShieldUp bool
	Retreating     bool

	// Protocol-synced cooldowns, boss bars, world border & server-authoritative attributes
	ItemCooldowns           map[string]time.Time
	BossBars                map[uuid.UUID]BossBar
	BorderCenterX           float64
	BorderCenterZ           float64
	BorderRadius            float64 // 0 = unset/unlimited
	MovementSpeed           float64 // 0 = vanilla default 0.1
	SneakingSpeed           float64 // 0 = vanilla default 0.3
	StepHeight              float64 // 0 = vanilla default 0.6
	WaterMovementEfficiency float64 // 0 = vanilla default 0.0 (Depth Strider adds level/3)
	BlockInteractionRange   float64 // 0 = vanilla default 4.5
	EntityInteractionRange  float64 // 0 = vanilla default 3.0
	DefaultSpawnDim         string
	DefaultSpawnPos         [3]int
	UseItemCompleteSeq      uint64
	TotemPopSeq             uint64
}

type BossBar struct {
	Title  string
	Health float32 // 0.0..1.0
}

type DirtySectionEntry struct {
	Seq uint64
	CX  int32
	SY  int
	CZ  int32
}

type SoundEvent struct {
	Seq   uint64
	Name  string
	X     float64
	Y     float64
	Z     float64
	Vol   float32
	Pitch float32
}

// SoundsSince returns all sound events recorded after sinceSeq and the latest SoundSeq.
func (w *World) SoundsSince(sinceSeq uint64) ([]SoundEvent, uint64) {
	if w == nil {
		return nil, sinceSeq
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	latest := w.SoundSeq
	if latest <= sinceSeq || len(w.RecentSounds) == 0 {
		return nil, latest
	}
	var out []SoundEvent
	for _, s := range w.RecentSounds {
		if s.Seq > sinceSeq {
			out = append(out, s)
		}
	}
	return out, latest
}

func (w *World) recordSoundLocked(name string, x, y, z float64, vol, pitch float32) {
	if name == "" {
		return
	}
	w.SoundSeq++
	w.RecentSounds = append(w.RecentSounds, SoundEvent{
		Seq:   w.SoundSeq,
		Name:  name,
		X:     x,
		Y:     y,
		Z:     z,
		Vol:   vol,
		Pitch: pitch,
	})
	if len(w.RecentSounds) > 48 {
		w.RecentSounds = w.RecentSounds[len(w.RecentSounds)-48:]
	}
}

func readSoundHolder(r *bytes.Reader) (string, bool) {
	var id pk.VarInt
	if _, err := id.ReadFrom(r); err != nil {
		return "", false
	}
	if id > 0 {
		return proto.SoundEventNameByID(int32(id) - 1), true
	}
	var loc pk.Identifier
	if _, err := loc.ReadFrom(r); err != nil {
		return "", false
	}
	var hasRange pk.Boolean
	if _, err := hasRange.ReadFrom(r); err != nil {
		return "", false
	}
	if hasRange {
		var rng pk.Float
		if _, err := rng.ReadFrom(r); err != nil {
			return "", false
		}
	}
	return strings.TrimPrefix(string(loc), "minecraft:"), true
}

func (w *World) recordDirtySectionLocked(cx int32, sy int, cz int32) {
	w.DirtySeq++
	w.DirtySections = append(w.DirtySections, DirtySectionEntry{
		Seq: w.DirtySeq, CX: cx, SY: sy, CZ: cz,
	})
	if len(w.DirtySections) > 128 {
		w.DirtySections = w.DirtySections[len(w.DirtySections)-128:]
	}
}

// MC 26.4.1 minecraft:mob_effect protocol IDs (aliased from cmd/codegen registries_gen.go).
const (
	EffectSpeed          = proto.MobEffectSpeed
	EffectSlowness       = proto.MobEffectSlowness
	EffectHaste          = proto.MobEffectHaste
	EffectMiningFatigue  = proto.MobEffectMiningFatigue
	EffectJumpBoost      = proto.MobEffectJumpBoost
	EffectFireResistance = proto.MobEffectFireResistance
	EffectWaterBreathing = proto.MobEffectWaterBreathing
	EffectPoison         = proto.MobEffectPoison
	EffectWither         = proto.MobEffectWither
	EffectLevitation     = proto.MobEffectLevitation
	EffectSlowFalling    = proto.MobEffectSlowFalling
	EffectConduitPower   = proto.MobEffectConduitPower
	EffectDolphinsGrace  = proto.MobEffectDolphinsGrace
	EffectFreezing       = proto.MobEffectFreezing
)

func (w *World) EffectLevel(effectID int32) int {
	w.Mu.RLock()
	lvl := int(w.Effects[effectID])
	w.Mu.RUnlock()
	return lvl
}

// RecordDamageSampleLocked records a real observed HP drop (called with w.Mu held)
// so Reflex can compute exact observed incoming DPS and Time-to-Live (TTL = HP / DPS).
func (w *World) RecordDamageSampleLocked(delta float32) {
	if delta <= 0 {
		return
	}
	now := time.Now()
	cutoff := now.Add(-4 * time.Second)
	kept := w.damageHistory[:0]
	for _, s := range w.damageHistory {
		if s.at.After(cutoff) {
			kept = append(kept, s)
		}
	}
	w.damageHistory = append(kept, damageSample{at: now, amount: delta})
}

// RecentDPS returns (observedDPS over last 4s, burstDamage over last 1.5s).
func (w *World) RecentDPS() (dps float64, burst float64) {
	now := time.Now()
	cut4 := now.Add(-4 * time.Second)
	cut15 := now.Add(-1500 * time.Millisecond)
	w.Mu.RLock()
	var sum4, sum15 float64
	var earliest time.Time
	for _, s := range w.damageHistory {
		if s.at.After(cut4) {
			sum4 += float64(s.amount)
			if earliest.IsZero() || s.at.Before(earliest) {
				earliest = s.at
			}
		}
		if s.at.After(cut15) {
			sum15 += float64(s.amount)
		}
	}
	w.Mu.RUnlock()
	if sum4 <= 0 {
		return 0, 0
	}
	span := now.Sub(earliest).Seconds()
	if span < 1.0 {
		span = 1.0
	} else if span > 4.0 {
		span = 4.0
	}
	return sum4 / span, sum15
}

func (w *World) RecordSwing() {
	w.Mu.Lock()
	w.SwingSeq++
	w.Mu.Unlock()
}

func (w *World) SetDigging(x, y, z, durMs int) {
	w.Mu.Lock()
	w.DigActive = true
	w.DigX, w.DigY, w.DigZ = x, y, z
	w.DigStartMs = time.Now().UnixMilli()
	w.DigDurMs = durMs
	w.Mu.Unlock()
}

func (w *World) ClearDigging() {
	w.Mu.Lock()
	w.DigActive = false
	w.Mu.Unlock()
}

func (w *World) SetEating(durMs int) {
	w.Mu.Lock()
	w.EatingUntilMs = time.Now().UnixMilli() + int64(durMs)
	w.Mu.Unlock()
}

func (w *World) ClearEating() {
	w.Mu.Lock()
	w.EatingUntilMs = 0
	w.Mu.Unlock()
}

func EffectNameByID(id int32) string {
	return proto.MobEffectNameByID(id)
}

func New() *World {
	return &World{
		GameMode:      "survival",
		Dimension:     "overworld",
		Health:        20,
		Food:          20,
		Air:           300,
		Chunks:        make(map[ChunkKey]*Chunk),
		VisitedChunks: make(map[string]map[ChunkKey]bool),
		Entities:      make(map[int32]*Entity),
		Players:       make(map[uuid.UUID]string),
		PlayerSkins:   make(map[uuid.UUID]string),
		Effects:       make(map[int32]int32),
		SignTexts:     make(map[[3]int]string),
	}
}

// SignTextAt returns cached sign text at (x,y,z) if any.
func (w *World) SignTextAt(x, y, z int) string {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	if w.SignTexts == nil {
		return ""
	}
	return w.SignTexts[[3]int{x, y, z}]
}

// MapRev returns the monotonic map revision counter bumped on every chunk load/unload or block update.
func (w *World) MapRev() uint32 {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	return w.chunkRevSeq
}

func (w *World) GetBlockState(x, y, z int) int32 {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	return w.GetBlockStateLocked(x, y, z)
}

// GetBlockStateChecked returns the block state and whether its chunk is currently loaded,
// using a single RLock (hot path for pathfinder neighbor generation).
func (w *World) GetBlockStateChecked(x, y, z int) (int32, bool) {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	ch, ok := w.Chunks[ChunkKey{X: int32(x >> 4), Z: int32(z >> 4)}]
	if !ok {
		return 0, false
	}
	return ch.GetBlockState(x&15, y, z&15), true
}

func (w *World) GetBlockStateLocked(x, y, z int) int32 {
	ch, ok := w.Chunks[ChunkKey{X: int32(x >> 4), Z: int32(z >> 4)}]
	if !ok {
		return 0
	}
	return ch.GetBlockState(x&15, y, z&15)
}

func (w *World) GetBlockFlags(x, y, z int) uint16 {
	return proto.BlockFlagsByState(w.GetBlockState(x, y, z))
}

func (w *World) GetBlockName(x, y, z int) string {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	return w.getBlockNameLocked(x, y, z)
}

func (w *World) GetBlockNameLocked(x, y, z int) string {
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
	return w.HasChunkAtLocked(x, z)
}

func (w *World) HasChunkAtLocked(x, z int) bool {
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
	for i := 9; i <= 44; i++ {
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

func dimensionBounds(dim string) (numSections, minY int) {
	d := strings.TrimPrefix(dim, "minecraft:")
	if d == "the_nether" || d == "the_end" {
		return 16, 0
	}
	return OverworldSections, OverworldMinY
}

// HandlePacket updates world state from incoming S2C Play packets.
func (w *World) HandlePacket(p pk.Packet) {
	switch p.ID {
	case proto.S2CPlayLevelChunkWithLight:
		w.Mu.RLock()
		dim := w.Dimension
		w.Mu.RUnlock()
		numSec, minY := dimensionBounds(dim)
		ch, err := ParseLevelChunkWithLight(p.Data, numSec, minY)
		var cb func(ChunkEvent, string, ChunkKey, *Chunk)
		var evDim string
		var evKey ChunkKey
		w.Mu.Lock()
		if err != nil {
			w.ChunkParseErrors++
		}
		if err == nil && ch != nil {
			w.chunkRevSeq++
			ch.Rev = w.chunkRevSeq
			key := ChunkKey{X: ch.X, Z: ch.Z}
			w.Chunks[key] = ch
			w.ChunksLoaded = len(w.Chunks)
			normDim := strings.TrimPrefix(w.Dimension, "minecraft:")
			if normDim == "" {
				normDim = "overworld"
			}
			if w.VisitedChunks == nil {
				w.VisitedChunks = make(map[string]map[ChunkKey]bool)
			}
			if w.VisitedChunks[normDim] == nil {
				w.VisitedChunks[normDim] = make(map[ChunkKey]bool)
			}
			if !w.VisitedChunks[normDim][key] {
				w.VisitedChunks[normDim][key] = true
				w.visitedDirty = true
			}
			cb, evDim, evKey = w.ChunkEvents, normDim, key
		}
		w.Mu.Unlock()
		if cb != nil && err == nil && ch != nil {
			cb(ChunkLoaded, evDim, evKey, nil)
		}

	case proto.S2CPlayForgetLevelChunk:
		var packed pk.Long
		if err := p.Scan(&packed); err == nil {
			cz := int32(packed >> 32)
			cx := int32(packed)
			key := ChunkKey{X: cx, Z: cz}
			w.Mu.Lock()
			forgotten := w.Chunks[key]
			delete(w.Chunks, key)
			w.ChunksLoaded = len(w.Chunks)
			w.chunkRevSeq++
			cb := w.ChunkEvents
			evDim := strings.TrimPrefix(w.Dimension, "minecraft:")
			if evDim == "" {
				evDim = "overworld"
			}
			w.Mu.Unlock()
			if cb != nil && forgotten != nil {
				cb(ChunkForgotten, evDim, key, forgotten)
			}
		}

	case proto.S2CPlayBlockUpdate:
		var pos pk.Long
		var state pk.VarInt
		if err := p.Scan(&pos, &state); err == nil {
			x, y, z := DecodeBlockPos(int64(pos))
			cx, cz := int32(x>>4), int32(z>>4)
			var cb func(ChunkEvent, string, ChunkKey, *Chunk)
			var evDim string
			w.Mu.Lock()
			if ch, ok := w.Chunks[ChunkKey{X: cx, Z: cz}]; ok {
				ch.SetBlockState(x&15, y, z&15, int32(state))
				w.chunkRevSeq++
				w.recordDirtySectionLocked(cx, y>>4, cz)
				cb = w.ChunkEvents
				evDim = strings.TrimPrefix(w.Dimension, "minecraft:")
				if evDim == "" {
					evDim = "overworld"
				}
			}
			w.Mu.Unlock()
			if cb != nil {
				cb(ChunkChanged, evDim, ChunkKey{X: cx, Z: cz}, nil)
			}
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
		var cb func(ChunkEvent, string, ChunkKey, *Chunk)
		var evDim string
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
			w.chunkRevSeq++
			w.recordDirtySectionLocked(int32(sx), sy, int32(sz))
			cb = w.ChunkEvents
			evDim = strings.TrimPrefix(w.Dimension, "minecraft:")
			if evDim == "" {
				evDim = "overworld"
			}
		}
		w.Mu.Unlock()
		if cb != nil {
			cb(ChunkChanged, evDim, ChunkKey{X: int32(sx), Z: int32(sz)}, nil)
		}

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
			var initYaw, initPitch float32
			if tName == "item_frame" || tName == "glow_item_frame" || tName == "painting" {
				fx := float64(x) - math.Floor(float64(x))
				fy := float64(y) - math.Floor(float64(y))
				fz := float64(z) - math.Floor(float64(z))
				switch {
				case fz < 0.1:
					initYaw = 0 // attached to north block, faces south (+Z)
				case fz > 0.9:
					initYaw = 180 // attached to south block, faces north (-Z)
				case fx < 0.1:
					initYaw = -90 // attached to west block, faces east (+X)
				case fx > 0.9:
					initYaw = 90 // attached to east block, faces west (-X)
				case fy < 0.1:
					initPitch = -90 // floor, faces up
				case fy > 0.9:
					initPitch = 90 // ceiling, faces down
				}
			}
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
				Yaw:        initYaw,
				Pitch:      initPitch,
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

	case proto.S2CPlayLogin:
		w.handleLogin(p.Data)

	case proto.S2CPlayRespawn:
		w.handleRespawn(p.Data)

	case proto.S2CPlayPlayerInfoUpdate:
		w.handlePlayerInfoUpdate(p.Data)

	case proto.S2CPlayPlayerInfoRemove:
		r := bytes.NewReader(p.Data)
		var count pk.VarInt
		if _, err := count.ReadFrom(r); err == nil {
			w.Mu.Lock()
			for i := 0; i < int(count); i++ {
				var u pk.UUID
				if _, err := u.ReadFrom(r); err != nil {
					break
				}
				delete(w.Players, uuid.UUID(u))
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayMoveEntityPos:
		w.handleMoveEntity(p.Data, false)

	case proto.S2CPlayMoveEntityPosRot:
		w.handleMoveEntity(p.Data, true)

	case proto.S2CPlayMoveEntityRot:
		// MC 26.4.1 ClientboundMoveEntityPacket$Rot: entityId (VarInt), onGround (Bool), yRot (Byte), xRot (Byte).
		var (
			id         pk.VarInt
			onGround   pk.Boolean
			yRot, xRot pk.Byte
		)
		if err := p.Scan(&id, &onGround, &yRot, &xRot); err == nil {
			w.Mu.Lock()
			if e, ok := w.Entities[int32(id)]; ok {
				e.Yaw = float32(yRot) * 360.0 / 256.0
				e.Pitch = float32(xRot) * 360.0 / 256.0
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayTeleportEntity:
		var (
			id         pk.VarInt
			x, y, z    pk.Double
			dx, dy, dz pk.Double
			yaw, pitch pk.Float
			relatives  pk.Int
		)
		if err := p.Scan(&id, &x, &y, &z, &dx, &dy, &dz, &yaw, &pitch, &relatives); err == nil {
			rel := int32(relatives)
			w.Mu.Lock()
			if e, ok := w.Entities[int32(id)]; ok {
				oldX, oldY, oldZ := e.X, e.Y, e.Z
				if rel&0x01 != 0 {
					e.X += float64(x)
				} else {
					e.X = float64(x)
				}
				if rel&0x02 != 0 {
					e.Y += float64(y)
				} else {
					e.Y = float64(y)
				}
				if rel&0x04 != 0 {
					e.Z += float64(z)
				} else {
					e.Z = float64(z)
				}
				updateEntityVelocityLocked(e, oldX, oldY, oldZ)
				if rel&0x08 != 0 {
					e.Yaw += float32(yaw)
				} else {
					e.Yaw = float32(yaw)
				}
				if rel&0x10 != 0 {
					e.Pitch += float32(pitch)
				} else {
					e.Pitch = float32(pitch)
				}
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayEntityPositionSync:
		w.handleEntityPositionSync(p.Data)

	case proto.S2CPlayGameEvent:
		var (
			ev  pk.UnsignedByte
			val pk.Float
		)
		if err := p.Scan(&ev, &val); err == nil {
			w.Mu.Lock()
			switch ev {
			case 1: // END_RAINING
				w.RainLevel = 0
				w.ThunderLvl = 0
			case 2: // BEGIN_RAINING
				if w.RainLevel < 1 {
					w.RainLevel = 1
				}
			case 3: // CHANGE_GAME_MODE
				if gm, ok := gameModeName(int(math.Round(float64(val)))); ok {
					w.GameMode = gm
				}
			case 7: // RAIN_LEVEL_CHANGE
				w.RainLevel = float32(val)
			case 8: // THUNDER_LEVEL_CHANGE
				w.ThunderLvl = float32(val)
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetTime:
		w.handleSetTime(p.Data)

	case proto.S2CPlaySetHeldSlot:
		var slot pk.VarInt
		if err := p.Scan(&slot); err == nil && slot >= 0 && slot <= 8 {
			w.Mu.Lock()
			w.HeldSlot = int(slot)
			w.Mu.Unlock()
		}

	case proto.S2CPlaySound:
		r := bytes.NewReader(p.Data)
		name, ok := readSoundHolder(r)
		if !ok || name == "" {
			return
		}
		var (
			source     pk.VarInt
			ix, iy, iz pk.Int
			vol, pitch pk.Float
		)
		if _, err := source.ReadFrom(r); err != nil {
			return
		}
		if _, err := ix.ReadFrom(r); err != nil {
			return
		}
		if _, err := iy.ReadFrom(r); err != nil {
			return
		}
		if _, err := iz.ReadFrom(r); err != nil {
			return
		}
		if _, err := vol.ReadFrom(r); err != nil {
			return
		}
		if _, err := pitch.ReadFrom(r); err != nil {
			return
		}
		w.Mu.Lock()
		w.recordSoundLocked(name, float64(ix)/8.0, float64(iy)/8.0, float64(iz)/8.0, float32(vol), float32(pitch))
		w.Mu.Unlock()

	case proto.S2CPlaySoundEntity:
		r := bytes.NewReader(p.Data)
		name, ok := readSoundHolder(r)
		if !ok || name == "" {
			return
		}
		var (
			source, entID pk.VarInt
			vol, pitch    pk.Float
		)
		if _, err := source.ReadFrom(r); err != nil {
			return
		}
		if _, err := entID.ReadFrom(r); err != nil {
			return
		}
		if _, err := vol.ReadFrom(r); err != nil {
			return
		}
		if _, err := pitch.ReadFrom(r); err != nil {
			return
		}
		w.Mu.Lock()
		sx, sy, sz := w.X, w.Y, w.Z
		if int32(entID) != w.EntityID {
			if e, ok := w.Entities[int32(entID)]; ok && e != nil {
				sx, sy, sz = e.X, e.Y, e.Z
			}
		}
		w.recordSoundLocked(name, sx, sy, sz, float32(vol), float32(pitch))
		w.Mu.Unlock()

	case proto.S2CPlayContainerSetSlot:
		var (
			winID   pk.VarInt
			stateID pk.VarInt
			slotIdx pk.Short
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
		slot, _, ok := readPlainNetworkSlot(r)
		if !ok {
			return
		}
		w.Mu.Lock()
		if winID == 0 {
			w.PlayerWindowStateID = int32(stateID)
			if w.OpenWindowID == 0 {
				w.WindowStateID = int32(stateID)
			}
		} else if w.OpenWindowID > 0 && int32(winID) == w.OpenWindowID {
			w.WindowStateID = int32(stateID)
		}
		if winID == 0 && slotIdx >= 0 && int(slotIdx) < len(w.Inv) {
			w.Inv[slotIdx] = slot
		} else if winID == -2 {
			if idx := playerInvToWindowSlot(int(slotIdx)); idx >= 0 {
				w.Inv[idx] = slot
			}
		} else if int32(winID) == w.OpenWindowID && slotIdx >= 0 && int(slotIdx) < len(w.OpenSlots) {
			w.OpenSlots[slotIdx] = slot
			// Mirror trailing 36 player-inventory slots back into w.Inv[9..44] so w.Inv never goes stale while a container is open.
			if w.OpenSlotCount >= 36 {
				invBase := w.OpenSlotCount - 36
				if int(slotIdx) >= invBase && int(slotIdx) < invBase+36 {
					w.Inv[9+int(slotIdx)-invBase] = slot
				}
			}
		}
		w.Mu.Unlock()

	case proto.S2CPlaySetPlayerInventory:
		// MC 1.21.2+ / 26.4.1 ClientboundSetPlayerInventoryPacket (0x6F):
		// slot (VarInt, player Inventory index 0..40) + itemStack (count VarInt + [itemID VarInt + components])
		r := bytes.NewReader(p.Data)
		var slotIdx pk.VarInt
		if _, err := slotIdx.ReadFrom(r); err != nil {
			return
		}
		slot, _, ok := readPlainNetworkSlot(r)
		if !ok {
			return
		}
		if idx := playerInvToWindowSlot(int(slotIdx)); idx >= 0 {
			w.Mu.Lock()
			w.Inv[idx] = slot
			w.Mu.Unlock()
		}

	case proto.S2CPlayContainerSetContent:
		w.handleContainerSetContent(p.Data)

	case proto.S2CPlayContainerSetData:
		var (
			winID pk.VarInt
			prop  pk.Short
			val   pk.Short
		)
		if err := p.Scan(&winID, &prop, &val); err == nil {
			w.Mu.Lock()
			if int32(winID) == w.OpenWindowID {
				if w.OpenWindowProps == nil {
					w.OpenWindowProps = make(map[int16]int16)
				}
				w.OpenWindowProps[int16(prop)] = int16(val)
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayOpenScreen:
		var (
			winID   pk.VarInt
			winType pk.VarInt
		)
		if err := p.Scan(&winID, &winType); err == nil {
			w.Mu.Lock()
			w.OpenWindowID = int32(winID)
			w.OpenWindowType = int32(winType)
			w.OpenSlotCount = 0
			w.OpenSlots = make([]Slot, 90)
			w.OpenWindowProps = make(map[int16]int16)
			w.MerchantOffers = nil
			w.Mu.Unlock()
		}

	case proto.S2CPlayContainerClose:
		w.Mu.Lock()
		w.OpenWindowID = 0
		w.OpenWindowType = 0
		w.OpenSlotCount = 0
		w.OpenSlots = nil
		w.OpenWindowProps = nil
		w.MerchantOffers = nil
		w.Mu.Unlock()

	case proto.S2CPlayMerchantOffers:
		w.handleMerchantOffers(p.Data)

	case proto.S2CPlayCooldown:
		var (
			group pk.Identifier
			ticks pk.VarInt
		)
		if err := p.Scan(&group, &ticks); err == nil {
			key := strings.TrimPrefix(string(group), "minecraft:")
			w.Mu.Lock()
			if w.ItemCooldowns == nil {
				w.ItemCooldowns = make(map[string]time.Time)
			}
			if ticks <= 0 {
				delete(w.ItemCooldowns, key)
			} else {
				w.ItemCooldowns[key] = time.Now().Add(time.Duration(ticks) * 50 * time.Millisecond)
				if key == "shield" {
					// Axe shield-disable immediately cancels blocking; drop ReflexShieldUp so physics
					// doesn't stay stuck in 0.2x shield-walk slowness!
					w.ReflexShieldUp = false
				}
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetActionBarText, proto.S2CPlaySetTitleText:
		if text, err := proto.ReadNBTText(bytes.NewReader(p.Data)); err == nil && strings.TrimSpace(text) != "" {
			w.Mu.Lock()
			w.LastOverlayMsg = strings.TrimSpace(text)
			w.LastOverlayAt = time.Now()
			w.Mu.Unlock()
		}

	case proto.S2CPlayAddEntityMotion:
		// MC 26.4.1 ClientboundAddEntityMotionPacket: id (VarInt) + impulse (LpVec3).
		r := bytes.NewReader(p.Data)
		var eid pk.VarInt
		if _, err := eid.ReadFrom(r); err == nil {
			if dx, dy, dz, ok := decodeLpVec3(r); ok {
				w.Mu.Lock()
				if w.EntityID != 0 && int32(eid) == w.EntityID {
					w.VX += dx
					w.VY += dy
					w.VZ += dz
				}
				w.Mu.Unlock()
			}
		}

	case proto.S2CPlayMoveVehicle:
		var (
			vx, vy, vz pk.Double
			vyaw, vpit pk.Float
		)
		if err := p.Scan(&vx, &vy, &vz, &vyaw, &vpit); err == nil {
			w.Mu.Lock()
			w.X, w.Y, w.Z = float64(vx), float64(vy), float64(vz)
			w.Yaw, w.Pitch = float32(vyaw), float32(vpit)
			w.LastTeleportAt = time.Now()
			w.Mu.Unlock()
		}

	case proto.S2CPlayInitializeBorder:
		var (
			cx, cz, oldDia, newDia pk.Double
		)
		if err := p.Scan(&cx, &cz, &oldDia, &newDia); err == nil {
			w.Mu.Lock()
			w.BorderCenterX = float64(cx)
			w.BorderCenterZ = float64(cz)
			w.BorderRadius = float64(newDia) / 2.0
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetBorderCenter:
		var cx, cz pk.Double
		if err := p.Scan(&cx, &cz); err == nil {
			w.Mu.Lock()
			w.BorderCenterX = float64(cx)
			w.BorderCenterZ = float64(cz)
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetBorderSize:
		var dia pk.Double
		if err := p.Scan(&dia); err == nil {
			w.Mu.Lock()
			w.BorderRadius = float64(dia) / 2.0
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetBorderLerpSize:
		var oldDia, newDia pk.Double
		if err := p.Scan(&oldDia, &newDia); err == nil {
			w.Mu.Lock()
			w.BorderRadius = float64(newDia) / 2.0
			w.Mu.Unlock()
		}

	case proto.S2CPlayBossEvent:
		w.handleBossEvent(p.Data)

	case proto.S2CPlayUpdateMobEffect:
		var (
			eid  pk.VarInt
			eff  pk.VarInt
			amp  pk.VarInt
			dur  pk.VarInt
			flag pk.Byte
		)
		if err := p.Scan(&eid, &eff, &amp, &dur, &flag); err == nil {
			w.Mu.Lock()
			if int32(eid) == w.EntityID && w.EntityID != 0 {
				if w.Effects == nil {
					w.Effects = make(map[int32]int32)
				}
				w.Effects[int32(eff)] = int32(amp) + 1
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayRemoveMobEffect:
		var (
			eid pk.VarInt
			eff pk.VarInt
		)
		if err := p.Scan(&eid, &eff); err == nil {
			w.Mu.Lock()
			if int32(eid) == w.EntityID && w.EntityID != 0 {
				delete(w.Effects, int32(eff))
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetExperience:
		var (
			bar   pk.Float
			lvl   pk.VarInt
			total pk.VarInt
		)
		if err := p.Scan(&bar, &lvl, &total); err == nil {
			w.Mu.Lock()
			w.ExpProgress = float32(bar)
			w.ExpLevel = int32(lvl)
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetEntityData:
		w.handleSetEntityData(p.Data)

	case proto.S2CPlaySetEntityMotion:
		w.handleEntityMotion(p.Data)

	case proto.S2CPlaySetPassengers:
		w.handleSetPassengers(p.Data)

	case proto.S2CPlayDamageEvent:
		w.handleDamageEvent(p.Data)

	case proto.S2CPlayUpdateAttributes:
		w.handleUpdateAttributes(p.Data)

	case proto.S2CPlayPlayerRotation:
		var (
			yRot      pk.Float
			relativeY pk.Boolean
			xRot      pk.Float
			relativeX pk.Boolean
		)
		if err := p.Scan(&yRot, &relativeY, &xRot, &relativeX); err == nil {
			w.Mu.Lock()
			if bool(relativeY) {
				w.Yaw += float32(yRot)
			} else {
				w.Yaw = float32(yRot)
			}
			if bool(relativeX) {
				w.Pitch += float32(xRot)
			} else {
				w.Pitch = float32(xRot)
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlayEntityEvent:
		var (
			eid pk.Int
			ev  pk.Byte
		)
		if err := p.Scan(&eid, &ev); err == nil {
			w.Mu.Lock()
			if w.EntityID != 0 && int32(eid) == w.EntityID {
				switch ev {
				case 9: // USE_ITEM_COMPLETE
					w.UseItemCompleteSeq++
				case 35: // PROTECTED_FROM_DEATH (Totem of Undying pop)
					w.TotemPopSeq++
				}
			}
			w.Mu.Unlock()
		}

	case proto.S2CPlaySetDefaultSpawnPosition:
		var (
			dim        pk.String
			posLong    pk.Long
			yaw, pitch pk.Float
		)
		if err := p.Scan(&dim, &posLong, &yaw, &pitch); err == nil {
			sx, sy, sz := DecodeBlockPos(int64(posLong))
			w.Mu.Lock()
			w.DefaultSpawnDim = strings.TrimPrefix(string(dim), "minecraft:")
			w.DefaultSpawnPos = [3]int{sx, sy, sz}
			w.Mu.Unlock()
		}

	case proto.S2CPlayBlockEntityData:
		w.handleBlockEntityData(p.Data)
	}
}

func (w *World) handleUpdateAttributes(data []byte) {
	r := bytes.NewReader(data)
	var eid, count pk.VarInt
	if _, err := eid.ReadFrom(r); err != nil {
		return
	}
	w.Mu.RLock()
	selfID := w.EntityID
	w.Mu.RUnlock()
	if selfID == 0 || int32(eid) != selfID {
		return
	}
	if _, err := count.ReadFrom(r); err != nil || count < 0 || count > 128 {
		return
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for i := 0; i < int(count); i++ {
		var attrID pk.VarInt
		var base pk.Double
		var modCount pk.VarInt
		if _, err := attrID.ReadFrom(r); err != nil {
			return
		}
		if _, err := base.ReadFrom(r); err != nil {
			return
		}
		if _, err := modCount.ReadFrom(r); err != nil || modCount < 0 || modCount > 1024 {
			return
		}
		var addSum, multBaseSum float64
		multTotal := 1.0
		for j := 0; j < int(modCount); j++ {
			var modID pk.String
			var amt pk.Double
			var op pk.VarInt
			if _, err := modID.ReadFrom(r); err != nil {
				return
			}
			if _, err := amt.ReadFrom(r); err != nil {
				return
			}
			if _, err := op.ReadFrom(r); err != nil {
				return
			}
			switch int32(op) {
			case 0: // ADD_VALUE
				addSum += float64(amt)
			case 1: // ADD_MULTIPLIED_BASE
				multBaseSum += float64(amt)
			case 2: // ADD_MULTIPLIED_TOTAL
				multTotal *= 1.0 + float64(amt)
			}
		}
		v1 := float64(base) + addSum
		val := (v1 + v1*multBaseSum) * multTotal
		switch int32(attrID) {
		case proto.AttributeBlockInteractionRange:
			w.BlockInteractionRange = val
		case proto.AttributeEntityInteractionRange:
			w.EntityInteractionRange = val
		case proto.AttributeMovementSpeed:
			w.MovementSpeed = val
		case proto.AttributeSneakingSpeed:
			w.SneakingSpeed = val
		case proto.AttributeStepHeight:
			w.StepHeight = val
		case proto.AttributeWaterMovementEfficiency:
			w.WaterMovementEfficiency = val
		}
	}
}

func (w *World) handleSetPassengers(data []byte) {
	r := bytes.NewReader(data)
	var vehicleID, count pk.VarInt
	if _, err := vehicleID.ReadFrom(r); err != nil {
		return
	}
	if _, err := count.ReadFrom(r); err != nil || count < 0 || count > 64 {
		return
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	selfRiding := false
	for i := int32(0); i < int32(count); i++ {
		var pid pk.VarInt
		if _, err := pid.ReadFrom(r); err != nil {
			break
		}
		if w.EntityID != 0 && int32(pid) == w.EntityID {
			selfRiding = true
		}
	}
	if selfRiding {
		w.RidingID = int32(vehicleID)
	} else if w.RidingID == int32(vehicleID) {
		w.RidingID = 0
	}
}

func (w *World) handleDamageEvent(data []byte) {
	r := bytes.NewReader(data)
	var eid, srcType, srcCause, srcDirect pk.VarInt
	var hasPos pk.Boolean
	if _, err := eid.ReadFrom(r); err != nil {
		return
	}
	if _, err := srcType.ReadFrom(r); err != nil {
		return
	}
	if _, err := srcCause.ReadFrom(r); err != nil {
		return
	}
	if _, err := srcDirect.ReadFrom(r); err != nil {
		return
	}
	if _, err := hasPos.ReadFrom(r); err != nil {
		return
	}
	var srcPos *[3]float64
	if bool(hasPos) {
		var sx, sy, sz pk.Double
		if _, err := sx.ReadFrom(r); err == nil {
			if _, err := sy.ReadFrom(r); err == nil {
				if _, err := sz.ReadFrom(r); err == nil {
					p := [3]float64{float64(sx), float64(sy), float64(sz)}
					srcPos = &p
				}
			}
		}
	}
	w.Mu.Lock()
	if w.EntityID != 0 && int32(eid) == w.EntityID {
		w.LastDamageAt = time.Now()
		// Protocol encodes entity IDs as (id + 1), where 0 means absent.
		attacker := int32(0)
		if srcCause > 0 {
			attacker = int32(srcCause) - 1
		} else if srcDirect > 0 {
			attacker = int32(srcDirect) - 1
		}
		w.LastDamageAttackerID = attacker
		w.LastDamageSourcePos = srcPos
		if attacker != 0 && attacker != w.EntityID {
			if w.AggroUntil == nil {
				w.AggroUntil = make(map[int32]time.Time)
			}
			w.AggroUntil[attacker] = w.LastDamageAt.Add(60 * time.Second)
		}
	}
	w.Mu.Unlock()
}

// IsHostileEntityLocked reports whether entity e is currently hostile to the player:
// either inherently hostile (HostileNames / ender_dragon) or any non-player entity
// that damaged us within the last 60 seconds.
func (w *World) IsHostileEntityLocked(e *Entity, now time.Time) bool {
	if e == nil || e.ID == w.EntityID || e.TypeName == "player" || e.TypeName == "item" || e.TypeName == "experience_orb" {
		return false
	}
	if HostileNames[e.TypeName] || e.TypeName == "ender_dragon" {
		return true
	}
	if until, ok := w.AggroUntil[e.ID]; ok && now.Before(until) {
		return true
	}
	return false
}

func extractSignMessages(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	var lines []string
	for _, side := range []string{"front_text", "back_text"} {
		st, ok := m[side].(map[string]any)
		if !ok {
			continue
		}
		msgs, ok := st["messages"].([]any)
		if !ok {
			continue
		}
		for _, item := range msgs {
			var txt string
			switch x := item.(type) {
			case string:
				txt = x
				if strings.HasPrefix(txt, "{") || strings.HasPrefix(txt, "\"") {
					var parsed any
					if json.Unmarshal([]byte(txt), &parsed) == nil {
						switch p := parsed.(type) {
						case string:
							txt = p
						case map[string]any:
							if t, ok := p["text"].(string); ok {
								txt = t
							}
						}
					}
				}
			case map[string]any:
				if t, ok := x["text"].(string); ok {
					txt = t
				}
			}
			txt = strings.TrimSpace(txt)
			if txt != "" {
				lines = append(lines, txt)
			}
		}
		if len(lines) > 0 {
			break
		}
	}
	return strings.Join(lines, " / ")
}

func (w *World) handleBlockEntityData(data []byte) {
	r := bytes.NewReader(data)
	var posLong pk.Long
	var beType pk.VarInt
	if _, err := posLong.ReadFrom(r); err != nil {
		return
	}
	if _, err := beType.ReadFrom(r); err != nil {
		return
	}
	dec := nbt.NewDecoder(r)
	dec.NetworkFormat(true)
	var tag any
	if _, err := dec.Decode(&tag); err != nil {
		return
	}
	txt := extractSignMessages(tag)
	if txt == "" {
		return
	}
	bx, by, bz := DecodeBlockPos(int64(posLong))
	w.Mu.Lock()
	if w.SignTexts == nil {
		w.SignTexts = make(map[[3]int]string)
	}
	w.SignTexts[[3]int{bx, by, bz}] = txt
	w.Mu.Unlock()
}

// handleSetEntityData decodes MC 26.4.1 EntityDataSerializers:
//   - Self Entity (eid == w.EntityID): Air (idx 1, ser 1), Pose (idx 6, ser 21, SLEEPING=2), SleepingPos (idx 14, ser 15)
//   - Other living entities (villagers, players, etc.): Pose (idx 6, ser 21) & SleepingPos (idx 14, ser 15)
//   - Dropped ItemEntity: DATA_ITEM (idx 8, ser 7 = ITEM_STACK)
func (w *World) handleSetEntityData(data []byte) {
	r := bytes.NewReader(data)
	var eid pk.VarInt
	if _, err := eid.ReadFrom(r); err != nil {
		return
	}
	w.Mu.RLock()
	isSelf := w.EntityID != 0 && int32(eid) == w.EntityID
	e, ok := w.Entities[int32(eid)]
	isItem := ok && e != nil && e.TypeName == "item"
	isFrame := ok && e != nil && (e.TypeName == "item_frame" || e.TypeName == "glow_item_frame")
	hasEnt := ok && e != nil
	w.Mu.RUnlock()
	if !isSelf && !hasEnt {
		return
	}
	for {
		idx, err := r.ReadByte()
		if err != nil || idx == 0xFF {
			return
		}
		var ser pk.VarInt
		if _, err := ser.ReadFrom(r); err != nil {
			return
		}
		if isSelf && idx == 0 && ser == 0 { // Entity.DATA_SHARED_FLAGS_ID (bit 0 = ON_FIRE)
			flags, err := r.ReadByte()
			if err != nil {
				return
			}
			w.Mu.Lock()
			w.OnFire = (flags & 0x01) != 0
			w.Mu.Unlock()
			continue
		}
		if isSelf && idx == 1 && ser == 1 { // Entity.DATA_AIR_SUPPLY_ID (VarInt 0..300)
			var air pk.VarInt
			if _, err := air.ReadFrom(r); err != nil {
				return
			}
			w.Mu.Lock()
			w.Air = int32(air)
			w.Mu.Unlock()
			continue
		}
		if idx == 6 && ser == 20 { // Entity.DATA_POSE (MC 26.4.1 EntityDataSerializers.POSE = 20, SLEEPING = 2)
			var pose pk.VarInt
			if _, err := pose.ReadFrom(r); err != nil {
				return
			}
			sleeping := pose == 2
			w.Mu.Lock()
			if isSelf {
				w.Sleeping = sleeping
			}
			if ent, ok := w.Entities[int32(eid)]; ok && ent != nil {
				ent.Sleeping = sleeping
			}
			w.Mu.Unlock()
			continue
		}
		if idx == 14 && ser == 11 { // LivingEntity.DATA_SLEEPING_POS_ID (MC 26.4.1 OPTIONAL_BLOCK_POS = 11)
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				return
			}
			if bool(has) {
				var posVal pk.Long
				if _, err := posVal.ReadFrom(r); err != nil {
					return
				}
			}
			sleeping := bool(has)
			w.Mu.Lock()
			if isSelf {
				w.Sleeping = sleeping
			}
			if ent, ok := w.Entities[int32(eid)]; ok && ent != nil {
				ent.Sleeping = sleeping
			}
			w.Mu.Unlock()
			continue
		}
		if !isSelf && hasEnt && idx == 8 && ser == 0 { // LivingEntity.DATA_LIVING_ENTITY_FLAGS (bit 0 = using item / drawing bow)
			flags, err := r.ReadByte()
			if err != nil {
				return
			}
			w.Mu.Lock()
			if ent, ok := w.Entities[int32(eid)]; ok && ent != nil {
				ent.Aiming = (flags & 0x01) != 0
			}
			w.Mu.Unlock()
			continue
		}
		if !isSelf && hasEnt && idx == 16 && ser == 0 { // Blaze.DATA_FLAGS_ID (bit 0 = charged / on fire)
			flags, err := r.ReadByte()
			if err != nil {
				return
			}
			w.Mu.Lock()
			if ent, ok := w.Entities[int32(eid)]; ok && ent != nil && ent.TypeName == "blaze" {
				ent.Aiming = (flags & 0x01) != 0
			}
			w.Mu.Unlock()
			continue
		}
		if isFrame && idx == 8 && ser == 12 { // HangingEntity.DATA_DIRECTION (MC 26.4.1 DIRECTION = 12)
			var dir pk.VarInt
			if _, err := dir.ReadFrom(r); err != nil {
				return
			}
			var fyaw, fpitch float32
			switch int32(dir) {
			case 0:
				fpitch = 90
			case 1:
				fpitch = -90
			case 2:
				fyaw = 180
			case 3:
				fyaw = 0
			case 4:
				fyaw = 90
			case 5:
				fyaw = -90
			}
			w.Mu.Lock()
			if ent, ok := w.Entities[int32(eid)]; ok && ent != nil {
				ent.Yaw = fyaw
				ent.Pitch = fpitch
			}
			w.Mu.Unlock()
			continue
		}
		if (isItem && idx == 8 && ser == 7) || (isFrame && idx == 9 && ser == 7) { // DATA_ITEM + EntityDataSerializers.ITEM_STACK
			var count pk.VarInt
			if _, err := count.ReadFrom(r); err != nil {
				return
			}
			if count <= 0 {
				if isFrame {
					w.Mu.Lock()
					if ent, ok := w.Entities[int32(eid)]; ok && ent != nil {
						ent.ItemName = ""
					}
					w.Mu.Unlock()
				}
				return
			}
			var itemID pk.VarInt
			if _, err := itemID.ReadFrom(r); err != nil {
				return
			}
			name := proto.ItemNameByID(int32(itemID))
			if name != "" {
				w.Mu.Lock()
				if ent, ok := w.Entities[int32(eid)]; ok && ent != nil {
					ent.ItemName = name
				}
				w.Mu.Unlock()
			}
			return
		}
		// Skip preceding MC 26.4.1 EntityDataSerializers entries (verified against 26.4.1.jar registerSerializer order).
		switch ser {
		case 0, 8: // BYTE, BOOLEAN
			if _, err := r.ReadByte(); err != nil {
				return
			}
		case 1, 12, 14, 15, 19, 20,
			21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
			35, 36, 37, 38, 42, 43: // INT, DIRECTION, BLOCK_STATE, OPT_BLOCK_STATE, OPT_UNSIGNED_INT, POSE, variants, states, HUMANOID_ARM, DYE_COLOR
			var v pk.VarInt
			if _, err := v.ReadFrom(r); err != nil {
				return
			}
		case 13: // OPTIONAL_LIVING_ENTITY_REFERENCE (Bool + optional UUID)
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				return
			}
			if bool(has) {
				var u pk.UUID
				if _, err := u.ReadFrom(r); err != nil {
					return
				}
			}
		case 2: // LONG (VarLong)
			var v pk.VarLong
			if _, err := v.ReadFrom(r); err != nil {
				return
			}
		case 3: // FLOAT
			var v pk.Float
			if _, err := v.ReadFrom(r); err != nil {
				return
			}
		case 4: // STRING
			var v pk.String
			if _, err := v.ReadFrom(r); err != nil {
				return
			}
		case 5: // COMPONENT
			if _, err := proto.ReadNBTText(r); err != nil {
				return
			}
		case 6: // OPTIONAL_COMPONENT
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				return
			}
			if bool(has) {
				if _, err := proto.ReadNBTText(r); err != nil {
					return
				}
			}
		case 9, 39: // ROTATIONS (3 floats), VECTOR3 (3 floats)
			var skip [12]byte
			if _, err := io.ReadFull(r, skip[:]); err != nil {
				return
			}
		case 10: // BLOCK_POS (int64)
			var v pk.Long
			if _, err := v.ReadFrom(r); err != nil {
				return
			}
		case 11: // OPTIONAL_BLOCK_POS
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				return
			}
			if bool(has) {
				var v pk.Long
				if _, err := v.ReadFrom(r); err != nil {
					return
				}
			}
		case 16: // PARTICLE
			if !skipParticleOption(r) {
				return
			}
		case 17: // PARTICLES
			var cnt pk.VarInt
			if _, err := cnt.ReadFrom(r); err != nil || cnt < 0 || cnt > 64 {
				return
			}
			for i := 0; i < int(cnt); i++ {
				if !skipParticleOption(r) {
					return
				}
			}
		case 33: // OPTIONAL_GLOBAL_POS (Bool + optional (String dim, Long pos))
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				return
			}
			if bool(has) {
				var dim pk.String
				var pos pk.Long
				if _, err := dim.ReadFrom(r); err != nil {
					return
				}
				if _, err := pos.ReadFrom(r); err != nil {
					return
				}
			}
		case 34: // PAINTING_VARIANT (Holder: VarInt > 0 is registry ID; 0 is inline)
			var id pk.VarInt
			if _, err := id.ReadFrom(r); err != nil || id == 0 {
				return
			}
		case 18: // VILLAGER_DATA (3 VarInts)
			for i := 0; i < 3; i++ {
				var v pk.VarInt
				if _, err := v.ReadFrom(r); err != nil {
					return
				}
			}
		case 40: // QUATERNION (4 floats)
			var skip [16]byte
			if _, err := io.ReadFull(r, skip[:]); err != nil {
				return
			}
		default:
			return
		}
	}
}

func skipParticleOption(r *bytes.Reader) bool {
	var pid pk.VarInt
	if _, err := pid.ReadFrom(r); err != nil {
		return false
	}
	switch int32(pid) {
	case proto.ParticleTypeEntityEffect, proto.ParticleTypeTintedLeaves, proto.ParticleTypeFlash,
		proto.ParticleTypeGeyser, proto.ParticleTypeGeyserPlume: // ColorParticleOption / GeyserParticleOptions: Int32
		var c pk.Int
		_, err := c.ReadFrom(r)
		return err == nil
	case proto.ParticleTypeDragonBreath, proto.ParticleTypeSculkCharge,
		proto.ParticleTypeCurrentDown, proto.ParticleTypeBubbleColumnUp: // Power / SculkCharge / CurrentDown / BubbleColumnUp: Float32
		var f pk.Float
		_, err := f.ReadFrom(r)
		return err == nil
	case proto.ParticleTypeEffect, proto.ParticleTypeInstantEffect, proto.ParticleTypeDust,
		proto.ParticleTypeGeyserBase, proto.ParticleTypeGeyserPoof: // Spell / Dust / GeyserBase: Int32 + Float32
		var skip [8]byte
		_, err := io.ReadFull(r, skip[:])
		return err == nil
	case proto.ParticleTypeDustColorTransition: // Int32 + Int32 + Float32
		var skip [12]byte
		_, err := io.ReadFull(r, skip[:])
		return err == nil
	case proto.ParticleTypeBlock, proto.ParticleTypeBlockMarker, proto.ParticleTypeFallingDust,
		proto.ParticleTypeDustPillar, proto.ParticleTypeBlockCrumble, proto.ParticleTypeShriek: // BlockParticleOption / Shriek: VarInt
		var v pk.VarInt
		_, err := v.ReadFrom(r)
		return err == nil
	case proto.ParticleTypeItem, proto.ParticleTypeVibration, proto.ParticleTypeTrail: // complex options: bail safely
		return false
	default: // SimpleParticleType entries: 0 extra bytes
		return true
	}
}

// playerInvToWindowSlot maps MC Inventory index (used by S2CPlaySetPlayerInventory 0x6F)
// to player window 0 slot index (w.Inv[0..45]).
func playerInvToWindowSlot(invSlot int) int {
	switch {
	case invSlot >= 0 && invSlot <= 8:
		return 36 + invSlot // hotbar
	case invSlot >= 9 && invSlot <= 35:
		return invSlot // main inventory
	case invSlot == 36:
		return 8 // feet
	case invSlot == 37:
		return 7 // legs
	case invSlot == 38:
		return 6 // chest
	case invSlot == 39:
		return 5 // head
	case invSlot == 40:
		return 45 // offhand
	default:
		return -1
	}
}

func readNetworkNBT(r *bytes.Reader) error {
	dec := nbt.NewDecoder(r)
	dec.NetworkFormat(true)
	var tag any
	_, err := dec.Decode(&tag)
	return err
}

// skipMC2641DataComponent advances r past a single MC 26.4.1 (Protocol 779) DataComponent value
// (protocol IDs exported from official vanilla 26.4.1 registries.json).
// Returns true if the component payload was consumed exactly; false if the component format is
// complex/unknown so callers must stop advancing past this slot.
func skipMC2641DataComponent(r *bytes.Reader, compID int32, slot *Slot) bool {
	switch compID {
	case proto.DataComponentDamage:
		var dmg pk.VarInt
		if _, err := dmg.ReadFrom(r); err != nil {
			return false
		}
		slot.Damage = int32(dmg)
		return true

	case proto.DataComponentMaxStackSize, proto.DataComponentMaxDamage, proto.DataComponentRarity,
		proto.DataComponentRepairCost, proto.DataComponentEnchantable, proto.DataComponentAdditionalTradeCost,
		proto.DataComponentMapId, proto.DataComponentMapPostProcessing, proto.DataComponentOminousBottleAmplifier,
		proto.DataComponentBaseColor, proto.DataComponentCookingFuel:
		var v pk.VarInt
		_, err := v.ReadFrom(r)
		return err == nil

	case proto.DataComponentUnbreakable, proto.DataComponentCreativeSlotLock,
		proto.DataComponentGlider, proto.DataComponentWaxed:
		return true

	case proto.DataComponentEnchantmentGlintOverride:
		var b pk.Boolean
		_, err := b.ReadFrom(r)
		return err == nil

	case proto.DataComponentDyedColor, proto.DataComponentPotionDurationScale, proto.DataComponentCompostable:
		var v pk.Int
		_, err := v.ReadFrom(r)
		return err == nil

	case proto.DataComponentItemModel, proto.DataComponentTooltipStyle, proto.DataComponentNoteBlockSound:
		var s pk.String
		_, err := s.ReadFrom(r)
		return err == nil

	case proto.DataComponentCustomData, proto.DataComponentCustomName, proto.DataComponentItemName,
		proto.DataComponentIntangibleProjectile, proto.DataComponentEntityData,
		proto.DataComponentBucketEntityData, proto.DataComponentBlockEntityData:
		return readNetworkNBT(r) == nil

	case proto.DataComponentLore:
		var cnt pk.VarInt
		if _, err := cnt.ReadFrom(r); err != nil || cnt < 0 || cnt > 256 {
			return false
		}
		for i := 0; i < int(cnt); i++ {
			if err := readNetworkNBT(r); err != nil {
				return false
			}
		}
		return true

	case proto.DataComponentEnchantments, proto.DataComponentStoredEnchantments:
		var cnt pk.VarInt
		if _, err := cnt.ReadFrom(r); err != nil || cnt < 0 || cnt > 64 {
			return false
		}
		for i := 0; i < int(cnt); i++ {
			var eid, lvl pk.VarInt
			if _, err := eid.ReadFrom(r); err != nil {
				return false
			}
			if _, err := lvl.ReadFrom(r); err != nil {
				return false
			}
			slot.Enchanted = true
			if nm := proto.EnchantmentNameByID(int32(eid)); nm != "" && lvl > 0 {
				if slot.Enchants == nil {
					slot.Enchants = make(map[string]int, int(cnt))
				}
				slot.Enchants[nm] = int(lvl)
			}
		}
		return true

	case proto.DataComponentTooltipDisplay:
		var hide pk.Boolean
		if _, err := hide.ReadFrom(r); err != nil {
			return false
		}
		var cnt pk.VarInt
		if _, err := cnt.ReadFrom(r); err != nil || cnt < 0 || cnt > 128 {
			return false
		}
		for i := 0; i < int(cnt); i++ {
			var cid pk.VarInt
			if _, err := cid.ReadFrom(r); err != nil {
				return false
			}
		}
		return true

	case proto.DataComponentChargedProjectiles, proto.DataComponentBundleContents, proto.DataComponentContainer:
		var cnt pk.VarInt
		if _, err := cnt.ReadFrom(r); err != nil || cnt < 0 || cnt > 64 {
			return false
		}
		if compID == proto.DataComponentChargedProjectiles && cnt > 0 {
			slot.ChargedProjectile = true
		}
		for i := 0; i < int(cnt); i++ {
			if _, exact, ok := readPlainNetworkSlot(r); !ok || !exact {
				return false
			}
		}
		return true

	case proto.DataComponentTrim:
		var matID pk.VarInt
		if _, err := matID.ReadFrom(r); err != nil || matID < 0 {
			return false
		}
		if matID == 0 {
			var id pk.String
			if _, err := id.ReadFrom(r); err != nil {
				return false
			}
			if err := readNetworkNBT(r); err != nil {
				return false
			}
		}
		var patID pk.VarInt
		if _, err := patID.ReadFrom(r); err != nil || patID < 0 {
			return false
		}
		if patID == 0 {
			var id pk.String
			if _, err := id.ReadFrom(r); err != nil {
				return false
			}
			if err := readNetworkNBT(r); err != nil {
				return false
			}
			var decal pk.Boolean
			if _, err := decal.ReadFrom(r); err != nil {
				return false
			}
		}
		return true

	case proto.DataComponentPotionContents:
		var hasPot pk.Boolean
		if _, err := hasPot.ReadFrom(r); err != nil {
			return false
		}
		if hasPot {
			var pid pk.VarInt
			if _, err := pid.ReadFrom(r); err != nil {
				return false
			}
			if nm := proto.PotionNameByID(int32(pid)); nm != "" {
				slot.Potion = nm
			}
		}
		var hasCol pk.Boolean
		if _, err := hasCol.ReadFrom(r); err != nil {
			return false
		}
		if hasCol {
			var col pk.Int
			if _, err := col.ReadFrom(r); err != nil {
				return false
			}
		}
		var effCnt pk.VarInt
		if _, err := effCnt.ReadFrom(r); err != nil || effCnt != 0 {
			return false
		}
		var hasName pk.Boolean
		if _, err := hasName.ReadFrom(r); err != nil {
			return false
		}
		if hasName {
			var nm pk.String
			if _, err := nm.ReadFrom(r); err != nil {
				return false
			}
		}
		return true

	case proto.DataComponentFireworks:
		var flightDur, expCnt pk.VarInt
		if _, err := flightDur.ReadFrom(r); err != nil {
			return false
		}
		if _, err := expCnt.ReadFrom(r); err != nil || expCnt < 0 || expCnt > 64 {
			return false
		}
		if expCnt > 0 {
			slot.HasFireworkStar = true
		}
		for i := 0; i < int(expCnt); i++ {
			var shape, colCnt, fadeCnt pk.VarInt
			if _, err := shape.ReadFrom(r); err != nil {
				return false
			}
			if _, err := colCnt.ReadFrom(r); err != nil || colCnt < 0 || colCnt > 64 {
				return false
			}
			for j := 0; j < int(colCnt); j++ {
				var c pk.Int
				if _, err := c.ReadFrom(r); err != nil {
					return false
				}
			}
			if _, err := fadeCnt.ReadFrom(r); err != nil || fadeCnt < 0 || fadeCnt > 64 {
				return false
			}
			for j := 0; j < int(fadeCnt); j++ {
				var c pk.Int
				if _, err := c.ReadFrom(r); err != nil {
					return false
				}
			}
			var trail, twinkle pk.Boolean
			if _, err := trail.ReadFrom(r); err != nil {
				return false
			}
			if _, err := twinkle.ReadFrom(r); err != nil {
				return false
			}
		}
		return true

	default:
		return false
	}
}

// readPlainNetworkSlot decodes a single MC 26.4.1 network ItemStack, including common survival
// DataComponents (damage, enchantments, repair_cost, custom_name, lore, etc.).
// When an unknown/complex component is encountered, it returns the decoded itemID/count along
// with exact=false so callers stop advancing past unknown component bytes.
func readPlainNetworkSlot(r *bytes.Reader) (slot Slot, exact bool, ok bool) {
	var count pk.VarInt
	if _, err := count.ReadFrom(r); err != nil {
		return Slot{}, false, false
	}
	if count <= 0 {
		return Slot{}, true, true
	}
	var itemID, addCount, remCount pk.VarInt
	if _, err := itemID.ReadFrom(r); err != nil {
		return Slot{}, false, false
	}
	slot = Slot{
		ItemID: int32(itemID),
		Name:   proto.ItemNameByID(int32(itemID)),
		Count:  int32(count),
	}
	if _, err := addCount.ReadFrom(r); err != nil {
		return slot, false, true
	}
	if _, err := remCount.ReadFrom(r); err != nil {
		return slot, false, true
	}
	if addCount > 0 || remCount > 0 {
		slot.HasComps = true
	}
	for i := int32(0); i < int32(addCount); i++ {
		var compID pk.VarInt
		if _, err := compID.ReadFrom(r); err != nil {
			return slot, false, true
		}
		if !skipMC2641DataComponent(r, int32(compID), &slot) {
			return slot, false, true
		}
	}
	for i := int32(0); i < int32(remCount); i++ {
		var compID pk.VarInt
		if _, err := compID.ReadFrom(r); err != nil {
			return slot, false, true
		}
	}
	return slot, true, true
}

// handleContainerSetContent captures WindowStateID and decodes container slots from
// S2CPlayContainerSetContent (winID VarInt + stateID VarInt + slotCount VarInt + Slot[]).
func (w *World) handleContainerSetContent(data []byte) {
	r := bytes.NewReader(data)
	var winID, stateID, slotCount pk.VarInt
	if _, err := winID.ReadFrom(r); err != nil {
		return
	}
	if _, err := stateID.ReadFrom(r); err != nil {
		return
	}
	hasCount := false
	if _, err := slotCount.ReadFrom(r); err == nil && slotCount >= 0 && slotCount <= 256 {
		hasCount = true
	}

	var decoded []Slot
	if hasCount {
		decoded = make([]Slot, 0, int(slotCount))
		for i := 0; i < int(slotCount); i++ {
			sl, exact, ok := readPlainNetworkSlot(r)
			if !ok {
				break
			}
			decoded = append(decoded, sl)
			if !exact {
				break
			}
		}
	}

	w.Mu.Lock()
	if int32(winID) == 0 {
		w.PlayerWindowStateID = int32(stateID)
		if w.OpenWindowID == 0 {
			w.WindowStateID = int32(stateID)
		}
	} else if int32(winID) == w.OpenWindowID {
		w.WindowStateID = int32(stateID)
	}
	if int32(winID) == 0 && len(decoded) > 0 {
		for i := 0; i < len(decoded) && i < len(w.Inv); i++ {
			w.Inv[i] = decoded[i]
		}
		w.InvSynced = true
	} else if int32(winID) != 0 && int32(winID) == w.OpenWindowID {
		if hasCount {
			w.OpenSlotCount = int(slotCount)
			if len(w.OpenSlots) < int(slotCount) {
				w.OpenSlots = make([]Slot, int(slotCount))
			}
		}
		for i := 0; i < len(decoded) && i < len(w.OpenSlots); i++ {
			w.OpenSlots[i] = decoded[i]
		}
		// Mirror trailing 36 player-inventory slots from open container window into w.Inv[9..44].
		if hasCount && int(slotCount) >= 36 {
			invBase := int(slotCount) - 36
			for i := invBase; i < len(decoded) && i < invBase+36; i++ {
				w.Inv[9+(i-invBase)] = decoded[i]
			}
		}
	}
	w.Mu.Unlock()
}

// readMerchantItemCost decodes MC 26.4.1 ItemCost (itemID VarInt + count VarInt + predicateCount VarInt).
func readMerchantItemCost(r *bytes.Reader) (itemName string, count int, exact bool, ok bool) {
	var itemID, cnt, predCount pk.VarInt
	if _, err := itemID.ReadFrom(r); err != nil {
		return "", 0, false, false
	}
	if _, err := cnt.ReadFrom(r); err != nil {
		return "", 0, false, false
	}
	if _, err := predCount.ReadFrom(r); err != nil {
		return "", 0, false, false
	}
	name := proto.ItemNameByID(int32(itemID))
	if predCount > 0 {
		return name, int(cnt), false, true
	}
	return name, int(cnt), true, true
}

// handleMerchantOffers decodes S2CPlayMerchantOffers (0x36) into w.MerchantOffers.
func (w *World) handleMerchantOffers(data []byte) {
	r := bytes.NewReader(data)
	var winID, offerCount pk.VarInt
	if _, err := winID.ReadFrom(r); err != nil {
		return
	}
	if _, err := offerCount.ReadFrom(r); err != nil || offerCount < 0 || offerCount > 64 {
		return
	}
	offers := make([]MerchantOffer, 0, int(offerCount))
	for i := 0; i < int(offerCount); i++ {
		buyA, buyACnt, exactA, okA := readMerchantItemCost(r)
		if !okA || !exactA {
			break
		}
		sellSlot, exactSell, okSell := readPlainNetworkSlot(r)
		if !okSell {
			break
		}
		offer := MerchantOffer{
			Index:     i,
			BuyA:      buyA,
			BuyACount: buyACnt,
			Sell:      sellSlot.Name,
			SellCount: int(sellSlot.Count),
		}
		if !exactSell {
			// Still record this offer even if result has enchantments/components; stop advancing.
			offer.MaxUses = 12
			offers = append(offers, offer)
			break
		}
		var hasBuyB pk.Boolean
		if _, err := hasBuyB.ReadFrom(r); err != nil {
			break
		}
		if bool(hasBuyB) {
			buyB, buyBCnt, exactB, okB := readMerchantItemCost(r)
			if !okB || !exactB {
				break
			}
			offer.BuyB = buyB
			offer.BuyBCount = buyBCnt
		}
		var outOfStock pk.Boolean
		var uses, maxUses, xp, specialDiff, demand pk.Int
		var priceMul pk.Float
		if _, err := outOfStock.ReadFrom(r); err != nil {
			break
		}
		if _, err := uses.ReadFrom(r); err != nil {
			break
		}
		if _, err := maxUses.ReadFrom(r); err != nil {
			break
		}
		if _, err := xp.ReadFrom(r); err != nil {
			break
		}
		if _, err := specialDiff.ReadFrom(r); err != nil {
			break
		}
		if _, err := priceMul.ReadFrom(r); err != nil {
			break
		}
		if _, err := demand.ReadFrom(r); err != nil {
			break
		}
		offer.OutOfStock = bool(outOfStock)
		offer.Uses = int(uses)
		offer.MaxUses = int(maxUses)
		offer.SpecialPriceDiff = int(specialDiff)
		offers = append(offers, offer)
	}
	w.Mu.Lock()
	if int32(winID) == w.OpenWindowID {
		w.MerchantOffers = offers
	}
	w.Mu.Unlock()
}

// handleEntityMotion decodes ClientboundSetEntityMotionPacket (MC 26.4.1: entityID VarInt + LpVec3 velocity).
func (w *World) handleEntityMotion(data []byte) {
	r := bytes.NewReader(data)
	var eid pk.VarInt
	if _, err := eid.ReadFrom(r); err != nil {
		return
	}
	w.Mu.RLock()
	selfID := w.EntityID
	w.Mu.RUnlock()
	if int32(eid) != selfID || selfID == 0 {
		return
	}
	vx, vy, vz, ok := decodeLpVec3(r)
	if !ok {
		return
	}
	w.Mu.Lock()
	w.VX, w.VY, w.VZ = vx, vy, vz
	w.Mu.Unlock()
}

func decodeLpVec3(r *bytes.Reader) (float64, float64, float64, bool) {
	b0, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, false
	}
	if b0 == 0 {
		return 0, 0, 0, true
	}
	b1, err := r.ReadByte()
	if err != nil {
		return 0, 0, 0, false
	}
	var hi uint32
	if err := binary.Read(r, binary.BigEndian, &hi); err != nil {
		return 0, 0, 0, false
	}
	packed := uint64(b0) | (uint64(b1) << 8) | (uint64(hi) << 16)
	scale := int64(b0 & 3)
	if b0&4 != 0 {
		var extra pk.VarInt
		if _, err := extra.ReadFrom(r); err != nil {
			return 0, 0, 0, false
		}
		scale |= int64(extra) << 2
	}
	unpack := func(bits uint64) float64 {
		v := float64(bits&0x7FFF) / 32766.0
		return (v*2.0 - 1.0) * float64(scale)
	}
	return unpack(packed >> 3), unpack(packed >> 18), unpack(packed >> 33), true
}

func gameModeName(id int) (string, bool) {
	switch id {
	case 0:
		return "survival", true
	case 1:
		return "creative", true
	case 2:
		return "adventure", true
	case 3:
		return "spectator", true
	default:
		return "", false
	}
}

// parseCommonPlayerSpawnInfo decodes CommonPlayerSpawnInfo (MC 26.4.1):
// dimensionType(VarInt holder), dimension(Identifier String), gameType(VarInt EnumStreamCodec), ...
func parseCommonPlayerSpawnInfo(r *bytes.Reader) (dimension string, gameMode string, ok bool) {
	var dimType pk.VarInt
	if _, err := dimType.ReadFrom(r); err != nil {
		return "", "", false
	}
	var dim pk.String
	if _, err := dim.ReadFrom(r); err != nil {
		return "", "", false
	}
	var gmID pk.VarInt
	if _, err := gmID.ReadFrom(r); err != nil {
		return "", "", false
	}
	dimension = strings.TrimPrefix(string(dim), "minecraft:")
	if gm, valid := gameModeName(int(gmID)); valid {
		gameMode = gm
	}
	return dimension, gameMode, true
}

// handleLogin decodes ClientboundLoginPacket (MC 26.4.1) to update EntityID, Dimension, and GameMode.
func (w *World) handleLogin(data []byte) {
	r := bytes.NewReader(data)
	var playerID pk.Int
	if _, err := playerID.ReadFrom(r); err != nil {
		return
	}
	var hardcore pk.Boolean
	if _, err := hardcore.ReadFrom(r); err != nil {
		return
	}
	var levelCount pk.VarInt
	if _, err := levelCount.ReadFrom(r); err != nil || levelCount < 0 || levelCount > 1024 {
		return
	}
	for i := 0; i < int(levelCount); i++ {
		var lvl pk.String
		if _, err := lvl.ReadFrom(r); err != nil {
			return
		}
	}
	var maxPlayers, chunkRadius, simDist pk.VarInt
	if _, err := maxPlayers.ReadFrom(r); err != nil {
		return
	}
	if _, err := chunkRadius.ReadFrom(r); err != nil {
		return
	}
	if _, err := simDist.ReadFrom(r); err != nil {
		return
	}
	var reducedDebug, showDeath, limitedCraft pk.Boolean
	if _, err := reducedDebug.ReadFrom(r); err != nil {
		return
	}
	if _, err := showDeath.ReadFrom(r); err != nil {
		return
	}
	if _, err := limitedCraft.ReadFrom(r); err != nil {
		return
	}
	dim, gm, ok := parseCommonPlayerSpawnInfo(r)
	w.Mu.Lock()
	w.EntityID = int32(playerID)
	if ok {
		if dim != "" {
			w.Dimension = dim
		}
		if gm != "" {
			w.GameMode = gm
		}
	}
	w.Mu.Unlock()
}

// handleRespawn decodes ClientboundRespawnPacket (MC 26.4.1): CommonPlayerSpawnInfo + dataToKeep(Byte).
func (w *World) handleRespawn(data []byte) {
	r := bytes.NewReader(data)
	dim, gm, ok := parseCommonPlayerSpawnInfo(r)
	if !ok {
		return
	}
	w.Mu.Lock()
	dimChanged := dim != "" && dim != w.Dimension
	if dim != "" {
		w.Dimension = dim
	}
	if gm != "" {
		w.GameMode = gm
	}
	// Always reset transient container/action/combat state on respawn or dimension transit.
	w.OpenWindowID = 0
	w.OpenWindowType = 0
	w.OpenSlots = nil
	w.OpenWindowProps = nil
	w.PositionReady = false
	w.OnGround = false
	w.VX, w.VY, w.VZ = 0, 0, 0
	w.DigActive = false
	w.EatingUntilMs = 0
	w.UsingMainHand = false
	w.ReflexShieldUp = false
	w.AggroUntil = nil
	w.LastDamageAttackerID = 0
	w.LastDamageSourcePos = nil
	if dimChanged {
		w.Chunks = make(map[ChunkKey]*Chunk)
		w.Entities = make(map[int32]*Entity)
		w.SignTexts = make(map[[3]int]string)
		w.DirtySections = nil
		w.RainLevel = 0
		w.ThunderLvl = 0
		w.ChunksLoaded = 0
	}
	w.OnFire = false
	w.Sleeping = false
	w.RidingID = 0
	w.Air = 300
	w.Effects = make(map[int32]int32)
	w.Mu.Unlock()
}

// handlePlayerInfoUpdate decodes ClientboundPlayerInfoUpdatePacket (MC 26.4.1).
// Populates w.Players[uuid] = username and backfills Entity.PlayerName.
func (w *World) handlePlayerInfoUpdate(data []byte) {
	r := bytes.NewReader(data)
	actions, err := r.ReadByte()
	if err != nil {
		return
	}
	var count pk.VarInt
	if _, err := count.ReadFrom(r); err != nil || count < 0 || count > 10000 {
		return
	}
	type playerUpdate struct {
		id      uuid.UUID
		name    string
		skinURL string
	}
	var updates []playerUpdate

	for i := 0; i < int(count); i++ {
		var u pk.UUID
		if _, err := u.ReadFrom(r); err != nil {
			break
		}
		uid := uuid.UUID(u)

		// bit 0: ADD_PLAYER -> name(String), properties(List)
		if actions&0x01 != 0 {
			var name pk.String
			if _, err := name.ReadFrom(r); err != nil {
				break
			}
			upd := playerUpdate{id: uid, name: string(name)}
			var propCount pk.VarInt
			if _, err := propCount.ReadFrom(r); err != nil {
				break
			}
			ok := true
			for j := 0; j < int(propCount); j++ {
				var pn, pv pk.String
				var signed pk.Boolean
				if _, err := pn.ReadFrom(r); err != nil {
					ok = false
					break
				}
				if _, err := pv.ReadFrom(r); err != nil {
					ok = false
					break
				}
				if _, err := signed.ReadFrom(r); err != nil {
					ok = false
					break
				}
				if signed {
					var sig pk.String
					if _, err := sig.ReadFrom(r); err != nil {
						ok = false
						break
					}
				}
				if string(pn) == "textures" && pv != "" {
					if raw, err := base64.StdEncoding.DecodeString(string(pv)); err == nil {
						var td struct {
							Textures struct {
								Skin struct {
									URL string `json:"url"`
								} `json:"SKIN"`
							} `json:"textures"`
						}
						if json.Unmarshal(raw, &td) == nil && strings.HasPrefix(td.Textures.Skin.URL, "http") {
							upd.skinURL = strings.Replace(td.Textures.Skin.URL, "http://", "https://", 1)
						}
					}
				}
			}
			if upd.name != "" || upd.skinURL != "" {
				updates = append(updates, upd)
			}
			if !ok {
				break
			}
		}

		// bit 1: INITIALIZE_CHAT -> nullable RemoteChatSession$Data
		if actions&0x02 != 0 {
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				break
			}
			if has {
				var sid pk.UUID
				var exp pk.Long
				if _, err := sid.ReadFrom(r); err != nil {
					break
				}
				if _, err := exp.ReadFrom(r); err != nil {
					break
				}
				ok := true
				for k := 0; k < 2; k++ { // publicKey, keySignature
					var n pk.VarInt
					if _, err := n.ReadFrom(r); err != nil || n < 0 || int(n) > r.Len() {
						ok = false
						break
					}
					if _, err := r.Seek(int64(n), io.SeekCurrent); err != nil {
						ok = false
						break
					}
				}
				if !ok {
					break
				}
			}
		}

		// bit 2: UPDATE_GAME_MODE -> GameType(VarInt)
		if actions&0x04 != 0 {
			var gm pk.VarInt
			if _, err := gm.ReadFrom(r); err != nil {
				break
			}
		}

		// bit 3: UPDATE_LISTED -> Bool
		if actions&0x08 != 0 {
			var listed pk.Boolean
			if _, err := listed.ReadFrom(r); err != nil {
				break
			}
		}

		// bit 4: UPDATE_LATENCY -> VarInt
		if actions&0x10 != 0 {
			var lat pk.VarInt
			if _, err := lat.ReadFrom(r); err != nil {
				break
			}
		}

		// bit 5: UPDATE_DISPLAY_NAME -> nullable Component(NBT)
		if actions&0x20 != 0 {
			var has pk.Boolean
			if _, err := has.ReadFrom(r); err != nil {
				break
			}
			if has {
				if _, err := proto.ReadNBTText(r); err != nil {
					break
				}
			}
		}

		// bit 6: UPDATE_LIST_ORDER -> VarInt
		if actions&0x40 != 0 {
			var order pk.VarInt
			if _, err := order.ReadFrom(r); err != nil {
				break
			}
		}

		// bit 7: UPDATE_HAT -> Bool
		if actions&0x80 != 0 {
			var hat pk.Boolean
			if _, err := hat.ReadFrom(r); err != nil {
				break
			}
		}
	}

	if len(updates) == 0 {
		return
	}
	w.Mu.Lock()
	for _, u := range updates {
		if u.name != "" {
			w.Players[u.id] = u.name
		}
		if u.skinURL != "" {
			w.PlayerSkins[u.id] = u.skinURL
		}
	}
	for _, e := range w.Entities {
		if e.PlayerName == "" {
			if name, ok := w.Players[e.UUID]; ok {
				e.PlayerName = name
			}
		}
	}
	w.Mu.Unlock()
}

func (w *World) SkinURLByPlayerName(name string) string {
	if name == "" {
		return ""
	}
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	for uid, pName := range w.Players {
		if strings.EqualFold(pName, name) {
			return w.PlayerSkins[uid]
		}
	}
	return ""
}

func (w *World) SyncDayTime(dayTick int64) {
	if dayTick < 0 {
		return
	}
	t := dayTick % 24000
	w.Mu.Lock()
	w.DayTime = t
	w.Mu.Unlock()
}

// handleMoveEntity decodes ClientboundMoveEntityPacket$Pos and $PosRot (MC 26.4.1):
// entityId(VarInt), properties(VarInt: bit0=onGround, >>1=stepCount), VecDelta, [yRot(Byte), xRot(Byte)].
func (w *World) handleMoveEntity(data []byte, hasRot bool) {
	r := bytes.NewReader(data)
	var id, props pk.VarInt
	if _, err := id.ReadFrom(r); err != nil {
		return
	}
	if _, err := props.ReadFrom(r); err != nil {
		return
	}
	stepCount := int(uint32(props) >> 1)

	var sumDX, sumDY, sumDZ int64
	if stepCount <= 0 {
		// VecDelta$Linear: xa(Short), ya(Short), za(Short)
		var xa, ya, za pk.Short
		if _, err := xa.ReadFrom(r); err != nil {
			return
		}
		if _, err := ya.ReadFrom(r); err != nil {
			return
		}
		if _, err := za.ReadFrom(r); err != nil {
			return
		}
		sumDX, sumDY, sumDZ = int64(xa), int64(ya), int64(za)
	} else {
		// VecDelta$Stepped: startImmediately(Bool), stepCount × (tickOffset VarInt, xa Short, ya Short, za Short)
		var startImm pk.Boolean
		if _, err := startImm.ReadFrom(r); err != nil {
			return
		}
		for i := 0; i < stepCount; i++ {
			var tickOff pk.VarInt
			var xa, ya, za pk.Short
			if _, err := tickOff.ReadFrom(r); err != nil {
				return
			}
			if _, err := xa.ReadFrom(r); err != nil {
				return
			}
			if _, err := ya.ReadFrom(r); err != nil {
				return
			}
			if _, err := za.ReadFrom(r); err != nil {
				return
			}
			sumDX += int64(xa)
			sumDY += int64(ya)
			sumDZ += int64(za)
		}
	}

	var yRot, xRot pk.Byte
	if hasRot {
		if _, err := yRot.ReadFrom(r); err != nil {
			return
		}
		if _, err := xRot.ReadFrom(r); err != nil {
			return
		}
	}

	w.Mu.Lock()
	if e, ok := w.Entities[int32(id)]; ok {
		oldX, oldY, oldZ := e.X, e.Y, e.Z
		e.X += float64(sumDX) / 4096.0
		e.Y += float64(sumDY) / 4096.0
		e.Z += float64(sumDZ) / 4096.0
		updateEntityVelocityLocked(e, oldX, oldY, oldZ)
		if hasRot {
			e.Yaw = float32(yRot) * 360.0 / 256.0
			e.Pitch = float32(xRot) * 360.0 / 256.0
		}
	}
	w.Mu.Unlock()
}

// handleEntityPositionSync decodes ClientboundEntityPositionSyncPacket (MC 26.4.1):
// id(VarInt), position(PositionPath), yRot(Float), xRot(Float), yHeadRot(Float), onGround(Bool).
func (w *World) handleEntityPositionSync(data []byte) {
	r := bytes.NewReader(data)
	var id, pathType pk.VarInt
	if _, err := id.ReadFrom(r); err != nil {
		return
	}
	if _, err := pathType.ReadFrom(r); err != nil {
		return
	}
	var ex, ey, ez float64
	switch pathType {
	case 0: // PositionPath$Type.LINEAR -> Vec3 (3 doubles)
		var x, y, z pk.Double
		if _, err := x.ReadFrom(r); err != nil {
			return
		}
		if _, err := y.ReadFrom(r); err != nil {
			return
		}
		if _, err := z.ReadFrom(r); err != nil {
			return
		}
		ex, ey, ez = float64(x), float64(y), float64(z)
	case 1: // PositionPath$Type.STEPPED -> List<PositionStep(Vec3, tickOffset VarInt)>, startImmediately(Bool)
		var stepCount pk.VarInt
		if _, err := stepCount.ReadFrom(r); err != nil || stepCount <= 0 || stepCount > 1024 {
			return
		}
		for i := 0; i < int(stepCount); i++ {
			var x, y, z pk.Double
			var tickOff pk.VarInt
			if _, err := x.ReadFrom(r); err != nil {
				return
			}
			if _, err := y.ReadFrom(r); err != nil {
				return
			}
			if _, err := z.ReadFrom(r); err != nil {
				return
			}
			if _, err := tickOff.ReadFrom(r); err != nil {
				return
			}
			ex, ey, ez = float64(x), float64(y), float64(z)
		}
		var startImm pk.Boolean
		if _, err := startImm.ReadFrom(r); err != nil {
			return
		}
	default:
		return
	}

	var yRot, xRot, yHeadRot pk.Float
	var onGround pk.Boolean
	if _, err := yRot.ReadFrom(r); err != nil {
		return
	}
	if _, err := xRot.ReadFrom(r); err != nil {
		return
	}
	_, _ = yHeadRot.ReadFrom(r)
	_, _ = onGround.ReadFrom(r)

	w.Mu.Lock()
	if e, ok := w.Entities[int32(id)]; ok {
		e.X, e.Y, e.Z = ex, ey, ez
		e.Yaw = float32(yRot)
		e.Pitch = float32(xRot)
	}
	w.Mu.Unlock()
}

// handleSetTime decodes ClientboundSetTimePacket (MC 26.4.1):
// gameTime(Long), clockUpdates(Map<WorldClock(VarInt holder), ClockNetworkState(totalTicks VarLong, partialTick Float, rate Float)>).
func (w *World) handleSetTime(data []byte) {
	r := bytes.NewReader(data)
	var gameTime pk.Long
	if _, err := gameTime.ReadFrom(r); err != nil {
		return
	}
	var dayTime int64
	foundClock := false
	var clockCount pk.VarInt
	if _, err := clockCount.ReadFrom(r); err == nil && clockCount > 0 && clockCount < 64 {
		for i := 0; i < int(clockCount); i++ {
			var clockID pk.VarInt
			var totalTicks pk.VarLong
			var partialTick, rate pk.Float
			if _, err := clockID.ReadFrom(r); err != nil {
				break
			}
			if _, err := totalTicks.ReadFrom(r); err != nil {
				break
			}
			if _, err := partialTick.ReadFrom(r); err != nil {
				break
			}
			if _, err := rate.ReadFrom(r); err != nil {
				break
			}
			if !foundClock || clockID == 0 {
				t := int64(totalTicks) % 24000
				if t < 0 {
					t += 24000
				}
				dayTime = t
				foundClock = true
			}
		}
	}
	w.Mu.Lock()
	prevGT := w.GameTime
	newGT := int64(gameTime)
	w.GameTime = newGT
	if foundClock {
		w.DayTime = dayTime
	} else if prevGT > 0 && newGT >= prevGT && newGT-prevGT < 1200 {
		w.DayTime = (w.DayTime + (newGT - prevGT)) % 24000
	} else if prevGT == 0 && w.DayTime == 0 {
		t := newGT % 24000
		if t < 0 {
			t += 24000
		}
		w.DayTime = t
	}
	w.Mu.Unlock()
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

// stripNestedCompounds keeps only depth-1 fields of an SNBT `{...}` compound,
// replacing any nested `{...}` or `[...]` with `{}`/`[]` so top-level regexes
// never match inner items (e.g. inside shulker boxes or bundles).
func stripNestedCompounds(obj string) string {
	var b strings.Builder
	b.Grow(len(obj))
	depth := 0
	inStr := false
	for i := 0; i < len(obj); i++ {
		c := obj[i]
		if c == '"' && (i == 0 || obj[i-1] != '\\') {
			inStr = !inStr
			if depth <= 1 {
				b.WriteByte(c)
			}
			continue
		}
		if inStr {
			if depth <= 1 {
				b.WriteByte(c)
			}
			continue
		}
		if c == '{' || c == '[' {
			depth++
			if depth <= 1 {
				b.WriteByte(c)
			}
		} else if c == '}' || c == ']' {
			if depth <= 1 {
				b.WriteByte(c)
			}
			if depth > 0 {
				depth--
			}
		} else if depth <= 1 {
			b.WriteByte(c)
		}
	}
	return b.String()
}

var (
	reSNBTDamage             = regexp.MustCompile(`"minecraft:damage"\s*:\s*(\d+)`)
	reSNBTFireworkExplosions = regexp.MustCompile(`explosions\s*:\s*\[\s*\{`)
	reSNBTChargedProjectiles = regexp.MustCompile(`"minecraft:charged_projectiles"\s*:\s*\[\s*\{`)
)

func parseSNBTDamage(obj string) int32 {
	if m := reSNBTDamage.FindStringSubmatch(obj); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return int32(n)
		}
	}
	return 0
}

// ItemMaxDamage returns exact vanilla MC 26.4.1 max durability from generated ItemRuntimeProps.
func ItemMaxDamage(name string) int32 {
	n := strings.TrimPrefix(strings.ToLower(name), "minecraft:")
	if p, ok := proto.ItemProps(n); ok {
		return p.MaxDamage
	}
	return 0
}

func (w *World) IsInvSynced() bool {
	w.Mu.RLock()
	ok := w.InvSynced
	w.Mu.RUnlock()
	return ok
}

// SyncInventoryFromSNBT updates player main/hotbar inventory slots from RCON `data get entity <user> Inventory`.
// Preserves armor (5..8) and offhand (45) slots populated by SyncEquipmentFromSNBT (MC 26.4.1 stores them in `equipment`).
func (w *World) SyncInventoryFromSNBT(snbt string) {
	if snbt == "" {
		return
	}
	w.Mu.Lock()
	var next [46]Slot
	next[5], next[6], next[7], next[8], next[45] = w.Inv[5], w.Inv[6], w.Inv[7], w.Inv[8], w.Inv[45]
	for _, obj := range splitTopLevelSNBT(snbt) {
		top := stripNestedCompounds(obj)
		ms := reSNBTSlot.FindStringSubmatch(top)
		mc := reSNBTCount.FindStringSubmatch(top)
		mi := reSNBTID.FindStringSubmatch(top)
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
		comps := extractOwnSNBTComponents(obj)
		ench := parseSNBTEnchants(comps)
		next[winSlot] = Slot{
			Name:              name,
			Count:             int32(cnt),
			Damage:            parseSNBTDamage(comps),
			Enchanted:         len(ench) > 0 || strings.Contains(comps, `"minecraft:enchantments"`),
			HasComps:          comps != "" || strings.Contains(top, "components:"),
			Enchants:          ench,
			Potion:            parseSNBTPotion(comps),
			HasFireworkStar:   strings.Contains(comps, `"minecraft:fireworks"`) && reSNBTFireworkExplosions.MatchString(comps),
			ChargedProjectile: reSNBTChargedProjectiles.MatchString(top),
		}
	}
	w.Inv = next
	w.InvSynced = true
	w.Mu.Unlock()
}

// extractOwnSNBTComponents returns the item's direct `components:{...}` compound with
// nested sub-item containers (`minecraft:container`, `minecraft:bundle_contents`,
// `minecraft:charged_projectiles`, `minecraft:custom_data`) redacted so inner items
// never leak enchants, damage, or potion effects onto the outer container slot.
func extractOwnSNBTComponents(obj string) string {
	comp := findTopLevelSNBTKeyCompound(obj, "components")
	if comp == "" {
		return ""
	}
	// Strip known nested-item / arbitrary-data component entries at depth 1 of components:{...}.
	var out strings.Builder
	out.Grow(len(comp))
	depth := 0
	inStr := false
	skipUntilDepth := -1
	for i := 0; i < len(comp); i++ {
		c := comp[i]
		if c == '"' && (i == 0 || comp[i-1] != '\\') {
			if skipUntilDepth < 0 && depth == 1 && !inStr {
				rest := comp[i:]
				for _, nestedKey := range []string{
					`"minecraft:container":`,
					`"minecraft:bundle_contents":`,
					`"minecraft:charged_projectiles":`,
					`"minecraft:custom_data":`,
				} {
					if strings.HasPrefix(rest, nestedKey) {
						skipUntilDepth = depth
						break
					}
				}
			}
			inStr = !inStr
			if skipUntilDepth < 0 {
				out.WriteByte(c)
			}
			continue
		}
		if inStr {
			if skipUntilDepth < 0 {
				out.WriteByte(c)
			}
			continue
		}
		if c == '{' || c == '[' {
			depth++
			if skipUntilDepth < 0 {
				out.WriteByte(c)
			}
			continue
		}
		if c == '}' || c == ']' {
			if skipUntilDepth >= 0 && depth == skipUntilDepth {
				skipUntilDepth = -1
			}
			depth--
			if skipUntilDepth < 0 {
				out.WriteByte(c)
			}
			continue
		}
		if skipUntilDepth >= 0 && depth == skipUntilDepth && c == ',' {
			skipUntilDepth = -1
			continue
		}
		if skipUntilDepth < 0 {
			out.WriteByte(c)
		}
	}
	return out.String()
}

// findTopLevelSNBTKeyCompound locates a direct top-level key `<key>:{...}` inside an SNBT
// compound string (tracking brace/bracket nesting and quoted strings) and returns the balanced `{...}` value.
func findTopLevelSNBTKeyCompound(snbt, key string) string {
	start := strings.IndexByte(snbt, '{')
	if start < 0 {
		return ""
	}
	needle := key + ":"
	quotedNeedle := `"` + key + `":`
	depth := 0
	inStr := false
	for i := start; i < len(snbt); i++ {
		c := snbt[i]
		if c == '"' && (i == 0 || snbt[i-1] != '\\') {
			if depth == 1 && !inStr && strings.HasPrefix(snbt[i:], quotedNeedle) {
				if val := extractBalancedCompound(snbt[i+len(quotedNeedle):]); val != "" {
					return val
				}
			}
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' || c == '[' {
			depth++
			continue
		}
		if c == '}' || c == ']' {
			depth--
			if depth == 0 {
				break
			}
			continue
		}
		if depth == 1 && strings.HasPrefix(snbt[i:], needle) {
			prev := byte(',')
			if i > start {
				prev = snbt[i-1]
			}
			if prev == '{' || prev == ',' || prev == ' ' || prev == '\t' || prev == '\n' {
				if val := extractBalancedCompound(snbt[i+len(needle):]); val != "" {
					return val
				}
			}
		}
	}
	return ""
}

func extractBalancedCompound(s string) string {
	s = strings.TrimLeft(s, " \t\n\r")
	if len(s) == 0 || s[0] != '{' {
		return ""
	}
	depth := 0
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
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return s[:i+1]
			}
		}
	}
	return ""
}

// SyncEquipmentFromSNBT updates worn armor (5..8) and offhand (45) from MC 26.4.1 `data get entity <user> equipment`.
func (w *World) SyncEquipmentFromSNBT(snbt string) {
	if snbt == "" {
		return
	}
	if strings.IndexByte(snbt, '{') < 0 {
		return
	}
	slotMap := map[string]int{
		"head":    5,
		"chest":   6,
		"legs":    7,
		"feet":    8,
		"offhand": 45,
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for _, sIdx := range slotMap {
		w.Inv[sIdx] = Slot{}
	}
	for key, winSlot := range slotMap {
		obj := findTopLevelSNBTKeyCompound(snbt, key)
		if obj == "" {
			continue
		}
		top := stripNestedCompounds(obj)
		mi := reSNBTID.FindStringSubmatch(top)
		if len(mi) < 2 {
			continue
		}
		cnt := 1
		if mc := reSNBTCount.FindStringSubmatch(top); len(mc) >= 2 {
			cnt, _ = strconv.Atoi(mc[1])
		}
		comps := extractOwnSNBTComponents(obj)
		ench := parseSNBTEnchants(comps)
		w.Inv[winSlot] = Slot{
			Name:      mi[1],
			Count:     int32(cnt),
			Damage:    parseSNBTDamage(comps),
			Enchanted: len(ench) > 0 || strings.Contains(comps, `"minecraft:enchantments"`),
			HasComps:  comps != "" || strings.Contains(top, "components:"),
			Enchants:  ench,
			Potion:    parseSNBTPotion(comps),
		}
	}
}
