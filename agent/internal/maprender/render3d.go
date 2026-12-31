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
	"runtime"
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

type camera3D struct {
	camX, camY, camZ float64
	yawDeg, pitchDeg float64
	vFovDeg          float64
	maxDist          float64
	maxIter          int
	fogStart         float64
	fogRange         float64
	shadows          bool
	showSelf         bool
}

type entityBox struct {
	minX, minY, minZ float64
	maxX, maxY, maxZ float64
	bodyCol          color.NRGBA
	headMinY         float64
	headCol          color.NRGBA
}

func entityColors(typeName string) (body, head color.NRGBA, w, h float64) {
	switch typeName {
	case "player":
		return color.NRGBA{42, 168, 198, 255}, color.NRGBA{218, 174, 136, 255}, 0.6, 1.8
	case "villager", "wandering_trader":
		return color.NRGBA{128, 86, 56, 255}, color.NRGBA{206, 162, 126, 255}, 0.6, 1.95
	case "iron_golem":
		return color.NRGBA{212, 206, 198, 255}, color.NRGBA{196, 190, 182, 255}, 1.3, 2.7
	case "sheep":
		return color.NRGBA{238, 236, 230, 255}, color.NRGBA{218, 196, 174, 255}, 0.9, 1.3
	case "cow", "mooshroom":
		return color.NRGBA{96, 68, 48, 255}, color.NRGBA{76, 54, 38, 255}, 0.9, 1.4
	case "pig":
		return color.NRGBA{236, 158, 158, 255}, color.NRGBA{242, 170, 170, 255}, 0.9, 0.9
	case "chicken":
		return color.NRGBA{244, 244, 240, 255}, color.NRGBA{220, 62, 54, 255}, 0.45, 0.7
	case "horse", "donkey", "mule", "llama", "trader_llama":
		return color.NRGBA{166, 122, 82, 255}, color.NRGBA{148, 106, 68, 255}, 1.2, 1.6
	case "zombie", "husk", "drowned", "zombie_villager":
		return color.NRGBA{52, 126, 128, 255}, color.NRGBA{82, 132, 66, 255}, 0.6, 1.95
	case "skeleton", "stray", "bogged":
		return color.NRGBA{208, 208, 202, 255}, color.NRGBA{222, 222, 216, 255}, 0.6, 1.95
	case "creeper":
		return color.NRGBA{68, 176, 64, 255}, color.NRGBA{56, 156, 52, 255}, 0.6, 1.7
	case "spider", "cave_spider":
		return color.NRGBA{54, 46, 48, 255}, color.NRGBA{160, 32, 32, 255}, 1.2, 0.9
	case "enderman":
		return color.NRGBA{26, 24, 30, 255}, color.NRGBA{188, 66, 232, 255}, 0.6, 2.9
	default:
		if world.HostileNames[typeName] {
			return color.NRGBA{185, 58, 52, 255}, color.NRGBA{220, 76, 64, 255}, 0.7, 1.6
		}
		return color.NRGBA{180, 176, 164, 255}, color.NRGBA{200, 196, 184, 255}, 0.6, 1.1
	}
}

func collectEntityBoxes(w *world.World, camX, camY, camZ, maxDist float64, showSelf bool) []entityBox {
	w.Mu.RLock()
	selfX, selfY, selfZ := w.X, w.Y, w.Z
	selfID := w.EntityID
	boxes := make([]entityBox, 0, 32)
	if showSelf {
		// Moo humanoid: denim legs, cyan shirt torso, skin/hair head.
		boxes = append(boxes,
			entityBox{
				minX: selfX - 0.28, minY: selfY, minZ: selfZ - 0.24,
				maxX: selfX + 0.28, maxY: selfY + 0.75, maxZ: selfZ + 0.24,
				bodyCol:  color.NRGBA{46, 74, 156, 255},
				headMinY: selfY + 99,
			},
			entityBox{
				minX: selfX - 0.34, minY: selfY + 0.75, minZ: selfZ - 0.24,
				maxX: selfX + 0.34, maxY: selfY + 1.42, maxZ: selfZ + 0.24,
				bodyCol:  color.NRGBA{44, 186, 206, 255},
				headMinY: selfY + 99,
			},
			entityBox{
				minX: selfX - 0.26, minY: selfY + 1.42, minZ: selfZ - 0.26,
				maxX: selfX + 0.26, maxY: selfY + 1.92, maxZ: selfZ + 0.26,
				bodyCol:  color.NRGBA{222, 178, 140, 255},
				headMinY: selfY + 1.76,
				headCol:  color.NRGBA{56, 38, 28, 255},
			},
		)
	}
	maxD2 := maxDist * maxDist
	for _, e := range w.Entities {
		if e.ID == selfID || e.TypeName == "item" || e.TypeName == "experience_orb" || e.TypeName == "arrow" {
			continue
		}
		ddx, ddy, ddz := e.X-camX, e.Y-camY, e.Z-camZ
		if ddx*ddx+ddy*ddy+ddz*ddz > maxD2 {
			continue
		}
		bodyCol, headCol, ew, eh := entityColors(e.TypeName)
		hw := ew * 0.5
		boxes = append(boxes, entityBox{
			minX: e.X - hw, minY: e.Y, minZ: e.Z - hw,
			maxX: e.X + hw, maxY: e.Y + eh, maxZ: e.Z + hw,
			bodyCol:  bodyCol,
			headMinY: e.Y + eh*0.72,
			headCol:  headCol,
		})
	}
	w.Mu.RUnlock()
	return boxes
}

