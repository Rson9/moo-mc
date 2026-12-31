package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Input schemas (Mojang blocks.json, blockstates/*.json, models/block/*.json)

type reportBlock struct {
	States []struct {
		ID         int               `json:"id"`
		Default    bool              `json:"default"`
		Properties map[string]string `json:"properties"`
	} `json:"states"`
}

type variantApply struct {
	Model  string `json:"model"`
	X      int    `json:"x"`
	Y      int    `json:"y"`
	Z      int    `json:"z"`
	UVLock bool   `json:"uvlock"`
}

type blockstateFile struct {
	Variants  map[string]json.RawMessage `json:"variants"`
	Multipart []struct {
		When  json.RawMessage `json:"when"`
		Apply json.RawMessage `json:"apply"`
	} `json:"multipart"`
}

type modelElementFace struct {
	UV        *[4]float64 `json:"uv"`
	Texture   string      `json:"texture"`
	Cullface  string      `json:"cullface"`
	Rotation  int         `json:"rotation"`
	TintIndex *int        `json:"tintindex"`
}

type modelElementRotation struct {
	Origin  [3]float64 `json:"origin"`
	Axis    string     `json:"axis"`
	Angle   float64    `json:"angle"`
	Rescale bool       `json:"rescale"`
}

type modelElement struct {
	From     [3]float64                  `json:"from"`
	To       [3]float64                  `json:"to"`
	Rotation *modelElementRotation       `json:"rotation"`
	Shade    *bool                       `json:"shade"`
	Faces    map[string]modelElementFace `json:"faces"`
}

type modelFile struct {
	Parent           string                     `json:"parent"`
	AmbientOcclusion *bool                      `json:"ambientocclusion"`
	Textures         map[string]json.RawMessage `json:"textures"`
	Elements         []modelElement             `json:"elements"`
}

type resolvedModel struct {
	AO               bool
	ForceTranslucent bool
	Textures         map[string]string
	Elements         []modelElement
}

// Output schema for dashboard/static/mc/vanilla_models.json
// Face format:
// [tileIdx, tintInt(0xRRGGBB or -1), cullDir(-1..5), nx, ny, nz,
//
//	x0,y0,z0,u0,v0, x1,y1,z1,u1,v1, x2,y2,z2,u2,v2, x3,y3,z3,u3,v3]
type bakedModel struct {
	Kind     int   `json:"k"`            // 1=full opaque occluder, 2=non-occluding
	Alpha    int   `json:"a"`            // 0=opaque, 1=cutout, 2=translucent
	Fluid    int   `json:"fl,omitempty"` // 1=water/bubble_column, 2=lava
	Emissive int   `json:"e,omitempty"`
	AO       bool  `json:"ao,omitempty"`
	FaceIDs  []int `json:"f"`
	rawFaces [][]float64
}

type outputBundle struct {
	AtlasCols  int           `json:"atlasCols"`
	AtlasRows  int           `json:"atlasRows"`
	WhiteTile  int           `json:"whiteTile"`
	StateModel []int         `json:"stateModel"`
	Faces      [][]float64   `json:"faces"`
	Models     []*bakedModel `json:"models"`
}

type blockPropMeta struct {
	FullCube      bool `json:"fullCube"`
	CanOcclude    bool `json:"canOcclude"`
	LightEmission int  `json:"lightEmission"`
}

var (
	assetsDir     string
	modelMap      = map[string]*modelFile{}
	resCache      = map[string]*resolvedModel{}
	texTiles      = map[string]int{}
	texImages     []*image.NRGBA
	texAlphaKind  []int // 0=opaque, 1=cutout (has a==0), 2=translucent (has 0<a<250)
	blockPropsMap = map[string]blockPropMeta{}
	stateLightMap = map[int]int{}
)

func cleanRef(s string) string {
	s = strings.TrimPrefix(s, "minecraft:")
	s = strings.TrimPrefix(s, "block/")
	return s
}

func loadModelFile(name string) *modelFile {
	name = cleanRef(name)
	if m, ok := modelMap[name]; ok {
		return m
	}
	p := filepath.Join(assetsDir, "minecraft", "models", "block", name+".json")
	raw, err := os.ReadFile(p)
	if err != nil {
		// Some blockstates reference models/minecraft:item/... or top-level models/
		p2 := filepath.Join(assetsDir, "minecraft", "models", strings.TrimPrefix(name, "minecraft:")+".json")
		raw, err = os.ReadFile(p2)
		if err != nil {
			modelMap[name] = nil
			return nil
		}
	}
	var mf modelFile
	if err := json.Unmarshal(raw, &mf); err != nil {
		modelMap[name] = nil
		return nil
	}
	modelMap[name] = &mf
	return &mf
}

func resolveModel(name string) *resolvedModel {
	name = cleanRef(name)
	if r, ok := resCache[name]; ok {
		return r
	}
	var chain []*modelFile
	cur := name
	seen := map[string]bool{}
	for cur != "" && !seen[cur] {
		seen[cur] = true
		mf := loadModelFile(cur)
		if mf == nil {
			break
		}
		chain = append(chain, mf)
		if mf.Parent == "" {
			break
		}
		p := strings.TrimPrefix(mf.Parent, "minecraft:")
		if strings.HasPrefix(p, "builtin/") {
			break
		}
		cur = cleanRef(p)
	}
	if len(chain) == 0 {
		resCache[name] = nil
		return nil
	}

	res := &resolvedModel{
		AO:       true,
		Textures: map[string]string{},
	}
	// Apply from root parent down to child
	for i := len(chain) - 1; i >= 0; i-- {
		mf := chain[i]
		if mf.AmbientOcclusion != nil {
			res.AO = *mf.AmbientOcclusion
		}
		for k, raw := range mf.Textures {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				res.Textures[k] = s
				continue
			}
			var obj struct {
				Sprite           string `json:"sprite"`
				ForceTranslucent bool   `json:"force_translucent"`
			}
			if json.Unmarshal(raw, &obj) == nil && obj.Sprite != "" {
				res.Textures[k] = obj.Sprite
				if obj.ForceTranslucent {
					res.ForceTranslucent = true
				}
			}
		}
		if len(mf.Elements) > 0 {
			res.Elements = mf.Elements
		}
	}
	resCache[name] = res
	return res
}

func resolveTexVar(texMap map[string]string, ref string) string {
	for step := 0; step < 8 && strings.HasPrefix(ref, "#"); step++ {
		next, ok := texMap[ref[1:]]
		if !ok {
			return ""
		}
		ref = next
	}
	if strings.HasPrefix(ref, "#") {
		return ""
	}
	return cleanRef(ref)
}

// Bake official 16x16 chest top, side, and front-with-latch tiles from textures/entity/chest/{normal,trapped,ender}.png
func getChestTiles(kind string) (topTile, sideTile, frontTile int) {
	prefix := "__chest_" + kind + "_"
	if t, ok := texTiles[prefix+"top"]; ok {
		return t, texTiles[prefix+"side"], texTiles[prefix+"front"]
	}
	p := filepath.Join(assetsDir, "minecraft", "textures", "entity", "chest", kind+".png")
	f, err := os.Open(p)
	if err != nil {
		fb := getOrAddTexture("oak_planks")
		return fb, fb, fb
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		fb := getOrAddTexture("oak_planks")
		return fb, fb, fb
	}
	px := func(sx, sy int) color.NRGBA {
		r, g, bl, a := img.At(sx, sy).RGBA()
		return color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8), uint8(a >> 8)}
	}

	topImg := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	sideImg := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	frontImg := image.NewNRGBA(image.Rect(0, 0, 16, 16))

	for y := 0; y < 14; y++ {
		for x := 0; x < 14; x++ {
			// Chest lid top in 64x64 chest sheet: (28..41, 0..13)
			topImg.SetNRGBA(x+1, y+1, px(28+x, y))
			// Side & Front: top 5 rows from lid (y=14..18, flipped in 1.15+), bottom 9 rows from base (y=33..41)
			var sc, fc color.NRGBA
			if y < 5 {
				sc = px(14+x, 18-y)
				fc = px(42+x, 18-y)
			} else {
				by := y - 5
				sc = px(14+x, 33+by)
				fc = px(42+x, 33+by)
			}
			sideImg.SetNRGBA(x+1, y+1, sc)
			frontImg.SetNRGBA(x+1, y+1, fc)
		}
	}
	// Overlay iconic silver latch (2x4 at (1..2, 1..4) in sheet) onto center of frontImg
	for ly := 0; ly < 4; ly++ {
		for lx := 0; lx < 2; lx++ {
			frontImg.SetNRGBA(7+lx, 3+ly, px(1+lx, 1+ly))
		}
	}

	add := func(k string, im *image.NRGBA) int {
		id := len(texImages)
		texImages = append(texImages, im)
		texAlphaKind = append(texAlphaKind, 0)
		texTiles[k] = id
		return id
	}
	return add(prefix+"top", topImg), add(prefix+"side", sideImg), add(prefix+"front", frontImg)
}

func getCompositedGrassSideTile() int {
	const key = "__grass_block_side_tinted"
	if idx, ok := texTiles[key]; ok {
		return idx
	}
	baseIdx := getOrAddTexture("grass_block_side")
	overIdx := getOrAddTexture("grass_block_side_overlay")
	if baseIdx < 0 || overIdx < 0 {
		return baseIdx
	}
	baseImg := texImages[baseIdx]
	overImg := texImages[overIdx]
	out := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	// Lush Plains grass tint #7cbd56
	tr, tg, tb := 0x7c, 0xbd, 0x56
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			bc := baseImg.NRGBAAt(x, y)
			oc := overImg.NRGBAAt(x, y)
			if oc.A > 16 {
				or := (int(oc.R) * tr) / 255
				og := (int(oc.G) * tg) / 255
				ob := (int(oc.B) * tb) / 255
				a := int(oc.A)
				r := (or*a + int(bc.R)*(255-a)) / 255
				g := (og*a + int(bc.G)*(255-a)) / 255
				bl := (ob*a + int(bc.B)*(255-a)) / 255
				out.SetNRGBA(x, y, color.NRGBA{uint8(r), uint8(g), uint8(bl), 255})
			} else {
				out.SetNRGBA(x, y, bc)
			}
		}
	}
	idx := len(texImages)
	texImages = append(texImages, out)
	texAlphaKind = append(texAlphaKind, 0)
	texTiles[key] = idx
	return idx
}

func classifyTileAlpha(tile *image.NRGBA) int {
	hasZero := false
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			a := tile.NRGBAAt(x, y).A
			if a > 0 && a < 250 {
				return 2
			}
			if a == 0 {
				hasZero = true
			}
		}
	}
	if hasZero {
		return 1
	}
	return 0
}

func getOrAddTexture(texName string) int {
	if texName == "" {
		return -1
	}
	if idx, ok := texTiles[texName]; ok {
		return idx
	}
	p := filepath.Join(assetsDir, "minecraft", "textures", "block", texName+".png")
	f, err := os.Open(p)
	if err != nil {
		texTiles[texName] = -1
		return -1
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		texTiles[texName] = -1
		return -1
	}
	// Crop top 16x16 frame (handles animated strips like water_still 16x512, fire, lantern, etc.)
	b := img.Bounds()
	tile := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		sy := b.Min.Y + (y % b.Dy())
		for x := 0; x < 16; x++ {
			sx := b.Min.X + (x % b.Dx())
			r, g, bl, a := img.At(sx, sy).RGBA()
			tile.SetNRGBA(x, y, color.NRGBA{uint8(r >> 8), uint8(g >> 8), uint8(bl >> 8), uint8(a >> 8)})
		}
	}
	idx := len(texImages)
	texImages = append(texImages, tile)
	texAlphaKind = append(texAlphaKind, classifyTileAlpha(tile))
	texTiles[texName] = idx
	return idx
}

func parseApplyFirst(raw json.RawMessage) (variantApply, bool) {
	if len(raw) == 0 {
		return variantApply{}, false
	}
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		var arr []variantApply
		if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
			return arr[0], true
		}
		return variantApply{}, false
	}
	var va variantApply
	if err := json.Unmarshal(raw, &va); err == nil && va.Model != "" {
		return va, true
	}
	return variantApply{}, false
}

func matchVariantKey(key string, props map[string]string) bool {
	if key == "" {
		return true
	}
	for _, part := range strings.Split(key, ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		if props[kv[0]] != kv[1] {
			return false
		}
	}
	return true
}

func matchMultipartCond(raw json.RawMessage, props map[string]string) bool {
	if len(raw) == 0 {
		return true
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return false
	}
	if orRaw, ok := m["OR"]; ok {
		var subs []json.RawMessage
		if err := json.Unmarshal(orRaw, &subs); err != nil {
			return false
		}
		for _, s := range subs {
			if matchMultipartCond(s, props) {
				return true
			}
		}
		return false
	}
	if andRaw, ok := m["AND"]; ok {
		var subs []json.RawMessage
		if err := json.Unmarshal(andRaw, &subs); err != nil {
			return false
		}
		for _, s := range subs {
			if !matchMultipartCond(s, props) {
				return false
			}
		}
		return true
	}
	for k, vRaw := range m {
		var valStr string
		if err := json.Unmarshal(vRaw, &valStr); err != nil {
			var b bool
			if err2 := json.Unmarshal(vRaw, &b); err2 == nil {
				valStr = strconv.FormatBool(b)
			} else {
				continue
			}
		}
		actual := props[k]
		matched := false
		for _, opt := range strings.Split(valStr, "|") {
			if actual == opt {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// Direction indices matching viewer.js: 0=up(+Y), 1=down(-Y), 2=south(+Z), 3=north(-Z), 4=east(+X), 5=west(-X)
func dirToIndex(d string) int {
	switch d {
	case "up":
		return 0
	case "down":
		return 1
	case "south":
		return 2
	case "north":
		return 3
	case "east":
		return 4
	case "west":
		return 5
	}
	return -1
}

func rotateVecElement(p [3]float64, rot *modelElementRotation) [3]float64 {
	if rot == nil || rot.Angle == 0 {
		return p
	}
	rad := rot.Angle * math.Pi / 180.0
	c, s := math.Cos(rad), math.Sin(rad)
	dx := p[0] - rot.Origin[0]
	dy := p[1] - rot.Origin[1]
	dz := p[2] - rot.Origin[2]
	scale := 1.0
	if rot.Rescale {
		if mc := math.Cos(math.Abs(rad)); mc > 1e-4 {
			scale = 1.0 / mc
		}
	}
	switch rot.Axis {
	case "x":
		ny := (dy*c - dz*s) * scale
		nz := (dy*s + dz*c) * scale
		return [3]float64{p[0], rot.Origin[1] + ny, rot.Origin[2] + nz}
	case "y":
		nx := (dx*c + dz*s) * scale
		nz := (-dx*s + dz*c) * scale
		return [3]float64{rot.Origin[0] + nx, p[1], rot.Origin[2] + nz}
	case "z":
		nx := (dx*c - dy*s) * scale
		ny := (dx*s + dy*c) * scale
		return [3]float64{rot.Origin[0] + nx, rot.Origin[1] + ny, p[2]}
	}
	return p
}

// Blockstate rotation around (8,8,8): apply X (step of 90: dy'=dz, dz'=-dy) then Y (step of 90: dx'=-dz, dz'=dx)
func rotateBlockstatePos(p [3]float64, rx, ry int) [3]float64 {
	dx, dy, dz := p[0]-8, p[1]-8, p[2]-8
	sx := ((rx % 360) + 360) % 360 / 90
	for i := 0; i < sx; i++ {
		dy, dz = dz, -dy
	}
	sy := ((ry % 360) + 360) % 360 / 90
	for i := 0; i < sy; i++ {
		dx, dz = -dz, dx
	}
	return [3]float64{dx + 8, dy + 8, dz + 8}
}

func rotateBlockstateVec(v [3]float64, rx, ry int) [3]float64 {
	dx, dy, dz := v[0], v[1], v[2]
	sx := ((rx % 360) + 360) % 360 / 90
	for i := 0; i < sx; i++ {
		dy, dz = dz, -dy
	}
	sy := ((ry % 360) + 360) % 360 / 90
	for i := 0; i < sy; i++ {
		dx, dz = -dz, dx
	}
	return [3]float64{dx, dy, dz}
}

func vecToDirIdx(n [3]float64) int {
	if n[1] > 0.9 {
		return 0
	}
	if n[1] < -0.9 {
		return 1
	}
	if n[2] > 0.9 {
		return 2
	}
	if n[2] < -0.9 {
		return 3
	}
	if n[0] > 0.9 {
		return 4
	}
	if n[0] < -0.9 {
		return 5
	}
	return -1
}

func defaultFaceUV(face string, from, to [3]float64) [4]float64 {
	x1, y1, z1 := from[0], from[1], from[2]
	x2, y2, z2 := to[0], to[1], to[2]
	switch face {
	case "up":
		return [4]float64{x1, z1, x2, z2}
	case "down":
		return [4]float64{x1, 16 - z2, x2, 16 - z1}
	case "north":
		return [4]float64{16 - x2, 16 - y2, 16 - x1, 16 - y1}
	case "south":
		return [4]float64{x1, 16 - y2, x2, 16 - y1}
	case "west":
		return [4]float64{z1, 16 - y2, z2, 16 - y1}
	case "east":
		return [4]float64{16 - z2, 16 - y2, 16 - z1, 16 - y1}
	}
	return [4]float64{0, 0, 16, 16}
}

func projectUVLock(dirIdx int, p [3]float64) [2]float64 {
	x, y, z := p[0], p[1], p[2]
	switch dirIdx {
	case 0: // up
		return [2]float64{x, z}
	case 1: // down
		return [2]float64{x, 16 - z}
	case 2: // south
		return [2]float64{x, 16 - y}
	case 3: // north
		return [2]float64{16 - x, 16 - y}
	case 4: // east
		return [2]float64{16 - z, 16 - y}
	case 5: // west
		return [2]float64{z, 16 - y}
	}
	return [2]float64{0, 0}
}

func blockTintHex(block string, tintIdx *int) int {
	if tintIdx == nil || *tintIdx < 0 {
		return -1
	}
	switch {
	case block == "birch_leaves":
		return 0x80a755
	case block == "spruce_leaves":
		return 0x619961
	case block == "lily_pad":
		return 0x208030
	case strings.HasSuffix(block, "_leaves") || block == "vine":
		return 0x71b548
	case block == "water" || block == "bubble_column" || block == "water_cauldron":
		return 0x3f76e4
	case block == "redstone_wire":
		return 0xaa1800
	default:
		// Plains grass / fern / sugar_cane / stem tint
		return 0x7cbd56
	}
}

func classifyAlpha(block string) int {
	if block == "water" || block == "bubble_column" || strings.HasSuffix(block, "_stained_glass") ||
		strings.HasSuffix(block, "_stained_glass_pane") || block == "ice" || block == "frosted_ice" ||
		block == "brittle_ice" || block == "slime_block" || block == "honey_block" ||
		block == "nether_portal" || block == "tinted_glass" {
		return 2
	}
	if block == "glass" || block == "glass_pane" || block == "iron_bars" || block == "copper_bars" ||
		strings.HasSuffix(block, "_leaves") || strings.HasSuffix(block, "_door") ||
		strings.HasSuffix(block, "_trapdoor") || strings.HasSuffix(block, "_sapling") ||
		strings.Contains(block, "grass") || strings.Contains(block, "fern") ||
		strings.Contains(block, "torch") || strings.Contains(block, "lantern") ||
		strings.Contains(block, "rail") || strings.Contains(block, "tulip") ||
		strings.Contains(block, "orchid") || strings.Contains(block, "daisy") ||
		strings.Contains(block, "bush") || strings.Contains(block, "vine") ||
		strings.Contains(block, "mushroom") || strings.Contains(block, "coral") ||
		strings.Contains(block, "amethyst") || strings.Contains(block, "campfire") ||
		block == "sugar_cane" || block == "wheat" || block == "carrots" || block == "potatoes" ||
		block == "beetroots" || block == "dandelion" || block == "poppy" || block == "cornflower" ||
		block == "allium" || block == "azure_bluet" || block == "lily_of_the_valley" ||
		block == "sunflower" || block == "lilac" || block == "peony" || block == "rose_bush" ||
		block == "ladder" || block == "scaffolding" || block == "cobweb" || block == "chain" ||
		block == "bamboo" || block == "cactus" || block == "kelp" || block == "kelp_plant" ||
		block == "seagrass" || block == "tall_seagrass" || block == "lily_pad" || block == "fire" ||
		block == "soul_fire" || block == "spawner" || block == "brewing_stand" || block == "hopper" ||
		block == "redstone_wire" || block == "repeater" || block == "comparator" ||
		block == "melon_stem" || block == "pumpkin_stem" || block == "sweet_berry_bush" {
		return 1
	}
	return 0
}

func blockEmissive(block string, props map[string]string) int {
	if lit, ok := props["lit"]; ok && lit == "false" {
		return 0
	}
	switch {
	case block == "lava" || block == "glowstone" || block == "sea_lantern" || block == "shroomlight" ||
		block == "jack_o_lantern" || strings.HasSuffix(block, "_froglight") || block == "beacon" ||
		block == "end_rod" || block == "fire" || block == "lantern" || block == "campfire":
		return 15
	case block == "torch" || block == "wall_torch":
		return 14
	case block == "furnace" || block == "blast_furnace" || block == "smoker":
		if props["lit"] == "true" {
			return 13
		}
	case block == "soul_torch" || block == "soul_wall_torch" || block == "soul_lantern" ||
		block == "soul_campfire" || block == "soul_fire" || block == "crying_obsidian" || block == "nether_portal":
		return 10
	case block == "redstone_torch" || block == "redstone_wall_torch" || block == "ender_chest" ||
		block == "amethyst_cluster" || block == "magma_block":
		return 7
	}
	return 0
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

func emitCuboidFaces(from, to [3]float64, tile int, tint int, cull bool) [][]float64 {
	var out [][]float64
	dirs := []string{"up", "down", "south", "north", "east", "west"}
	for _, d := range dirs {
		uv := defaultFaceUV(d, from, to)
		cullDir := -1
		if cull {
			cullDir = dirToIndex(d)
		}
		out = append(out, buildRawQuad(d, from, to, uv, 0, nil, 0, 0, false, tile, tint, cullDir, 0))
	}
	return out
}

func buildRawQuad(
	faceName string,
	from, to [3]float64,
	uv [4]float64,
	uvRot int,
	elRot *modelElementRotation,
	bsX, bsY int,
	uvLock bool,
	tile int,
	tint int,
	cullDir int,
	normalEps float64,
) []float64 {
	x1, y1, z1 := from[0], from[1], from[2]
	x2, y2, z2 := to[0], to[1], to[2]
	var corners [4][3]float64
	var baseNorm [3]float64
	switch faceName {
	case "up":
		corners = [4][3]float64{{x1, y2, z1}, {x1, y2, z2}, {x2, y2, z2}, {x2, y2, z1}}
		baseNorm = [3]float64{0, 1, 0}
	case "down":
		corners = [4][3]float64{{x1, y1, z2}, {x1, y1, z1}, {x2, y1, z1}, {x2, y1, z2}}
		baseNorm = [3]float64{0, -1, 0}
	case "south":
		corners = [4][3]float64{{x1, y2, z2}, {x1, y1, z2}, {x2, y1, z2}, {x2, y2, z2}}
		baseNorm = [3]float64{0, 0, 1}
	case "north":
		corners = [4][3]float64{{x2, y2, z1}, {x2, y1, z1}, {x1, y1, z1}, {x1, y2, z1}}
		baseNorm = [3]float64{0, 0, -1}
	case "east":
		corners = [4][3]float64{{x2, y2, z2}, {x2, y1, z2}, {x2, y1, z1}, {x2, y2, z1}}
		baseNorm = [3]float64{1, 0, 0}
	case "west":
		corners = [4][3]float64{{x1, y2, z1}, {x1, y1, z1}, {x1, y1, z2}, {x1, y2, z2}}
		baseNorm = [3]float64{-1, 0, 0}
	}

	u1, v1, u2, v2 := uv[0], uv[1], uv[2], uv[3]
	uvs := [4][2]float64{{u1, v1}, {u1, v2}, {u2, v2}, {u2, v1}}
	rotSteps := ((uvRot % 360) + 360) % 360 / 90
	for i := 0; i < rotSteps; i++ {
		uvs = [4][2]float64{uvs[3], uvs[0], uvs[1], uvs[2]}
	}

	// Transform vertices & normal
	for i := 0; i < 4; i++ {
		p := rotateVecElement(corners[i], elRot)
		p = rotateBlockstatePos(p, bsX, bsY)
		corners[i] = p
	}
	norm := baseNorm
	if elRot != nil && elRot.Angle != 0 {
		zeroOrig := &modelElementRotation{Axis: elRot.Axis, Angle: elRot.Angle}
		norm = rotateVecElement(norm, zeroOrig)
	}
	norm = rotateBlockstateVec(norm, bsX, bsY)
	nLen := math.Hypot(math.Hypot(norm[0], norm[1]), norm[2])
	if nLen > 1e-6 {
		norm[0] /= nLen
		norm[1] /= nLen
		norm[2] /= nLen
	}

	if uvLock && (bsX != 0 || bsY != 0) && (elRot == nil || elRot.Angle == 0) {
		dIdx := vecToDirIdx(norm)
		if dIdx >= 0 {
			for i := 0; i < 4; i++ {
				uvs[i] = projectUVLock(dIdx, corners[i])
			}
		}
	}

	rec := make([]float64, 0, 26)
	rec = append(rec, float64(tile), float64(tint), float64(cullDir), round4(norm[0]), round4(norm[1]), round4(norm[2]))
	for i := 0; i < 4; i++ {
		px := corners[i][0]/16.0 + norm[0]*normalEps
		py := corners[i][1]/16.0 + norm[1]*normalEps
		pz := corners[i][2]/16.0 + norm[2]*normalEps
		rec = append(rec, round4(px), round4(py), round4(pz), round4(uvs[i][0]), round4(uvs[i][1]))
	}
	return rec
}

var woolColors = map[string]int{
	"white": 0xe9ecec, "orange": 0xf07613, "magenta": 0xbd44b3, "light_blue": 0x3aaafd,
	"yellow": 0xf8c627, "lime": 0x70b919, "pink": 0xed8dac, "gray": 0x3e4447,
	"light_gray": 0x8e8e86, "cyan": 0x158991, "purple": 0x792aac, "blue": 0x35399d,
	"brown": 0x724728, "green": 0x546d1b, "red": 0xa12722, "black": 0x141519,
}

func buildSpecialBlock(block string, props map[string]string) *bakedModel {
	switch {
	case block == "air" || block == "cave_air" || block == "void_air" || block == "barrier" ||
		block == "light" || block == "structure_void" || block == "moving_piston":
		return nil

	case block == "grass_block" && props["snowy"] != "true":
		topTile := getOrAddTexture("grass_block_top")
		botTile := getOrAddTexture("dirt")
		sideTile := getCompositedGrassSideTile()
		var faces [][]float64
		faces = append(faces, buildRawQuad("up", [3]float64{0, 0, 0}, [3]float64{16, 16, 16}, [4]float64{0, 0, 16, 16}, 0, nil, 0, 0, false, topTile, 0x7cbd56, 0, 0))
		faces = append(faces, buildRawQuad("down", [3]float64{0, 0, 0}, [3]float64{16, 16, 16}, [4]float64{0, 0, 16, 16}, 0, nil, 0, 0, false, botTile, -1, 1, 0))
		for _, d := range []string{"south", "north", "east", "west"} {
			faces = append(faces, buildRawQuad(d, [3]float64{0, 0, 0}, [3]float64{16, 16, 16}, [4]float64{0, 0, 16, 16}, 0, nil, 0, 0, false, sideTile, -1, dirToIndex(d), 0))
		}
		return &bakedModel{Kind: 1, Alpha: 0, AO: true, rawFaces: faces}

	case block == "water" || block == "lava" || block == "bubble_column":
		lvl, _ := strconv.Atoi(props["level"])
		h := 14.2
		if lvl >= 1 && lvl <= 7 {
			h = float64(8-lvl) * 2.0
		} else if lvl >= 8 {
			h = 16.0
		}
		if block == "lava" {
			tile := getOrAddTexture("lava_still")
			return &bakedModel{
				Kind:     2,
				Alpha:    0,
				Fluid:    2,
				Emissive: 15,
				AO:       false,
				rawFaces: emitCuboidFaces([3]float64{0, 0, 0}, [3]float64{16, h, 16}, tile, -1, true),
			}
		}
		tile := getOrAddTexture("water_still")
		return &bakedModel{
			Kind:     2,
			Alpha:    2,
			Fluid:    1,
			AO:       false,
			rawFaces: emitCuboidFaces([3]float64{0, 0, 0}, [3]float64{16, h, 16}, tile, 0x3f76e4, true),
		}

	case block == "chest" || block == "trapped_chest" || block == "ender_chest" ||
		block == "copper_chest" || strings.HasSuffix(block, "_copper_chest"):
		kind := "normal"
		emissive := 0
		if block == "trapped_chest" {
			kind = "trapped"
		} else if block == "ender_chest" {
			kind = "ender"
			emissive = 7
		} else if block == "copper_chest" || strings.HasSuffix(block, "_copper_chest") {
			cBase := strings.TrimPrefix(block, "waxed_")
			switch cBase {
			case "exposed_copper_chest":
				kind = "copper_exposed"
			case "weathered_copper_chest":
				kind = "copper_weathered"
			case "oxidized_copper_chest":
				kind = "copper_oxidized"
			default:
				kind = "copper"
			}
		}
		topT, sideT, frontT := getChestTiles(kind)
		ry := 0
		switch props["facing"] {
		case "south":
			ry = 0
		case "west":
			ry = 90
		case "north":
			ry = 180
		case "east":
			ry = 270
		}
		from, to := [3]float64{1, 0, 1}, [3]float64{15, 14, 15}
		uv := [4]float64{1, 1, 15, 15}
		var faces [][]float64
		faces = append(faces, buildRawQuad("up", from, to, uv, 0, nil, 0, ry, false, topT, -1, -1, 0))
		faces = append(faces, buildRawQuad("down", from, to, uv, 0, nil, 0, ry, false, topT, -1, -1, 0))
		faces = append(faces, buildRawQuad("south", from, to, uv, 0, nil, 0, ry, false, frontT, -1, -1, 0))
		faces = append(faces, buildRawQuad("north", from, to, uv, 0, nil, 0, ry, false, sideT, -1, -1, 0))
		faces = append(faces, buildRawQuad("east", from, to, uv, 0, nil, 0, ry, false, sideT, -1, -1, 0))
		faces = append(faces, buildRawQuad("west", from, to, uv, 0, nil, 0, ry, false, sideT, -1, -1, 0))
		return &bakedModel{Kind: 2, Alpha: 0, Emissive: emissive, AO: true, rawFaces: faces}

	case strings.HasSuffix(block, "_bed"):
		colName := strings.TrimSuffix(block, "_bed")
		colHex, ok := woolColors[colName]
		if !ok {
			colHex = 0xa12722
		}
		planksTile := getOrAddTexture("oak_planks")
		woolTile := getOrAddTexture(colName + "_wool")
		if woolTile < 0 {
			woolTile = getOrAddTexture("white_wool")
		} else {
			colHex = -1
		}
		var faces [][]float64
		faces = append(faces, emitCuboidFaces([3]float64{0, 3, 0}, [3]float64{16, 9, 16}, woolTile, colHex, false)...)
		faces = append(faces, emitCuboidFaces([3]float64{0, 0, 0}, [3]float64{3, 3, 3}, planksTile, -1, false)...)
		faces = append(faces, emitCuboidFaces([3]float64{13, 0, 0}, [3]float64{16, 3, 3}, planksTile, -1, false)...)
		faces = append(faces, emitCuboidFaces([3]float64{0, 0, 13}, [3]float64{3, 3, 16}, planksTile, -1, false)...)
		faces = append(faces, emitCuboidFaces([3]float64{13, 0, 13}, [3]float64{16, 3, 16}, planksTile, -1, false)...)
		return &bakedModel{Kind: 2, Alpha: 0, AO: true, rawFaces: faces}

	case strings.HasSuffix(block, "_wall_sign"):
		base := strings.TrimSuffix(block, "_wall_sign")
		tile := getOrAddTexture(base + "_planks")
		if tile < 0 {
			tile = getOrAddTexture("oak_planks")
		}
		ry := 0
		switch props["facing"] {
		case "south":
			ry = 0
		case "west":
			ry = 90
		case "north":
			ry = 180
		case "east":
			ry = 270
		}
		var faces [][]float64
		for _, d := range []string{"up", "down", "south", "north", "east", "west"} {
			from, to := [3]float64{0, 4.5, 0}, [3]float64{16, 12.5, 2}
			faces = append(faces, buildRawQuad(d, from, to, defaultFaceUV(d, from, to), 0, nil, 0, ry, false, tile, -1, -1, 0))
		}
		return &bakedModel{Kind: 2, Alpha: 0, AO: false, rawFaces: faces}

	case strings.HasSuffix(block, "_sign") || strings.HasSuffix(block, "_hanging_sign"):
		base := strings.TrimSuffix(strings.TrimSuffix(block, "_hanging_sign"), "_sign")
		base = strings.TrimSuffix(base, "_wall")
		tile := getOrAddTexture(base + "_planks")
		if tile < 0 {
			tile = getOrAddTexture("oak_planks")
		}
		var faces [][]float64
		faces = append(faces, emitCuboidFaces([3]float64{7, 0, 7}, [3]float64{9, 9, 9}, tile, -1, false)...)
		faces = append(faces, emitCuboidFaces([3]float64{0, 9, 7}, [3]float64{16, 16, 9}, tile, -1, false)...)
		return &bakedModel{Kind: 2, Alpha: 0, AO: false, rawFaces: faces}
	}
	return nil
}

func bakeBlockState(block string, stateID int, props map[string]string, bsCache map[string]*blockstateFile) *bakedModel {
	if sp := buildSpecialBlock(block, props); sp != nil || block == "air" || block == "cave_air" ||
		block == "void_air" || block == "barrier" || block == "light" || block == "structure_void" || block == "moving_piston" {
		if sp != nil && len(stateLightMap) > 0 {
			sp.Emissive = stateLightMap[stateID]
		}
		return sp
	}

	bs, ok := bsCache[block]
	if !ok {
		p := filepath.Join(assetsDir, "minecraft", "blockstates", block+".json")
		raw, err := os.ReadFile(p)
		if err == nil {
			var parsed blockstateFile
			if json.Unmarshal(raw, &parsed) == nil {
				bs = &parsed
			}
		}
		bsCache[block] = bs
	}

	var applies []variantApply
	if bs != nil {
		if len(bs.Variants) > 0 {
			// Deterministic key order
			keys := make([]string, 0, len(bs.Variants))
			for k := range bs.Variants {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if matchVariantKey(k, props) {
					if va, ok := parseApplyFirst(bs.Variants[k]); ok {
						applies = append(applies, va)
						break
					}
				}
			}
		} else if len(bs.Multipart) > 0 {
			for _, mp := range bs.Multipart {
				if matchMultipartCond(mp.When, props) {
					if va, ok := parseApplyFirst(mp.Apply); ok {
						applies = append(applies, va)
					}
				}
			}
		}
	}

	var faces [][]float64
	ao := true
	isFullOpaqueCube := false
	forceTranslucent := false

	// Track occupied boundary planes to prevent coplanar overlay Z-fighting (e.g. grass_block_side_overlay)
	boundaryPlanes := [6]int{}

	for _, ap := range applies {
		rm := resolveModel(ap.Model)
		if rm == nil || len(rm.Elements) == 0 {
			continue
		}
		if !rm.AO {
			ao = false
		}
		if rm.ForceTranslucent {
			forceTranslucent = true
		}
		if len(applies) == 1 && len(rm.Elements) == 1 {
			el := rm.Elements[0]
			if el.Rotation == nil && el.From == [3]float64{0, 0, 0} && el.To == [3]float64{16, 16, 16} && len(el.Faces) == 6 {
				isFullOpaqueCube = true
			}
		}
		// grass_block (2 elements) & chiseled_bookshelf (multipart) are still full opaque occluders!
		if block == "grass_block" || block == "chiseled_bookshelf" {
			isFullOpaqueCube = true
		}

		faceOrder := []string{"up", "down", "south", "north", "east", "west"}
		for _, el := range rm.Elements {
			for _, fName := range faceOrder {
				fDef, exists := el.Faces[fName]
				if !exists {
					continue
				}
				texName := resolveTexVar(rm.Textures, fDef.Texture)
				tile := getOrAddTexture(texName)
				if tile < 0 {
					continue
				}
				uv := defaultFaceUV(fName, el.From, el.To)
				if fDef.UV != nil {
					uv = *fDef.UV
				}
				cullDir := -1
				if fDef.Cullface != "" {
					if cd := dirToIndex(fDef.Cullface); cd >= 0 {
						rotVec := rotateBlockstateVec(dirVec(cd), ap.X, ap.Y)
						cullDir = vecToDirIdx(rotVec)
					}
				}
				eps := 0.0
				if cullDir >= 0 {
					if boundaryPlanes[cullDir] > 0 {
						eps = 0.0015 * float64(boundaryPlanes[cullDir])
					}
					boundaryPlanes[cullDir]++
				}
				tint := blockTintHex(block, fDef.TintIndex)
				q := buildRawQuad(fName, el.From, el.To, uv, fDef.Rotation, el.Rotation, ap.X, ap.Y, ap.UVLock, tile, tint, cullDir, eps)
				faces = append(faces, q)
			}
		}
	}

	if len(faces) == 0 {
		// Fallback for chest/banner/skull/etc. without JSON elements
		tile := getOrAddTexture(block)
		if tile < 0 {
			tile = getOrAddTexture("stone")
		}
		faces = emitCuboidFaces([3]float64{2, 0, 2}, [3]float64{14, 12, 14}, tile, -1, false)
		isFullOpaqueCube = false
	}

	// Pure data-driven alpha classification from MC 26.4.1 model force_translucent + actual PNG pixel alpha:
	alpha := 0
	if forceTranslucent || block == "water" || block == "bubble_column" || block == "tinted_glass" || block == "nether_portal" {
		alpha = 2
	}
	if block != "grass_block" {
		for _, rf := range faces {
			if len(rf) > 0 {
				tIdx := int(rf[0])
				if tIdx >= 0 && tIdx < len(texAlphaKind) && texAlphaKind[tIdx] > alpha {
					alpha = texAlphaKind[tIdx]
				}
			}
		}
	}
	if bp, ok := blockPropsMap[block]; ok {
		if !bp.CanOcclude {
			isFullOpaqueCube = false
		}
	}
	if alpha != 0 {
		isFullOpaqueCube = false
	}
	kind := 2
	if isFullOpaqueCube {
		kind = 1
	}

	emissive := blockEmissive(block, props)
	if len(stateLightMap) > 0 {
		if le, ok := stateLightMap[stateID]; ok {
			emissive = le
		} else {
			emissive = 0
		}
	}

	return &bakedModel{
		Kind:     kind,
		Alpha:    alpha,
		Emissive: emissive,
		AO:       ao,
		rawFaces: faces,
	}
}

func dirVec(idx int) [3]float64 {
	switch idx {
	case 0:
		return [3]float64{0, 1, 0}
	case 1:
		return [3]float64{0, -1, 0}
	case 2:
		return [3]float64{0, 0, 1}
	case 3:
		return [3]float64{0, 0, -1}
	case 4:
		return [3]float64{1, 0, 0}
	case 5:
		return [3]float64{-1, 0, 0}
	}
	return [3]float64{0, 0, 0}
}

func main() {
	blocksPath := flag.String("blocks", "", "path to MC 26.4.1 blocks.json report")
	blocksPropsPath := flag.String("blocks-props", "", "optional path to MC 26.4.1 blocks_props.json")
	stateLightPath := flag.String("state-light", "", "optional path to MC 26.4.1 state_light.json")
	assets := flag.String("assets", "", "path to assets directory containing minecraft/{blockstates,models,textures}")
	outAtlas := flag.String("out-atlas", "", "output PNG atlas path")
	outModels := flag.String("out-models", "", "output JSON models bundle path")
	outTiles := flag.String("out-tiles", "", "optional output JSON map of texture name -> tile index")
	flag.Parse()

	if *blocksPropsPath != "" {
		if raw, err := os.ReadFile(*blocksPropsPath); err == nil {
			_ = json.Unmarshal(raw, &blockPropsMap)
		}
	}
	if *stateLightPath != "" {
		if raw, err := os.ReadFile(*stateLightPath); err == nil {
			var tmp map[string]int
			if json.Unmarshal(raw, &tmp) == nil {
				for k, v := range tmp {
					if id, err := strconv.Atoi(k); err == nil {
						stateLightMap[id] = v
					}
				}
			}
		}
	}

	if *blocksPath == "" || *assets == "" || *outAtlas == "" || *outModels == "" {
		fmt.Fprintln(os.Stderr, "usage: bakeassets -blocks blocks.json -assets ./assets -out-atlas vanilla_atlas.png -out-models vanilla_models.bin")
		os.Exit(1)
	}
	assetsDir = *assets

	rawBlocks, err := os.ReadFile(*blocksPath)
	if err != nil {
		panic(err)
	}
	var report map[string]reportBlock
	if err := json.Unmarshal(rawBlocks, &report); err != nil {
		panic(err)
	}

	maxStateID := 0
	for _, b := range report {
		for _, st := range b.States {
			if st.ID > maxStateID {
				maxStateID = st.ID
			}
		}
	}

	// Deterministic block order
	blockNames := make([]string, 0, len(report))
	for k := range report {
		blockNames = append(blockNames, k)
	}
	sort.Strings(blockNames)

	stateModel := make([]int, maxStateID+1)
	models := []*bakedModel{nil} // index 0 = air/empty
	var faceTable [][]float64
	faceDedup := map[string]int{}
	dedup := map[string]int{}
	bsCache := map[string]*blockstateFile{}

	for _, fullName := range blockNames {
		short := strings.TrimPrefix(fullName, "minecraft:")
		b := report[fullName]
		for _, st := range b.States {
			bm := bakeBlockState(short, st.ID, st.Properties, bsCache)
			if bm == nil {
				stateModel[st.ID] = 0
				continue
			}
			bm.FaceIDs = make([]int, 0, len(bm.rawFaces))
			for _, rf := range bm.rawFaces {
				fb, _ := json.Marshal(rf)
				fk := string(fb)
				fid, ok := faceDedup[fk]
				if !ok {
					fid = len(faceTable)
					faceTable = append(faceTable, rf)
					faceDedup[fk] = fid
				}
				bm.FaceIDs = append(bm.FaceIDs, fid)
			}
			bm.rawFaces = nil

			keyBytes, _ := json.Marshal(bm)
			key := string(keyBytes)
			idx, exists := dedup[key]
			if !exists {
				idx = len(models)
				models = append(models, bm)
				dedup[key] = idx
			}
			stateModel[st.ID] = idx
		}
	}

	// Pack all referenced 16x16 tiles + 1 solid white tile into a 32xN atlas
	cols := 32
	totalTiles := len(texImages) + 1 // +1 for white fallback tile
	rows := (totalTiles + cols - 1) / cols
	atlas := image.NewNRGBA(image.Rect(0, 0, cols*16, rows*16))
	for i, tile := range texImages {
		cx := (i % cols) * 16
		cy := (i / cols) * 16
		draw.Draw(atlas, image.Rect(cx, cy, cx+16, cy+16), tile, image.Point{}, draw.Src)
	}
	whiteTileIdx := len(texImages)
	wcx := (whiteTileIdx % cols) * 16
	wcy := (whiteTileIdx / cols) * 16
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			atlas.SetNRGBA(wcx+x, wcy+y, color.NRGBA{255, 255, 255, 255})
		}
	}

	if err := os.MkdirAll(filepath.Dir(*outAtlas), 0755); err != nil {
		panic(err)
	}
	af, err := os.Create(*outAtlas)
	if err != nil {
		panic(err)
	}
	if err := png.Encode(af, atlas); err != nil {
		panic(err)
	}
	_ = af.Close()

	if err := writeModelsBin(*outModels, cols, rows, whiteTileIdx, stateModel, models, faceTable); err != nil {
		panic(err)
	}

	if *outTiles != "" {
		if tf, err := os.Create(*outTiles); err == nil {
			_ = json.NewEncoder(tf).Encode(texTiles)
			_ = tf.Close()
		}
	}

	fmt.Printf("Baked %d states -> %d unique models, %d textures (%dx%d atlas) [MOMB v1 bin]\n",
		maxStateID+1, len(models), len(texImages), cols*16, rows*16)
}

// writeModelsBin emits the zero-parse MOMB v1 SoA binary format consumed directly by Zig WASM.
func writeModelsBin(path string, atlasCols, atlasRows, whiteTile int, stateModel []int, models []*bakedModel, faces [][]float64) error {
	var pal []float32
	palMap := make(map[uint32]uint16, 512)
	palIdx := func(v float64) uint16 {
		f := float32(v)
		bits := math.Float32bits(f)
		if idx, ok := palMap[bits]; ok {
			return idx
		}
		idx := uint16(len(pal))
		palMap[bits] = idx
		pal = append(pal, f)
		return idx
	}

	var vertCh [20][]uint16
	for ch := 0; ch < 20; ch++ {
		vertCh[ch] = make([]uint16, len(faces))
	}
	for fi, f := range faces {
		for ch := 0; ch < 20; ch++ {
			vertCh[ch][fi] = palIdx(f[6+ch])
		}
	}

	var mff []uint16
	ks := make([]byte, len(models))
	als := make([]byte, len(models))
	fls := make([]byte, len(models))
	ems := make([]byte, len(models))
	aos := make([]byte, len(models))
	flens := make([]uint16, len(models))
	for i, m := range models {
		if m == nil {
			continue
		}
		ks[i] = byte(m.Kind)
		als[i] = byte(m.Alpha)
		fls[i] = byte(m.Fluid)
		ems[i] = byte(m.Emissive)
		if m.AO {
			aos[i] = 1
		}
		flens[i] = uint16(len(m.FaceIDs))
		if i > 0 {
			for _, fid := range m.FaceIDs {
				mff = append(mff, uint16(fid))
			}
		}
	}

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	if _, err := f.Write([]byte("MOMB")); err != nil {
		return err
	}
	hdr := [9]uint32{
		1,
		uint32(atlasCols),
		uint32(atlasRows),
		uint32(int32(whiteTile)),
		uint32(len(stateModel)),
		uint32(len(models)),
		uint32(len(faces)),
		uint32(len(mff)),
		uint32(len(pal)),
	}
	if err := binary.Write(f, binary.LittleEndian, hdr); err != nil {
		return err
	}
	stU16 := make([]uint16, len(stateModel))
	for i, v := range stateModel {
		stU16[i] = uint16(v)
	}
	if err := binary.Write(f, binary.LittleEndian, stU16); err != nil {
		return err
	}
	for _, sl := range [][]byte{ks, als, fls, ems, aos} {
		if _, err := f.Write(sl); err != nil {
			return err
		}
	}
	if err := binary.Write(f, binary.LittleEndian, flens); err != nil {
		return err
	}
	if err := binary.Write(f, binary.LittleEndian, mff); err != nil {
		return err
	}
	tiles := make([]uint16, len(faces))
	tints := make([]int32, len(faces))
	culls := make([]int8, len(faces))
	norms := make([]int8, len(faces)*3)
	for i, fc := range faces {
		tiles[i] = uint16(fc[0])
		tints[i] = int32(fc[1])
		culls[i] = int8(fc[2])
		for c := 0; c < 3; c++ {
			v := math.Round(fc[3+c] * 127.0)
			if v > 127 {
				v = 127
			} else if v < -127 {
				v = -127
			}
			norms[i*3+c] = int8(v)
		}
	}
	if err := binary.Write(f, binary.LittleEndian, tiles); err != nil {
		return err
	}
	if err := binary.Write(f, binary.LittleEndian, tints); err != nil {
		return err
	}
	if err := binary.Write(f, binary.LittleEndian, culls); err != nil {
		return err
	}
	if err := binary.Write(f, binary.LittleEndian, norms); err != nil {
		return err
	}
	if err := binary.Write(f, binary.LittleEndian, pal); err != nil {
		return err
	}
	for ch := 0; ch < 20; ch++ {
		if err := binary.Write(f, binary.LittleEndian, vertCh[ch]); err != nil {
			return err
		}
	}
	return nil
}
