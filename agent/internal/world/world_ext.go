package world

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
	"github.com/minorcell/moo-mc/agent/internal/proto"
)

// DisplayHP matches Vanilla Minecraft's HUD heart rounding (Mth.ceil):
// returns 0 ONLY when dead (hp <= 0), and at least 1 for any living player (e.g. 0.2 HP -> 1).
func DisplayHP(hp float32) int {
	if hp <= 0 {
		return 0
	}
	return int(math.Ceil(float64(hp)))
}

// Weather returns "thunder", "rain", or "clear".
func (w *World) Weather() string {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	if w.ThunderLvl > 0.2 {
		return "thunder"
	}
	if w.RainLevel > 0.2 {
		return "rain"
	}
	return "clear"
}

// UnderRoof reports whether any solid block exists directly above the player's head within 32 blocks.
func (w *World) UnderRoof() bool {
	px, py, pz := w.Pos()
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	for dy := 2; dy <= 32; dy++ {
		name := w.GetBlockName(bx, by+dy, bz)
		if name != "" && !IsPassable(name) {
			return true
		}
	}
	return false
}

// DimName returns the normalized dimension name without "minecraft:" prefix.
func (w *World) DimName() string {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if dim == "" {
		return "overworld"
	}
	return dim
}

// IsChunkVisited reports whether chunk (cx, cz) has been visited in the current dimension.
func (w *World) IsChunkVisited(cx, cz int32) bool {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	if w.VisitedChunks == nil {
		return false
	}
	return w.VisitedChunks[dim][ChunkKey{X: cx, Z: cz}]
}

// VisitedChunkCount returns how many chunks have been visited in the current dimension.
func (w *World) VisitedChunkCount() int {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	return len(w.VisitedChunks[dim])
}

const visitedChunksMagic = "MVCK\x01"