// rayHitEntities tests a ray against all collected entity AABBs closer than maxT.
func rayHitEntities(ox, oy, oz, invDx, invDy, invDz, maxT float64, boxes []entityBox) (hit bool, bestT float64, hitAxis int, hitStep int, col color.NRGBA) {
	bestT = maxT
	for i := range boxes {
		b := &boxes[i]
		tx1 := (b.minX - ox) * invDx
		tx2 := (b.maxX - ox) * invDx
		tmin := math.Min(tx1, tx2)
		tmax := math.Max(tx1, tx2)
		axis := 0
		step := 1
		if tx1 > tx2 {
			step = -1
		}

		ty1 := (b.minY - oy) * invDy
		ty2 := (b.maxY - oy) * invDy
		tyMin := math.Min(ty1, ty2)
		tyMax := math.Max(ty1, ty2)
		if tyMin > tmin {
			tmin = tyMin
			axis = 1
			step = 1
			if ty1 > ty2 {
				step = -1
			}
		}
		if tyMax < tmax {
			tmax = tyMax
		}
		if tmax < tmin || tmax < 0.05 || tmin >= bestT {
			continue
		}

		tz1 := (b.minZ - oz) * invDz
		tz2 := (b.maxZ - oz) * invDz
		tzMin := math.Min(tz1, tz2)
		tzMax := math.Max(tz1, tz2)
		if tzMin > tmin {
			tmin = tzMin
			axis = 2
			step = 1
			if tz1 > tz2 {
				step = -1
			}
		}
		if tzMax < tmax {
			tmax = tzMax
		}
		if tmax < tmin || tmin < 0.05 || tmin >= bestT {
			continue
		}

		hit = true
		bestT = tmin
		hitAxis = axis
		hitStep = step
		hy := oy + (1.0/invDy)*tmin
		if hy >= b.headMinY {
			col = b.headCol
		} else {
			col = b.bodyCol
		}
	}
	return
}

func pullbackCamera(vol *localVolume, tx, ty, tz, dirX, dirY, dirZ, maxPull float64) (float64, float64, float64) {
	const step = 0.25
	best := 0.0
	for d := step; d <= maxPull; d += step {
		x := tx + dirX*d
		y := ty + dirY*d
		z := tz + dirZ*d
		id := vol.at(int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z)))
		if id != 0 && !vol.mats[id].water && !vol.mats[id].cutout {
			best = math.Max(0.4, d-0.35)
			return tx + dirX*best, ty + dirY*best, tz + dirZ*best
		}
		best = d
	}
	return tx + dirX*best, ty + dirY*best, tz + dirZ*best
}

