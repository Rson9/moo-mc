package maprender

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"sync"

	"github.com/minorcell/moo-mc/agent/internal/proto"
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

func isIsoOpaque(b string) bool {
	return !isRenderSkip(b) && b != "water" && !isCutoutBlock(b) &&
		!strings.HasSuffix(b, "_fence") && !strings.HasSuffix(b, "_stairs") && !strings.HasSuffix(b, "_slab")
}

type voxelMat struct {
	skip      bool
	water     bool
	cutout    bool
	isoOpaque bool
	top       *tex16
	bottom    *tex16
	side      *tex16
}

// localVolume is a lock-free flat 3D voxel snapshot around the camera so DDA raycasting
// runs with zero mutex acquisitions, zero map lookups, and zero string comparisons per step.
type localVolume struct {
	x0, y0, z0 int
	sx, sy, sz int
	grid       []uint16
	mats       []voxelMat
}

func snapshotVolume(w *world.World, cx, cy, cz, rx, ryDown, ryUp, rz int) *localVolume {
	x0, x1 := cx-rx, cx+rx
	y0, y1 := max(-64, cy-ryDown), min(319, cy+ryUp)
	z0, z1 := cz-rz, cz+rz
	sx, sy, sz := x1-x0+1, y1-y0+1, z1-z0+1
	v := &localVolume{
		x0:   x0,
		y0:   y0,
		z0:   z0,
		sx:   sx,
		sy:   sy,
		sz:   sz,
		grid: make([]uint16, sx*sy*sz),
		mats: []voxelMat{{skip: true}}, // 0 = air / skip
	}

	stateToID := make(map[int32]uint16, 64)
	stateToID[0] = 0
	nameToID := make(map[string]uint16, 64)

	// Acquire world lock ONCE to read all chunks in the local bounding box.
	w.Mu.RLock()
	for chunkX := x0 >> 4; chunkX <= x1>>4; chunkX++ {
		for chunkZ := z0 >> 4; chunkZ <= z1>>4; chunkZ++ {
			ch, ok := w.Chunks[world.ChunkKey{X: int32(chunkX), Z: int32(chunkZ)}]
			if !ok || ch == nil {
				continue
			}
			bxMin := max(x0, chunkX<<4)
			bxMax := min(x1, (chunkX<<4)+15)
			bzMin := max(z0, chunkZ<<4)
			bzMax := min(z1, (chunkZ<<4)+15)
			for wy := y0; wy <= y1; wy++ {
				yBase := (wy - y0) * sz
				for wz := bzMin; wz <= bzMax; wz++ {
					rowBase := (yBase + (wz - z0)) * sx
					lz := wz & 15
					for wx := bxMin; wx <= bxMax; wx++ {
						st := ch.GetBlockState(wx&15, wy, lz)
						if st == 0 {
							continue
						}
						id, seen := stateToID[st]
						if !seen {
							name := proto.BlockNameByState(st)
							if isRenderSkip(name) {
								id = 0
							} else if existing, ok := nameToID[name]; ok {
								id = existing
							} else {
								id = uint16(len(v.mats))
								v.mats = append(v.mats, voxelMat{
									water:     name == "water",
									cutout:    isCutoutBlock(name),
									isoOpaque: isIsoOpaque(name),
									top:       getBlockTex(name, 0),
									bottom:    getBlockTex(name, 1),
									side:      getBlockTex(name, 2),
								})
								nameToID[name] = id
							}
							stateToID[st] = id
						}
						if id != 0 {
							v.grid[rowBase+(wx-x0)] = id
						}
					}
				}
			}
		}
	}
	w.Mu.RUnlock()
	return v
}

