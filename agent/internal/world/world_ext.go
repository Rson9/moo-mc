package world

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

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

// LoadVisitedChunks loads persisted visited chunks from disk and records the save path.
func (w *World) LoadVisitedChunks(path string) {
	w.Mu.Lock()
	w.visitedPath = path
	if w.VisitedChunks == nil {
		w.VisitedChunks = make(map[string]map[ChunkKey]bool)
	}
	w.Mu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var data map[string][][2]int32
	if err := json.Unmarshal(raw, &data); err != nil {
		return
	}
	w.Mu.Lock()
	defer w.Mu.Unlock()
	for dim, coords := range data {
		if w.VisitedChunks[dim] == nil {
			w.VisitedChunks[dim] = make(map[ChunkKey]bool, len(coords))
		}
		for _, c := range coords {
			w.VisitedChunks[dim][ChunkKey{X: c[0], Z: c[1]}] = true
		}
	}
}

// SaveVisitedChunks persists visited chunks if modified since the last save.
func (w *World) SaveVisitedChunks() {
	w.Mu.Lock()
	if !w.visitedDirty || w.visitedPath == "" {
		w.Mu.Unlock()
		return
	}
	path := w.visitedPath
	out := make(map[string][][2]int32, len(w.VisitedChunks))
	for dim, m := range w.VisitedChunks {
		arr := make([][2]int32, 0, len(m))
		for k := range m {
			arr = append(arr, [2]int32{k.X, k.Z})
		}
		out[dim] = arr
	}
	w.visitedDirty = false
	w.Mu.Unlock()

	raw, err := json.Marshal(out)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	_ = os.WriteFile(path, raw, 0644)
}

// ToolMaxDurability returns vanilla max durability for tools/weapons/armor (0 if not damageable).
func ToolMaxDurability(name string) int32 {
	switch {
	case strings.HasPrefix(name, "wooden_"):
		return 59
	case strings.HasPrefix(name, "stone_"):
		return 131
	case strings.HasPrefix(name, "iron_") && !strings.HasSuffix(name, "_helmet") && !strings.HasSuffix(name, "_chestplate") && !strings.HasSuffix(name, "_leggings") && !strings.HasSuffix(name, "_boots"):
		return 250
	case strings.HasPrefix(name, "golden_") && !strings.HasSuffix(name, "_helmet") && !strings.HasSuffix(name, "_chestplate") && !strings.HasSuffix(name, "_leggings") && !strings.HasSuffix(name, "_boots"):
		return 32
	case strings.HasPrefix(name, "diamond_") && !strings.HasSuffix(name, "_helmet") && !strings.HasSuffix(name, "_chestplate") && !strings.HasSuffix(name, "_leggings") && !strings.HasSuffix(name, "_boots"):
		return 1561
	case strings.HasPrefix(name, "netherite_") && !strings.HasSuffix(name, "_helmet") && !strings.HasSuffix(name, "_chestplate") && !strings.HasSuffix(name, "_leggings") && !strings.HasSuffix(name, "_boots"):
		return 2031
	case name == "bow":
		return 384
	case name == "crossbow":
		return 465
	case name == "shield":
		return 336
	case name == "shears":
		return 238
	case name == "flint_and_steel":
		return 64
	case name == "fishing_rod":
		return 64
	case name == "trident":
		return 250
	case name == "mace":
		return 500
	default:
		return 0
	}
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