func render3DCamera(w *world.World, vol *localVolume, W, H int, cfg camera3D) *image.NRGBA {
	w.Mu.RLock()
	dim, dayTime := w.Dimension, w.DayTime
	w.Mu.RUnlock()

	boxes := collectEntityBoxes(w, cfg.camX, cfg.camY, cfg.camZ, cfg.maxDist, cfg.showSelf)
	img := image.NewNRGBA(image.Rect(0, 0, W, H))

	yaw := cfg.yawDeg * math.Pi / 180.0
	pitch := cfg.pitchDeg * math.Pi / 180.0

	fx := -math.Sin(yaw) * math.Cos(pitch)
	fy := -math.Sin(pitch)
	fz := math.Cos(yaw) * math.Cos(pitch)
	rx := -math.Cos(yaw)
	rz := -math.Sin(yaw)
	ux := -rz * fy
	uy := rz*fx - rx*fz
	uz := rx * fy

	// True vertical FOV (matches vanilla Minecraft camera projection; fixes zoomed-in POV).
	vFov := cfg.vFovDeg * math.Pi / 180.0
	halfH := math.Tan(vFov / 2.0)
	halfW := halfH * float64(W) / float64(H)

	sunDirX, sunDirY, sunDirZ := 0.45, 0.80, 0.39
	sunLen := math.Sqrt(sunDirX*sunDirX + sunDirY*sunDirY + sunDirZ*sunDirZ)
	sunDirX, sunDirY, sunDirZ = sunDirX/sunLen, sunDirY/sunLen, sunDirZ/sunLen
	isOverworld := strings.TrimPrefix(dim, "minecraft:") == "" || strings.TrimPrefix(dim, "minecraft:") == "overworld"

	workers := runtime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > 16 {
		workers = 16
	}
	var wg sync.WaitGroup
	wg.Add(workers)
	for wi := 0; wi < workers; wi++ {
		yStart := wi * H / workers
		yEnd := (wi + 1) * H / workers
		go func(y0, y1 int) {
			defer wg.Done()
			mats := vol.mats
			camX, camY, camZ := cfg.camX, cfg.camY, cfg.camZ
			maxDist, maxIter := cfg.maxDist, cfg.maxIter
			fogStart, fogRange := cfg.fogStart, cfg.fogRange
			hasBoxes := len(boxes) > 0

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
					invDx := 1.0 / (dx + 1e-12)
					invDy := 1.0 / (dy + 1e-12)
					invDz := 1.0 / (dz + 1e-12)
					tDeltaX := math.Abs(invDx)
					tDeltaY := math.Abs(invDy)
					tDeltaZ := math.Abs(invDz)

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
					if isOverworld && ambient >= 0.7 {
						sunDot := dx*sunDirX + dy*sunDirY + dz*sunDirZ
						if sunDot > 0.94 {
							glow := math.Pow((sunDot-0.94)/0.06, 2.0)
							sr = sr*(1-glow) + 255*glow
							sg = sg*(1-glow) + 246*glow
							sb = sb*(1-glow) + 205*glow
						}
					}

					var hitID uint16
					hitDist := maxDist
					var hitAxis int
					waterTint := false

					for iter := 0; iter < maxIter; iter++ {
						var t float64
						if tMaxX < tMaxY && tMaxX < tMaxZ {
							t = tMaxX
							ix += stepX
							tMaxX += tDeltaX
							hitAxis = 0
						} else if tMaxY < tMaxZ {
							t = tMaxY
							iy += stepY
							tMaxY += tDeltaY
							hitAxis = 1
						} else {
							t = tMaxZ
							iz += stepZ
							tMaxZ += tDeltaZ
							hitAxis = 2
						}
						if t > maxDist {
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
							hx := camX + dx*t
							hy := camY + dy*t
							hz := camZ + dz*t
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
						hitDist = t
						break
					}

					// Check analytical entity hit closer than voxel hit.
					entHit := false
					var entCol color.NRGBA
					var entAxis, entStep int
					if hasBoxes {
						if eh, et, ea, es, ec := rayHitEntities(camX, camY, camZ, invDx, invDy, invDz, hitDist, boxes); eh {
							entHit = true
							hitDist = et
							entAxis = ea
							entStep = es
							entCol = ec
						}
					}

					pixOff := rowOff + px*4
					if !entHit && hitID == 0 {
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
					var c color.NRGBA
					var shade float64

					if entHit {
						c = entCol
						switch entAxis {
						case 1:
							if entStep > 0 {
								shade = 0.62
							} else {
								shade = 1.0
							}
						case 0:
							shade = 0.86
						default:
							shade = 0.76
						}
					} else {
						m := &mats[hitID]
						var u, vv float64
						var tex *tex16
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
						c = tex[int(vv*16)&15][int(u*16)&15]
					}
					shade *= ambient

					if cfg.shadows && isOverworld && ambient >= 0.8 {
						nx, ny, nz := hx-dx*0.02, hy-dy*0.02, hz-dz*0.02
						for s := 1; s <= 14; s++ {
							t := float64(s) * 0.95
							sid := vol.at(int(math.Floor(nx+sunDirX*t)), int(math.Floor(ny+sunDirY*t)), int(math.Floor(nz+sunDirZ*t)))
							if sid != 0 && !mats[sid].water && !mats[sid].cutout {
								shade *= 0.68
								break
							}
						}
					}

					r := float64(c.R) * shade
					g := float64(c.G) * shade
					b := float64(c.B) * shade

					if waterTint && !entHit {
						r = r*0.55 + 36*0.45
						g = g*0.55 + 100*0.45
						b = b*0.55 + 190*0.45
					}
					fog := math.Max(0, math.Min(1, (hitDist-fogStart)/fogRange))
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

func renderPOVImage(w *world.World, W, H int, shadows bool) *image.NRGBA {
	w.Mu.RLock()
	camX, camY, camZ := w.X, w.Y+1.62, w.Z
	yawDeg, pitchDeg := float64(w.Yaw), float64(w.Pitch)
	w.Mu.RUnlock()

	vol := snapshotVolume(w, int(math.Floor(camX)), int(math.Floor(camY)), int(math.Floor(camZ)), 66, 28, 36, 66)
	return render3DCamera(w, vol, W, H, camera3D{
		camX: camX, camY: camY, camZ: camZ,
		yawDeg: yawDeg, pitchDeg: pitchDeg,
		vFovDeg:  74.0,
		maxDist:  64.0,
		maxIter:  110,
		fogStart: 36.0,
		fogRange: 28.0,
		shadows:  shadows,
		showSelf: false,
	})
}

func renderThirdImage(w *world.World, W, H int, shadows bool) *image.NRGBA {
	w.Mu.RLock()
	px, py, pz := w.X, w.Y, w.Z
	yawDeg, pitchDeg := float64(w.Yaw), float64(w.Pitch)
	w.Mu.RUnlock()

	targetX, targetY, targetZ := px, py+1.55, pz
	// Clamp pitch slightly so F5 camera stays natural over the shoulder.
	camPitch := math.Max(-25, math.Min(45, pitchDeg+10))
	yaw := yawDeg * math.Pi / 180.0
	pitch := camPitch * math.Pi / 180.0
	fx := -math.Sin(yaw) * math.Cos(pitch)
	fy := -math.Sin(pitch)
	fz := math.Cos(yaw) * math.Cos(pitch)

	vol := snapshotVolume(w, int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz)), 66, 28, 36, 66)
	camX, camY, camZ := pullbackCamera(vol, targetX, targetY, targetZ, -fx, -fy, -fz, 4.8)

	return render3DCamera(w, vol, W, H, camera3D{
		camX: camX, camY: camY, camZ: camZ,
		yawDeg: yawDeg, pitchDeg: camPitch,
		vFovDeg:  74.0,
		maxDist:  64.0,
		maxIter:  110,
		fogStart: 38.0,
		fogRange: 26.0,
		shadows:  shadows,
		showSelf: true,
	})
}

func renderAerialImage(w *world.World, W, H int, shadows bool) *image.NRGBA {
	w.Mu.RLock()
	px, py, pz := w.X, w.Y, w.Z
	w.Mu.RUnlock()

	// True 3D high-angle architectural perspective (NW looking SE at 42° pitch).
	const offX, offY, offZ = -22.0, 26.0, -22.0
	camX, camY, camZ := px+offX, py+offY, pz+offZ
	dx, dy, dz := -offX, -(offY - 1.5), -offZ
	horiz := math.Sqrt(dx*dx + dz*dz)
	yawDeg := math.Atan2(-dx, dz) * 180.0 / math.Pi
	pitchDeg := -math.Atan2(dy, horiz) * 180.0 / math.Pi

	vol := snapshotVolume(w, int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz)), 52, 22, 38, 52)
	return render3DCamera(w, vol, W, H, camera3D{
		camX: camX, camY: camY, camZ: camZ,
		yawDeg: yawDeg, pitchDeg: pitchDeg,
		vFovDeg:  52.0,
		maxDist:  96.0,
		maxIter:  160,
		fogStart: 56.0,
		fogRange: 40.0,
		shadows:  shadows,
		showSelf: true,
	})
}

// RenderPOV renders a 1280x720 HD PNG first-person screenshot with vanilla vertical FOV.
func RenderPOV(w *world.World) ([]byte, error) {
	img := renderPOVImage(w, 1280, 720, true)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderThird renders a 1280x720 HD PNG F5 third-person over-the-shoulder screenshot showing Moo.
func RenderThird(w *world.World) ([]byte, error) {
	img := renderThirdImage(w, 1280, 720, true)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderAerial renders a 1280x720 HD PNG true 3D high-angle architectural aerial perspective screenshot.
func RenderAerial(w *world.World) ([]byte, error) {
	img := renderAerialImage(w, 1280, 720, true)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderIso aliases RenderAerial so existing callers get the upgraded true 3D aerial view.
func RenderIso(w *world.World) ([]byte, error) {
	return RenderAerial(w)
}

// RenderPOVJPEG renders a fast 640x360 JPEG frame for live MJPEG video streaming.
func RenderPOVJPEG(w *world.World) ([]byte, error) {
	img := renderPOVImage(w, 640, 360, true)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 78}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderIsoJPEG renders a fast 640x360 JPEG 3D aerial frame for live MJPEG video streaming.
func RenderIsoJPEG(w *world.World) ([]byte, error) {
	img := renderAerialImage(w, 640, 360, false)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 82}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