func (v *localVolume) at(wx, wy, wz int) uint16 {
	lx, ly, lz := wx-v.x0, wy-v.y0, wz-v.z0
	if uint(lx) >= uint(v.sx) || uint(ly) >= uint(v.sy) || uint(lz) >= uint(v.sz) {
		return 0
	}
	return v.grid[(ly*v.sz+lz)*v.sx+lx]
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
		return 14*(1-t) + 6*t, 20*(1-t) + 10*t, 44*(1-t) + 26*t, 0.58
	}
	if tod >= 12000 && tod < 13000 || tod >= 23000 {
		return 232*(1-t) + 92*t, 138*(1-t) + 96*t, 96*(1-t) + 168*t, 0.85
	}
	return 185*(1-t) + 92*t, 222*(1-t) + 158*t, 252*(1-t) + 245*t, 1.0
}

func renderPOVImage(w *world.World, W, H int, shadows bool) *image.NRGBA {
	w.Mu.RLock()
	camX, camY, camZ := w.X, w.Y+1.62, w.Z
	yawDeg, pitchDeg := float64(w.Yaw), float64(w.Pitch)
	dim, dayTime := w.Dimension, w.DayTime
	w.Mu.RUnlock()

	vol := snapshotVolume(w, int(math.Floor(camX)), int(math.Floor(camY)), int(math.Floor(camZ)), 52, 24, 32, 52)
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

	const workers = 2
	var wg sync.WaitGroup
	wg.Add(workers)
	for wi := 0; wi < workers; wi++ {
		yStart := wi * H / workers
		yEnd := (wi + 1) * H / workers
		go func(y0, y1 int) {
			defer wg.Done()
			mats := vol.mats
			for py := y0; py < y1; py++ {
				ndcY := 1.0 - 2.0*(float64(py)+0.5)/float64(H)
				rowOff := py * img.Stride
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
					var hitID uint16
					var hitDist float64
					var hitAxis int
					waterTint := false

					for iter := 0; iter < 84; iter++ {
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
						if hitDist > 50 {
							break
						}
						id := vol.at(ix, iy, iz)
						if id == 0 {
							continue
						}
						m := &mats[id]
						if m.water {
							waterTint = true
							continue
						}
						if m.cutout {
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
							if m.side[int(vv*16)&15][int(u*16)&15].A < 128 {
								continue
							}
						}
						hitID = id
						break
					}

					pixOff := rowOff + px*4
					if hitID == 0 {
						if waterTint {
							sr = sr*0.45 + 40*0.55
							sg = sg*0.45 + 105*0.55
							sb = sb*0.45 + 195*0.55
						}
						img.Pix[pixOff] = uint8(sr)
						img.Pix[pixOff+1] = uint8(sg)
						img.Pix[pixOff+2] = uint8(sb)
						img.Pix[pixOff+3] = 255
						continue
					}

					hx := camX + dx*hitDist
					hy := camY + dy*hitDist
					hz := camZ + dz*hitDist
					m := &mats[hitID]
					var u, vv float64
					var tex *tex16
					var shade float64
					switch hitAxis {
					case 1:
						u = hx - math.Floor(hx)
						vv = hz - math.Floor(hz)
						if stepY > 0 {
							tex = m.bottom
							shade = 0.55
						} else {
							tex = m.top
							shade = 1.0
						}
					case 0:
						u = hz - math.Floor(hz)
						vv = 1.0 - (hy - math.Floor(hy))
						tex = m.side
						shade = 0.84
					default:
						u = hx - math.Floor(hx)
						vv = 1.0 - (hy - math.Floor(hy))
						tex = m.side
						shade = 0.72
					}
					shade *= ambient

					if shadows && isOverworld && ambient >= 0.8 {
						nx, ny, nz := hx-dx*0.02, hy-dy*0.02, hz-dz*0.02
						for s := 1; s <= 12; s++ {
							t := float64(s) * 0.95
							sid := vol.at(int(math.Floor(nx+sunDirX*t)), int(math.Floor(ny+sunDirY*t)), int(math.Floor(nz+sunDirZ*t)))
							if sid != 0 && !mats[sid].water && !mats[sid].cutout {
								shade *= 0.68
								break
							}
						}
					}

					c := tex[int(vv*16)&15][int(u*16)&15]
					r := float64(c.R) * shade
					g := float64(c.G) * shade
					b := float64(c.B) * shade

					if waterTint {
						r = r*0.55 + 36*0.45
						g = g*0.55 + 100*0.45
						b = b*0.55 + 190*0.45
					}
					fog := math.Max(0, math.Min(1, (hitDist-26.0)/24.0))
					r = r*(1-fog) + sr*fog
					g = g*(1-fog) + sg*fog
					b = b*(1-fog) + sb*fog

					if r > 255 {
						r = 255
					}
					if g > 255 {
						g = 255
					}
					if b > 255 {
						b = 255
					}
					img.Pix[pixOff] = uint8(r)
					img.Pix[pixOff+1] = uint8(g)
					img.Pix[pixOff+2] = uint8(b)
					img.Pix[pixOff+3] = 255
				}
			}
		}(yStart, yEnd)
	}
	wg.Wait()
	return img
}

