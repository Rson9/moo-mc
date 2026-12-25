package maprender

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"sync"

	"github.com/minorcell/moo-mc/agent/internal/world"
)

//go:embed atlas.png
var atlasPNG []byte

type tex16 [16][16]color.NRGBA

var (
	atlasOnce   sync.Once
	atlasImg    *image.NRGBA
	texCacheMu  sync.RWMutex
	texCacheMap = map[string]*tex16{}
)

func loadAtlas() *image.NRGBA {
	atlasOnce.Do(func() {
		img, err := png.Decode(bytes.NewReader(atlasPNG))
		if err != nil {
			return
		}
		if n, ok := img.(*image.NRGBA); ok {
			atlasImg = n
			return
		}
		b := img.Bounds()
		n := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		for y := 0; y < b.Dy(); y++ {
			for x := 0; x < b.Dx(); x++ {
				r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
				n.SetNRGBA(x, y, color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8), uint8(a >> 8)})
			}
		}
		atlasImg = n
	})
	return atlasImg
}

func getAtlasTile(name string) *tex16 {
	idx, ok := atlasIndex[name]
	if !ok {
		return nil
	}
	img := loadAtlas()
	if img == nil {
		return nil
	}
	cx := (idx % atlasCols) * 16
	cy := (idx / atlasCols) * 16
	var t tex16
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			t[y][x] = img.NRGBAAt(cx+x, cy+y)
		}
	}
	return &t
}

func tintTex16(src *tex16, tr, tg, tb float64) *tex16 {
	if src == nil {
		return nil
	}
	var out tex16
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			c := src[y][x]
			out[y][x] = color.NRGBA{
				uint8(math.Min(255, float64(c.R)*tr)),
				uint8(math.Min(255, float64(c.G)*tg)),
				uint8(math.Min(255, float64(c.B)*tb)),
				c.A,
			}
		}
	}
	return &out
}

func solidTex16(c color.RGBA) *tex16 {
	var t tex16
	n := color.NRGBA{c.R, c.G, c.B, c.A}
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			t[y][x] = n
		}
	}
	return &t
}

