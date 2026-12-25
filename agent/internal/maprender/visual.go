package maprender

import (
	"fmt"
	"strings"
	"sync"
)

// BlockVisual describes how the browser WebGL renderer should draw a Minecraft block
// using the static /mc/atlas.png sprite sheet (16 cols x 30 rows of 16x16 tiles).
type BlockVisual struct {
	Skip    bool   `json:"-"`
	Top     int    `json:"t"`            // atlas tile index (-1 => solid Color)
	Side    int    `json:"s"`            // atlas tile index (-1 => solid Color)
	Bottom  int    `json:"b"`            // atlas tile index (-1 => solid Color)
	Color   string `json:"c,omitempty"`  // hex RGB for solid color OR tint for all faces
	TopTint string `json:"tt,omitempty"` // hex RGB tint applied only to top face (e.g. grass_block)
	Alpha   uint8  `json:"a,omitempty"`  // 0=opaque, 1=cutout (leaves/glass), 2=translucent (water)
}

var (
	visualCacheMu sync.RWMutex
	visualCache   = map[string]BlockVisual{}
)

func atlasTileIdx(name string) int {
	if idx, ok := atlasIndex[name]; ok {
		return idx
	}
	return -1
}

// ResolveBlockVisual maps a Minecraft block name (without "minecraft:") to its
// client-side WebGL atlas visual metadata. Results are cached permanently.
func ResolveBlockVisual(block string) BlockVisual {
	if isRenderSkip(block) {
		return BlockVisual{Skip: true, Top: -1, Side: -1, Bottom: -1}
	}

	visualCacheMu.RLock()
	if v, ok := visualCache[block]; ok {
		visualCacheMu.RUnlock()
		return v
	}
	visualCacheMu.RUnlock()

	v := computeBlockVisual(block)

	visualCacheMu.Lock()
	visualCache[block] = v
	visualCacheMu.Unlock()
	return v
}

func computeBlockVisual(block string) BlockVisual {
	v := BlockVisual{Top: -1, Side: -1, Bottom: -1}

	if block == "water" {
		v.Color = "#3476d6"
		v.Alpha = 2
		return v
	}
	if block == "lava" {
		v.Color = "#ec6218"
		return v
	}
	if isCutoutBlock(block) {
		v.Alpha = 1
	}

	switch {
	case block == "grass_block":
		v.Top = atlasTileIdx("grass_block_top")
		v.Side = atlasTileIdx("grass_block_side")
		v.Bottom = atlasTileIdx("dirt")
		v.TopTint = "#8fc75c"
	case block == "dirt_path":
		v.Top = atlasTileIdx("dirt_path_top")
		v.Side = atlasTileIdx("dirt_path_side")
		v.Bottom = atlasTileIdx("dirt")
	case block == "farmland":
		v.Top = atlasTileIdx("farmland_moist")
		v.Side = atlasTileIdx("dirt")
		v.Bottom = atlasTileIdx("dirt")
	case strings.HasSuffix(block, "_leaves"):
		idx := atlasTileIdx(block)
		v.Top, v.Side, v.Bottom = idx, idx, idx
		if strings.Contains(block, "cherry") {
			// cherry leaves already have pink texture
		} else if strings.Contains(block, "spruce") {
			v.Color = "#619961"
		} else {
			v.Color = "#7abd52"
		}
	case block == "crafting_table":
		v.Top = atlasTileIdx("crafting_table_top")
		v.Side = atlasTileIdx("crafting_table_front")
		v.Bottom = atlasTileIdx("oak_planks")
	case block == "furnace" || block == "blast_furnace" || block == "smoker":
		top := atlasTileIdx(block + "_top")
		side := atlasTileIdx(block + "_front")
		v.Top, v.Bottom, v.Side = top, top, side
	case block == "barrel":
		v.Top = atlasTileIdx("barrel_top")
		v.Side = atlasTileIdx("barrel_side")
		v.Bottom = atlasTileIdx("barrel_bottom")
	case block == "chest" || block == "trapped_chest":
		v.Color = "#a47230"
		return v
	case block == "ender_chest":
		v.Color = "#223e44"
		return v
	case block == "bookshelf":
		top := atlasTileIdx("oak_planks")
		v.Top, v.Bottom = top, top
		v.Side = atlasTileIdx("bookshelf")
	case strings.HasSuffix(block, "_log") || strings.HasSuffix(block, "_stem"):
		top := atlasTileIdx(block + "_top")
		side := atlasTileIdx(block)
		v.Top, v.Bottom, v.Side = top, top, side
	case strings.HasSuffix(block, "_stairs") || strings.HasSuffix(block, "_slab") ||
		strings.HasSuffix(block, "_fence") || strings.HasSuffix(block, "_fence_gate") ||
		strings.HasSuffix(block, "_door") || strings.HasSuffix(block, "_trapdoor") ||
		strings.HasSuffix(block, "_sign"):
		base := block
		for _, suf := range []string{"_stairs", "_slab", "_fence_gate", "_fence", "_door", "_trapdoor", "_wall_sign", "_sign"} {
			if strings.HasSuffix(base, suf) {
				base = strings.TrimSuffix(base, suf)
				break
			}
		}
		idx := atlasTileIdx(base + "_planks")
		if idx < 0 {
			idx = atlasTileIdx(base + "s")
		}
		if idx < 0 {
			idx = atlasTileIdx(base)
		}
		v.Top, v.Side, v.Bottom = idx, idx, idx
	case block == "carrots":
		idx := atlasTileIdx("carrots_stage3")
		v.Top, v.Side, v.Bottom = idx, idx, idx
	case block == "wheat":
		idx := atlasTileIdx("wheat_stage7")
		v.Top, v.Side, v.Bottom = idx, idx, idx
	case strings.HasSuffix(block, "_carpet"):
		idx := atlasTileIdx(strings.TrimSuffix(block, "_carpet") + "_wool")
		v.Top, v.Side, v.Bottom = idx, idx, idx
	case strings.HasSuffix(block, "_bed"):
		v.Color = "#c42e2e"
		return v
	}

	// Fallback lookup for any unset faces
	fallback := atlasTileIdx(block)
	if fallback < 0 {
		fallback = atlasTileIdx(block + "_top")
	}
	if fallback < 0 {
		fallback = atlasTileIdx(block + "_side")
	}
	if v.Top < 0 {
		v.Top = fallback
	}
	if v.Side < 0 {
		v.Side = fallback
	}
	if v.Bottom < 0 {
		v.Bottom = fallback
	}
	if v.Top < 0 && v.Side < 0 && v.Bottom < 0 && v.Color == "" {
		c := blockColor(block)
		v.Color = fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	}
	return v
}