func renderIsoImage(w *world.World, W, H, radius int) *image.NRGBA {
	const hw, hh, bh = 7, 4, 8

	w.Mu.RLock()
	midX, midY, midZ := int(math.Floor(w.X)), int(math.Floor(w.Y)), int(math.Floor(w.Z))
	dim := strings.TrimPrefix(w.Dimension, "minecraft:")
	w.Mu.RUnlock()

	vol := snapshotVolume(w, midX, midY, midZ, radius+1, 10, 18, radius+1)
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

	cx0, cy0 := W/2, H/2+46
	xMin, xMax := midX-radius, midX+radius
	zMin, zMax := midZ-radius, midZ+radius
	yMin, yMax := max(-60, midY-10), min(318, midY+18)
	mats := vol.mats

	for sum := xMin + zMin; sum <= xMax+zMax; sum++ {
		for wx := xMin; wx <= xMax; wx++ {
			wz := sum - wx
			if wz < zMin || wz > zMax {
				continue
			}
			for wy := yMin; wy <= yMax; wy++ {
				id := vol.at(wx, wy, wz)
				if id == 0 {
					continue
				}
				if mats[vol.at(wx, wy+1, wz)].isoOpaque &&
					mats[vol.at(wx+1, wy, wz)].isoOpaque &&
					mats[vol.at(wx, wy, wz+1)].isoOpaque {
					continue
				}
				rx, ry, rz := wx-midX, wy-midY, wz-midZ
				sx := cx0 + (rx-rz)*hw
				sy := cy0 + (rx+rz)*hh - ry*bh
				if sx < -hw || sx > W+hw || sy < -bh || sy > H+bh {
					continue
				}

				m := &mats[id]
				topTex := m.top
				sideTex := m.side
				alpha := 1.0
				if m.water {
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

	for dy := -16; dy <= -2; dy++ {
		for dx := -2; dx <= 2; dx++ {
			c := color.NRGBA{40, 235, 255, 255}
			if dx == -2 || dx == 2 || dy == -16 || dy == -2 {
				c = color.NRGBA{255, 255, 255, 255}
			}
			img.SetNRGBA(cx0+dx, cy0+dy, c)
		}
	}
	return img
}

// RenderPOV renders an 800x450 PNG first-person screenshot (for Discord / snapshots).
func RenderPOV(w *world.World) ([]byte, error) {
	img := renderPOVImage(w, 800, 450, true)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderIso renders an 800x560 PNG 2.5D isometric aerial view (for Discord / snapshots).
func RenderIso(w *world.World) ([]byte, error) {
	img := renderIsoImage(w, 800, 560, 24)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderPOVJPEG renders a fast 640x360 JPEG frame for live MJPEG video streaming (~25-40ms).
func RenderPOVJPEG(w *world.World) ([]byte, error) {
	img := renderPOVImage(w, 640, 360, true)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 78}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderIsoJPEG renders a fast 640x448 JPEG 2.5D isometric frame for live MJPEG video streaming (~15ms).
func RenderIsoJPEG(w *world.World) ([]byte, error) {
	img := renderIsoImage(w, 640, 448, 22)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