// LoadVisitedChunks loads persisted visited chunks from compact binary disk storage (8 B/chunk)
// and transparently migrates + removes legacy visited_chunks.json on first boot.
func (w *World) LoadVisitedChunks(path string) {
	binPath := path
	if strings.HasSuffix(strings.ToLower(binPath), ".json") {
		binPath = strings.TrimSuffix(binPath, filepath.Ext(binPath)) + ".bin"
	}
	w.Mu.Lock()
	w.visitedPath = binPath
	if w.VisitedChunks == nil {
		w.VisitedChunks = make(map[string]map[ChunkKey]bool)
	}
	w.Mu.Unlock()

	if raw, err := os.ReadFile(binPath); err == nil && len(raw) >= 7 && string(raw[:5]) == visitedChunksMagic {
		off := 5
		dimCnt := int(binary.LittleEndian.Uint16(raw[off : off+2]))
		off += 2
		parsed := make(map[string][]ChunkKey, dimCnt)
		ok := true
		for i := 0; i < dimCnt; i++ {
			if off+2 > len(raw) {
				ok = false
				break
			}
			dLen := int(binary.LittleEndian.Uint16(raw[off : off+2]))
			off += 2
			if off+dLen+4 > len(raw) {
				ok = false
				break
			}
			dim := string(raw[off : off+dLen])
			off += dLen
			n := int(binary.LittleEndian.Uint32(raw[off : off+4]))
			off += 4
			if off+n*8 > len(raw) {
				ok = false
				break
			}
			cks := make([]ChunkKey, n)
			for j := 0; j < n; j++ {
				cx := int32(binary.LittleEndian.Uint32(raw[off : off+4]))
				cz := int32(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
				off += 8
				cks[j] = ChunkKey{X: cx, Z: cz}
			}
			parsed[dim] = cks
		}
		if ok {
			w.Mu.Lock()
			for dim, cks := range parsed {
				if w.VisitedChunks[dim] == nil {
					w.VisitedChunks[dim] = make(map[ChunkKey]bool, len(cks))
				}
				for _, ck := range cks {
					w.VisitedChunks[dim][ck] = true
				}
			}
			w.Mu.Unlock()
			return
		}
	}

	// Legacy one-time migration from visited_chunks.json -> visited_chunks.bin.
	legacyJSON := filepath.Join(filepath.Dir(binPath), "visited_chunks.json")
	raw, err := os.ReadFile(legacyJSON)
	if err != nil {
		return
	}
	var data map[string][][2]int32
	if err := json.Unmarshal(raw, &data); err != nil {
		return
	}
	w.Mu.Lock()
	for dim, coords := range data {
		if w.VisitedChunks[dim] == nil {
			w.VisitedChunks[dim] = make(map[ChunkKey]bool, len(coords))
		}
		for _, c := range coords {
			w.VisitedChunks[dim][ChunkKey{X: c[0], Z: c[1]}] = true
		}
	}
	w.visitedDirty = true
	w.Mu.Unlock()
	w.SaveVisitedChunks()
	_ = os.Remove(legacyJSON)
}

// SaveVisitedChunks persists visited chunks in compact binary format (8 bytes per chunk coordinate).
func (w *World) SaveVisitedChunks() {
	w.Mu.Lock()
	if !w.visitedDirty || w.visitedPath == "" {
		w.Mu.Unlock()
		return
	}
	path := w.visitedPath
	type dimSnap struct {
		dim string
		cks []ChunkKey
	}
	snaps := make([]dimSnap, 0, len(w.VisitedChunks))
	totalBytes := 7
	for dim, m := range w.VisitedChunks {
		arr := make([]ChunkKey, 0, len(m))
		for k := range m {
			arr = append(arr, k)
		}
		snaps = append(snaps, dimSnap{dim: dim, cks: arr})
		totalBytes += 2 + len(dim) + 4 + len(arr)*8
	}
	w.visitedDirty = false
	w.Mu.Unlock()

	sort.Slice(snaps, func(i, j int) bool { return snaps[i].dim < snaps[j].dim })
	buf := make([]byte, 0, totalBytes)
	buf = append(buf, visitedChunksMagic...)
	var tmp8 [8]byte
	binary.LittleEndian.PutUint16(tmp8[:2], uint16(len(snaps)))
	buf = append(buf, tmp8[:2]...)
	for _, ds := range snaps {
		binary.LittleEndian.PutUint16(tmp8[:2], uint16(len(ds.dim)))
		buf = append(buf, tmp8[:2]...)
		buf = append(buf, ds.dim...)
		binary.LittleEndian.PutUint32(tmp8[:4], uint32(len(ds.cks)))
		buf = append(buf, tmp8[:4]...)
		for _, ck := range ds.cks {
			binary.LittleEndian.PutUint32(tmp8[:4], uint32(ck.X))
			binary.LittleEndian.PutUint32(tmp8[4:8], uint32(ck.Z))
			buf = append(buf, tmp8[:8]...)
		}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	tmp := path + ".tmp"
	if os.WriteFile(tmp, buf, 0644) == nil {
		_ = os.Rename(tmp, path)
	}
}

// ToolMaxDurability returns vanilla max durability for tools/weapons/armor (0 if not damageable).
func ToolMaxDurability(name string) int32 {
	return ItemMaxDamage(name)
}

// RemainingDurability returns remaining uses for a damageable item, or -1 if not applicable.
func RemainingDurability(s Slot) int32 {
	maxDur := ToolMaxDurability(s.Name)
	if maxDur <= 0 {
		return -1
	}
	rem := maxDur - s.Damage
	if rem < 0 {
		return 0
	}
	return rem
}

// SlotQualityScore scores an item stack by its intrinsic quality so equip/hotbar ALWAYS
// pick the strongest enchanted/freshest item, while chest-put/drop ALWAYS offload the
// unenchanted/most-worn duplicates first.
func SlotQualityScore(s Slot) int {
	if s.Count <= 0 || s.Name == "" {
		return -1
	}
	score := 0
	for _, lvl := range s.Enchants {
		if lvl < 1 {
			lvl = 1
		}
		score += 1000 * lvl
	}
	if s.Enchanted && score == 0 {
		score = 500
	}
	if rem := RemainingDurability(s); rem >= 0 {
		score += int(rem)
	}
	return score
}

// IsNearlyBroken implements Baritone's itemSaver: returns true when a valuable/enchanted tool
// has <= 5 uses remaining so it won't be shattered accidentally.
func IsNearlyBroken(s Slot) bool {
	if s.Name == "" || s.Count <= 0 {
		return false
	}
	maxDur := ToolMaxDurability(s.Name)
	if maxDur <= 0 {
		return false
	}
	// Protect enchanted gear and diamond/netherite/iron tools when <= 5 uses left.
	if !s.Enchanted && !strings.HasPrefix(s.Name, "diamond_") && !strings.HasPrefix(s.Name, "netherite_") {
		return false
	}
	return (maxDur - s.Damage) <= 5
}

var (
	reSNBTEnchantEntry = regexp.MustCompile(`"minecraft:([a-z0-9_]+)"\s*:\s*(\d+)`)
	reSNBTPotionName   = regexp.MustCompile(`potion\s*:\s*"(?:minecraft:)?([a-z0-9_]+)"`)
	reSNBTEnchBlock    = regexp.MustCompile(`"minecraft:(?:stored_)?enchantments"\s*:\s*\{([^}]*)\}`)
)

func parseSNBTEnchants(obj string) map[string]int {
	matches := reSNBTEnchBlock.FindAllStringSubmatch(obj, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]int)
	for _, m := range matches {
		for _, em := range reSNBTEnchantEntry.FindAllStringSubmatch(m[1], -1) {
			if lvl, err := strconv.Atoi(em[2]); err == nil && lvl > 0 {
				out[em[1]] = lvl
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// IsItemOnCooldown reports whether an item (e.g. "shield", "ender_pearl") is currently on server cooldown.
// IsItemOnCooldownLocked reports whether itemName is on cooldown; caller must hold w.Mu (RLock or Lock).
func (w *World) IsItemOnCooldownLocked(itemName string, now time.Time) bool {
	key := strings.TrimPrefix(itemName, "minecraft:")
	until, ok := w.ItemCooldowns[key]
	return ok && now.Before(until)
}

func (w *World) IsItemOnCooldown(itemName string) bool {
	w.Mu.RLock()
	res := w.IsItemOnCooldownLocked(itemName, time.Now())
	w.Mu.RUnlock()
	return res
}

// InWorldBorder reports whether (x, z) is safely inside the active world border (with 2-block margin).
func (w *World) InWorldBorder(x, z float64) bool {
	w.Mu.RLock()
	cx, cz, r := w.BorderCenterX, w.BorderCenterZ, w.BorderRadius
	w.Mu.RUnlock()
	if r <= 0 {
		return true
	}
	lim := r - 2.0
	if lim < 1 {
		lim = r
	}
	return math.Abs(x-cx) <= lim && math.Abs(z-cz) <= lim
}

// BootEnchantLevel returns the level of an enchantment on worn boots (slot 8), e.g. "depth_strider", "soul_speed".
func (w *World) BootEnchantLevel(ench string) int {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	if w.Inv[8].Count <= 0 || w.Inv[8].Enchants == nil {
		return 0
	}
	return w.Inv[8].Enchants[ench]
}

// LeggingEnchantLevel returns the level of an enchantment on worn leggings (slot 7), e.g. "swift_sneak".
func (w *World) LeggingEnchantLevel(ench string) int {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	if w.Inv[7].Count <= 0 || w.Inv[7].Enchants == nil {
		return 0
	}
	return w.Inv[7].Enchants[ench]
}

// BossHealth returns the health ratio (0.0..1.0) of any active boss bar whose title matches keyword, or -1.
func (w *World) BossHealth(keyword string) float32 {
	kw := strings.ToLower(keyword)
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	for _, b := range w.BossBars {
		if kw == "" || strings.Contains(strings.ToLower(b.Title), kw) {
			return b.Health
		}
	}
	return -1
}

func (w *World) handleBossEvent(data []byte) {
	r := bytes.NewReader(data)
	var id pk.UUID
	var action pk.VarInt
	if _, err := id.ReadFrom(r); err != nil {
		return
	}
	if _, err := action.ReadFrom(r); err != nil {
		return
	}
	uid := uuid.UUID(id)
	switch action {
	case 0: // Add: title (NBT text component) + health (float)
		title, err := proto.ReadNBTText(r)
		if err != nil {
			return
		}
		var hp pk.Float
		if _, err := hp.ReadFrom(r); err != nil {
			hp = 1.0
		}
		w.Mu.Lock()
		if w.BossBars == nil {
			w.BossBars = make(map[uuid.UUID]BossBar)
		}
		w.BossBars[uid] = BossBar{Title: strings.TrimSpace(title), Health: float32(hp)}
		w.Mu.Unlock()
	case 1: // Remove
		w.Mu.Lock()
		delete(w.BossBars, uid)
		w.Mu.Unlock()
	case 2: // Update Health
		var hp pk.Float
		if _, err := hp.ReadFrom(r); err == nil {
			w.Mu.Lock()
			if b, ok := w.BossBars[uid]; ok {
				b.Health = float32(hp)
				w.BossBars[uid] = b
			}
			w.Mu.Unlock()
		}
	case 3: // Update Name
		if title, err := proto.ReadNBTText(r); err == nil {
			w.Mu.Lock()
			if b, ok := w.BossBars[uid]; ok {
				b.Title = strings.TrimSpace(title)
				w.BossBars[uid] = b
			}
			w.Mu.Unlock()
		}
	}
}

// extractTextComponentPlain extracts readable ASCII/UTF-8 text from an anonymous NBT text component payload.
func extractTextComponentPlain(data []byte) string {
	// Fast safe scan: find printable string chunks inside NBT compound/string without crashing on binary tags.
	if len(data) < 3 {
		return ""
	}
	// Tag_String = 0x08: [0x08][u16 len][bytes]
	if data[0] == 0x08 && len(data) >= 3 {
		n := int(data[1])<<8 | int(data[2])
		if n > 0 && 3+n <= len(data) {
			return strings.TrimSpace(string(data[3 : 3+n]))
		}
	}
	// Search for "text" key inside NBT compound: [0x08][0x00 0x04]"text"[u16 len][bytes]
	needle := []byte{0x08, 0x00, 0x04, 't', 'e', 'x', 't'}
	if idx := bytes.Index(data, needle); idx >= 0 && idx+len(needle)+2 <= len(data) {
		off := idx + len(needle)
		n := int(data[off])<<8 | int(data[off+1])
		if n > 0 && off+2+n <= len(data) {
			return strings.TrimSpace(string(data[off+2 : off+2+n]))
		}
	}
	return ""
}

// ParseSNBTSlotDetail extracts a human-readable enchant/potion/durability detail string
// (e.g. "shield[mending:1,unbreaking:3]") from a single MC 26.4.1 SNBT item compound.
func ParseSNBTSlotDetail(name string, snbtObj string) string {
	ench := parseSNBTEnchants(snbtObj)
	pot := parseSNBTPotion(snbtObj)
	dmg := parseSNBTDamage(snbtObj)
	s := Slot{
		Name:      name,
		Count:     1,
		Damage:    dmg,
		Enchanted: len(ench) > 0,
		Enchants:  ench,
		Potion:    pot,
	}
	return FormatSlotDetail(s)
}

func parseSNBTPotion(obj string) string {
	idx := strings.Index(obj, `"minecraft:potion_contents"`)
	if idx < 0 {
		return ""
	}
	sub := obj[idx:]
	if len(sub) > 240 {
		sub = sub[:240]
	}
	if m := reSNBTPotionName.FindStringSubmatch(sub); len(m) >= 2 {
		return m[1]
	}
	return ""
}

// FormatSlotDetail formats a single non-trivial slot (enchanted gear/books, potions, damaged tools)
// into a compact string for LLM visibility, or "" for ordinary unenchanted items.
func FormatSlotDetail(s Slot) string {
	if s.Name == "" || s.Count <= 0 {
		return ""
	}
	maxDur := ToolMaxDurability(s.Name)
	hasEnch := len(s.Enchants) > 0
	hasPotion := s.Potion != ""
	isDamaged := maxDur > 0 && s.Damage > 0
	if !hasEnch && !hasPotion && !isDamaged {
		return ""
	}
	var meta []string
	if hasPotion {
		meta = append(meta, s.Potion)
	}
	if hasEnch {
		keys := make([]string, 0, len(s.Enchants))
		for k := range s.Enchants {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			meta = append(meta, fmt.Sprintf("%s:%d", k, s.Enchants[k]))
		}
	}
	if isDamaged {
		rem := maxDur - s.Damage
		if rem < 0 {
			rem = 0
		}
		meta = append(meta, fmt.Sprintf("dur:%d/%d", rem, maxDur))
	}
	base := s.Name + "[" + strings.Join(meta, ",") + "]"
	if s.Count > 1 {
		base += fmt.Sprintf("×%d", s.Count)
	}
	return base
}

// InvDetails returns compact detail strings for all enchanted gear, enchanted books, potions,
// and damaged tools across worn armor, offhand, and main inventory.
func (w *World) InvDetails() []string {
	w.Mu.RLock()
	defer w.Mu.RUnlock()
	counts := make(map[string]int)
	var order []string
	for i := 5; i <= 45; i++ {
		if d := FormatSlotDetail(w.Inv[i]); d != "" {
			if counts[d] == 0 {
				order = append(order, d)
			}
			counts[d]++
		}
	}
	out := make([]string, 0, len(order))
	for _, d := range order {
		if counts[d] > 1 {
			out = append(out, fmt.Sprintf("%s (×%d)", d, counts[d]))
		} else {
			out = append(out, d)
		}
	}
	return out
}