// getBlockTex returns a 16x16 texture for block and face (0=top, 1=bottom, 2=side).
func getBlockTex(block string, face int) *tex16 {
	key := fmt.Sprintf("%s#%d", block, face)
	texCacheMu.RLock()
	if t, ok := texCacheMap[key]; ok {
		texCacheMu.RUnlock()
		return t
	}
	texCacheMu.RUnlock()

	var res *tex16
	switch {
	case block == "grass_block":
		if face == 0 {
			res = tintTex16(getAtlasTile("grass_block_top"), 0.56, 0.78, 0.36)
		} else if face == 1 {
			res = getAtlasTile("dirt")
		} else {
			res = getAtlasTile("grass_block_side")
		}
	case block == "dirt_path":
		if face == 0 {
			res = getAtlasTile("dirt_path_top")
		} else {
			res = getAtlasTile("dirt_path_side")
		}
	case block == "farmland":
		if face == 0 {
			res = getAtlasTile("farmland_moist")
		} else {
			res = getAtlasTile("dirt")
		}
	case block == "water":
		res = solidTex16(color.RGBA{52, 118, 214, 175})
	case block == "lava":
		res = solidTex16(color.RGBA{236, 98, 24, 255})
	case strings.HasSuffix(block, "_leaves"):
		base := getAtlasTile(block)
		if strings.Contains(block, "cherry") {
			res = base
		} else if strings.Contains(block, "spruce") {
			res = tintTex16(base, 0.38, 0.60, 0.38)
		} else {
			res = tintTex16(base, 0.48, 0.74, 0.32)
		}
	case block == "crafting_table":
		if face == 0 {
			res = getAtlasTile("crafting_table_top")
		} else {
			res = getAtlasTile("crafting_table_front")
		}
	case block == "furnace" || block == "blast_furnace" || block == "smoker":
		if face == 0 || face == 1 {
			res = getAtlasTile(block + "_top")
		} else {
			res = getAtlasTile(block + "_front")
		}
	case block == "barrel":
		if face == 0 {
			res = getAtlasTile("barrel_top")
		} else {
			res = getAtlasTile("barrel_side")
		}
	case block == "chest" || block == "trapped_chest":
		res = solidTex16(color.RGBA{164, 114, 48, 255})
	case block == "ender_chest":
		res = solidTex16(color.RGBA{34, 62, 68, 255})
	case block == "bookshelf":
		if face == 0 || face == 1 {
			res = getAtlasTile("oak_planks")
		} else {
			res = getAtlasTile("bookshelf")
		}
	case strings.HasSuffix(block, "_log") || strings.HasSuffix(block, "_stem"):
		if face == 0 || face == 1 {
			res = getAtlasTile(block + "_top")
		} else {
			res = getAtlasTile(block)
		}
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
		if t := getAtlasTile(base + "_planks"); t != nil {
			res = t
		} else if t := getAtlasTile(base + "s"); t != nil {
			res = t
		} else if t := getAtlasTile(base); t != nil {
			res = t
		}
	case block == "carrots":
		res = getAtlasTile("carrots_stage3")
	case block == "wheat":
		res = getAtlasTile("wheat_stage7")
	case strings.HasSuffix(block, "_carpet"):
		res = getAtlasTile(strings.TrimSuffix(block, "_carpet") + "_wool")
	case strings.HasSuffix(block, "_bed"):
		res = solidTex16(color.RGBA{196, 46, 46, 255})
	}
	if res == nil {
		res = getAtlasTile(block)
	}
	if res == nil {
		res = getAtlasTile(block + "_top")
	}
	if res == nil {
		res = getAtlasTile(block + "_side")
	}
	if res == nil {
		res = solidTex16(blockColor(block))
	}

	texCacheMu.Lock()
	texCacheMap[key] = res
	texCacheMu.Unlock()
	return res
}

func isRenderSkip(b string) bool {
	switch b {
	case "", "air", "cave_air", "void_air", "short_grass", "tall_grass", "fern", "large_fern",
		"dandelion", "poppy", "oxeye_daisy", "cornflower", "azure_bluet", "torch", "wall_torch", "redstone_wire":
		return true
	}
	return strings.Contains(b, "flower") || (strings.Contains(b, "grass") && b != "grass_block")
}

func isCutoutBlock(b string) bool {
	return b == "glass" || strings.HasSuffix(b, "_glass") || strings.HasSuffix(b, "_pane") ||
		b == "iron_bars" || strings.HasSuffix(b, "_leaves")
}

func dimensionSky(dim string, dayTime int64, dy float64) (float64, float64, float64, float64) {
	d := strings.TrimPrefix(dim, "minecraft:")
	switch d {
	case "the_nether":
		return 72, 22, 22, 0.72
	case "the_end":
		return 18, 12, 32, 0.75
	}
	tod := dayTime % 24000
	if tod < 0 {
		tod += 24000
	}
	t := math.Max(0, math.Min(1, dy*1.6+0.25))
	if tod >= 13000 && tod < 23000 {
		// Night sky
		return 14*(1-t) + 6*t, 20*(1-t) + 10*t, 44*(1-t) + 26*t, 0.58
	}
	if tod >= 12000 && tod < 13000 || tod >= 23000 {
		// Sunset / sunrise
		return 232*(1-t) + 92*t, 138*(1-t) + 96*t, 96*(1-t) + 168*t, 0.85
	}
	// Daytime sky
	return 185*(1-t) + 92*t, 222*(1-t) + 158*t, 252*(1-t) + 245*t, 1.0
}

// RenderPOV renders an 800x450 first-person 3D voxel raycasted screenshot from the bot's eyes.
func RenderPOV(w *world.World) ([]byte, error) {
	const W, H = 800, 450
	w.Mu.RLock()
	camX, camY, camZ := w.X, w.Y+1.62, w.Z
	yawDeg, pitchDeg := float64(w.Yaw), float64(w.Pitch)
	dim, dayTime := w.Dimension, w.DayTime
	w.Mu.RUnlock()

	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	yaw := yawDeg * math.Pi / 180.0
	pitch := pitchDeg * math.Pi / 180.0

	fx := -math.Sin(yaw) * math.Cos(pitch)
	fy := -math.Sin(pitch)
	fz := math.Cos(yaw) * math.Cos(pitch)
	rx := -math.Cos(yaw)
	rz := -math.Sin(yaw)
	ux := -rz * fy
	uy := rz*fx - rx*fz
	uz := rx * fy

	fov := 72.0 * math.Pi / 180.0
	halfW := math.Tan(fov / 2.0)
	halfH := halfW * float64(H) / float64(W)
	sunDirX, sunDirY, sunDirZ := 0.45, 0.80, 0.39
	isOverworld := strings.TrimPrefix(dim, "minecraft:") == "" || strings.TrimPrefix(dim, "minecraft:") == "overworld"

	for py := 0; py < H; py++ {
		ndcY := 1.0 - 2.0*(float64(py)+0.5)/float64(H)
		for px := 0; px < W; px++ {
			ndcX := 2.0*(float64(px)+0.5)/float64(W) - 1.0
			dx := fx + ndcX*halfW*rx + ndcY*halfH*ux
			dy := fy + ndcY*halfH*uy
			dz := fz + ndcX*halfW*rz + ndcY*halfH*uz
			invL := 1.0 / math.Sqrt(dx*dx+dy*dy+dz*dz)
			dx, dy, dz = dx*invL, dy*invL, dz*invL

			ix := int(math.Floor(camX))
			iy := int(math.Floor(camY))
			iz := int(math.Floor(camZ))

			stepX, stepY, stepZ := 1, 1, 1
			if dx < 0 {
				stepX = -1
			}
			if dy < 0 {
				stepY = -1
			}
			if dz < 0 {
				stepZ = -1
			}
			tDeltaX := math.Abs(1.0 / (dx + 1e-12))
			tDeltaY := math.Abs(1.0 / (dy + 1e-12))
			tDeltaZ := math.Abs(1.0 / (dz + 1e-12))

			var tMaxX, tMaxY, tMaxZ float64
			if dx >= 0 {
				tMaxX = (float64(ix+1) - camX) * tDeltaX
			} else {
				tMaxX = (camX - float64(ix)) * tDeltaX
			}
			if dy >= 0 {
				tMaxY = (float64(iy+1) - camY) * tDeltaY
			} else {
				tMaxY = (camY - float64(iy)) * tDeltaY
			}
			if dz >= 0 {
				tMaxZ = (float64(iz+1) - camZ) * tDeltaZ
			} else {
				tMaxZ = (camZ - float64(iz)) * tDeltaZ
			}

			sr, sg, sb, ambient := dimensionSky(dim, dayTime, dy)
			hit := false
			var hitDist float64
			var hitBlock string
			var hitAxis int
			waterTint := false

			for iter := 0; iter < 96; iter++ {
				if tMaxX < tMaxY && tMaxX < tMaxZ {
					hitDist = tMaxX
					ix += stepX
					tMaxX += tDeltaX
					hitAxis = 0
				} else if tMaxY < tMaxZ {
					hitDist = tMaxY
					iy += stepY
					tMaxY += tDeltaY
					hitAxis = 1
				} else {
					hitDist = tMaxZ
					iz += stepZ
					tMaxZ += tDeltaZ
					hitAxis = 2
				}
				if hitDist > 56 {
					break
				}
				blk := w.GetBlockName(ix, iy, iz)
				if isRenderSkip(blk) {
					continue
				}
				if blk == "water" {
					waterTint = true
					continue
				}
				if isCutoutBlock(blk) {
					hx := camX + dx*hitDist
					hy := camY + dy*hitDist
					hz := camZ + dz*hitDist
					var u, vv float64
					if hitAxis == 1 {
						u, vv = hx-math.Floor(hx), hz-math.Floor(hz)
					} else if hitAxis == 0 {
						u, vv = hz-math.Floor(hz), 1.0-(hy-math.Floor(hy))
					} else {
						u, vv = hx-math.Floor(hx), 1.0-(hy-math.Floor(hy))
					}
					c := getBlockTex(blk, 2)[int(vv*16)&15][int(u*16)&15]
					if c.A < 128 {
						continue
					}
				}
				hit = true
				hitBlock = blk
				break
			}

			if !hit {
				if waterTint {
					sr = sr*0.45 + 40*0.55
					sg = sg*0.45 + 105*0.55
					sb = sb*0.45 + 195*0.55
				}
				img.SetNRGBA(px, py, color.NRGBA{uint8(sr), uint8(sg), uint8(sb), 255})
				continue
			}

			hx := camX + dx*hitDist
			hy := camY + dy*hitDist
			hz := camZ + dz*hitDist
			var u, vv float64
			var face int
			var shade float64
			switch hitAxis {
			case 1:
				u = hx - math.Floor(hx)
				vv = hz - math.Floor(hz)
				if stepY > 0 {
					face = 1
					shade = 0.55
				} else {
					face = 0
					shade = 1.0
				}
			case 0:
				u = hz - math.Floor(hz)
				vv = 1.0 - (hy - math.Floor(hy))
				face = 2
				shade = 0.84
			default:
				u = hx - math.Floor(hx)
				vv = 1.0 - (hy - math.Floor(hy))
				face = 2
				shade = 0.72
			}
			shade *= ambient

			if isOverworld && ambient >= 0.8 {
				nx, ny, nz := hx-dx*0.02, hy-dy*0.02, hz-dz*0.02
				for s := 1; s <= 14; s++ {
					t := float64(s) * 0.9
					sbk := w.GetBlockName(int(math.Floor(nx+sunDirX*t)), int(math.Floor(ny+sunDirY*t)), int(math.Floor(nz+sunDirZ*t)))
					if !isRenderSkip(sbk) && sbk != "water" && !isCutoutBlock(sbk) {
						shade *= 0.68
						break
					}
				}
			}

			c := getBlockTex(hitBlock, face)[int(vv*16)&15][int(u*16)&15]
			r := float64(c.R) * shade
			g := float64(c.G) * shade
			b := float64(c.B) * shade

			if waterTint {
				r = r*0.55 + 36*0.45
				g = g*0.55 + 100*0.45
				b = b*0.55 + 190*0.45
			}
			fog := math.Max(0, math.Min(1, (hitDist-26.0)/30.0))
			r = r*(1-fog) + sr*fog
			g = g*(1-fog) + sg*fog
			b = b*(1-fog) + sb*fog

			img.SetNRGBA(px, py, color.NRGBA{
				uint8(math.Min(255, r)),
				uint8(math.Min(255, g)),
				uint8(math.Min(255, b)),
				255,
			})
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderIso renders an 800x560 2.5D isometric aerial view centered on the bot's live position.
func RenderIso(w *world.World) ([]byte, error) {
	const W, H = 800, 560
	const radius = 24
	const hw, hh, bh = 7, 4, 8

	w.Mu.RLock()
	midX, midY, midZ := int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	w.Mu.RUnlock()

	img := image.NewNRGBA(image.Rect(0, 0, W, H))
	for y := 0; y < H; y++ {
		t := float64(y) / float64(H)
		var c color.NRGBA
		switch dim {
		case "the_nether":
			c = color.NRGBA{uint8(42 + 16*t), uint8(16 + 10*t), uint8(18 + 10*t), 255}
		case "the_end":
			c = color.NRGBA{uint8(18 + 10*t), uint8(14 + 8*t), uint8(34 + 18*t), 255}
		default:
			c = color.NRGBA{uint8(28 + 18*t), uint8(38 + 26*t), uint8(58 + 38*t), 255}
		}
		for x := 0; x < W; x++ {
			img.SetNRGBA(x, y, c)
		}
	}

	cx0, cy0 := W/2, H/2+50
	xMin, xMax := midX-radius, midX+radius
	zMin, zMax := midZ-radius, midZ+radius
	yMin, yMax := max(-60, midY-10), min(318, midY+18)

	isOpaque := func(s string) bool {
		return !isRenderSkip(s) && s != "water" && !isCutoutBlock(s) &&
			!strings.HasSuffix(s, "_fence") && !strings.HasSuffix(s, "_stairs") && !strings.HasSuffix(s, "_slab")
	}

	for sum := xMin + zMin; sum <= xMax+zMax; sum++ {
		for wx := xMin; wx <= xMax; wx++ {
			wz := sum - wx
			if wz < zMin || wz > zMax {
				continue
			}
			for wy := yMin; wy <= yMax; wy++ {
				blk := w.GetBlockName(wx, wy, wz)
				if isRenderSkip(blk) {
					continue
				}
				if isOpaque(w.GetBlockName(wx, wy+1, wz)) &&
					isOpaque(w.GetBlockName(wx+1, wy, wz)) &&
					isOpaque(w.GetBlockName(wx, wy, wz+1)) {
					continue
				}
				rx, ry, rz := wx-midX, wy-midY, wz-midZ
				sx := cx0 + (rx-rz)*hw
				sy := cy0 + (rx+rz)*hh - ry*bh
				if sx < -hw || sx > W+hw || sy < -bh || sy > H+bh {
					continue
				}

				topTex := getBlockTex(blk, 0)
				sideTex := getBlockTex(blk, 2)
				alpha := 1.0
				if blk == "water" {
					alpha = 0.65
				}
				blend := func(px, py int, c color.NRGBA, shade float64) {
					if px < 0 || py < 0 || px >= W || py >= H || c.A < 32 {
						return
					}
					r := float64(c.R) * shade
					g := float64(c.G) * shade
					b := float64(c.B) * shade
					if alpha < 0.99 {
						old := img.NRGBAAt(px, py)
						r = r*alpha + float64(old.R)*(1-alpha)
						g = g*alpha + float64(old.G)*(1-alpha)
						b = b*alpha + float64(old.B)*(1-alpha)
					}
					img.SetNRGBA(px, py, color.NRGBA{uint8(r), uint8(g), uint8(b), 255})
				}
				for dy := -hh; dy <= hh; dy++ {
					span := hw * (hh - int(math.Abs(float64(dy)))) / hh
					for dx := -span; dx <= span; dx++ {
						tx := ((dx + hw) * 16 / (2*hw + 1)) & 15
						ty := ((dy + hh) * 16 / (2*hh + 1)) & 15
						blend(sx+dx, sy+dy, topTex[ty][tx], 1.0)
					}
				}
				for dx := -hw; dx < 0; dx++ {
					yTop := sy + hh*(dx+hw)/hw
					tx := ((dx + hw) * 16 / hw) & 15
					for dy := 0; dy < bh; dy++ {
						ty := (dy * 16 / bh) & 15
						blend(sx+dx, yTop+dy, sideTex[ty][tx], 0.72)
					}
				}
				for dx := 0; dx <= hw; dx++ {
					yTop := sy + hh*(hw-dx)/hw
					tx := (dx * 16 / (hw + 1)) & 15
					for dy := 0; dy < bh; dy++ {
						ty := (dy * 16 / bh) & 15
						blend(sx+dx, yTop+dy, sideTex[ty][tx], 0.86)
					}
				}
			}
		}
	}

	// Draw crisp cyan beacon marker at moo's standing position (center of image).
	for dy := -16; dy <= -2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			c := color.NRGBA{40, 235, 255, 255}
			if dx == -2 || dx == 2 || dy == -16 || dy == -2 {
				c = color.NRGBA{255, 255, 255, 255}
			}
			img.SetNRGBA(cx0+dx, cy0+dy, c)
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
