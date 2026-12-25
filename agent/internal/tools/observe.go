package tools

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

var interestingBlockKeywords = []string{
	"chest", "barrel", "bed", "crafting_table", "furnace", "blast_furnace",
	"smoker", "enchanting_table", "anvil", "bell", "composter", "lectern",
	"lever", "button", "cauldron", "sign",
	"sugar_cane", "melon", "wheat", "carrots", "potatoes", "nether_portal",
}

// relativeDirection returns the 8-way direction of (dx, dz) relative to botYawDeg (Minecraft yaw in degrees).
func relativeDirection(botYawDeg float32, dx, dz float64) string {
	targetYawDeg := -math.Atan2(dx, dz) * 180.0 / math.Pi
	diff := math.Mod(targetYawDeg-float64(botYawDeg), 360.0)
	if diff > 180 {
		diff -= 360
	}
	if diff < -180 {
		diff += 360
	}
	switch {
	case diff >= -22.5 && diff < 22.5:
		return "front"
	case diff >= 22.5 && diff < 67.5:
		return "front_right"
	case diff >= 67.5 && diff < 112.5:
		return "right"
	case diff >= 112.5 && diff < 157.5:
		return "back_right"
	case diff >= -67.5 && diff < -22.5:
		return "front_left"
	case diff >= -112.5 && diff < -67.5:
		return "left"
	case diff >= -157.5 && diff < -112.5:
		return "back_left"
	default:
		return "back"
	}
}

type terrainSample struct {
	Dir     string `json:"dir"`
	X       int    `json:"x"`
	Z       int    `json:"z"`
	Surface string `json:"surface,omitempty"`
	Rise    int    `json:"rise,omitempty"`
	By      string `json:"by,omitempty"`
}

func (tb *Toolbox) sampleTerrain4(px, py, pz float64, yawDeg float32) []terrainSample {
	baseY := int(math.Floor(py))
	relDirs := []struct {
		name      string
		offsetDeg float64
	}{
		{"front", 0},
		{"right", 90},
		{"back", 180},
		{"left", -90},
	}
	out := make([]terrainSample, 0, 4)
	for _, d := range relDirs {
		rad := (float64(yawDeg) + d.offsetDeg) * math.Pi / 180.0
		sx := int(math.Floor(px - math.Sin(rad)*4.0))
		sz := int(math.Floor(pz + math.Cos(rad)*4.0))

		foundY := math.MinInt
		surface := "air"
		for y := baseY + 2; y >= baseY-3; y-- {
			fl := tb.World.GetBlockName(sx, y-1, sz)
			ft := tb.World.GetBlockName(sx, y, sz)
			hd := tb.World.GetBlockName(sx, y+1, sz)
			if fl == "water" {
				foundY = y
				surface = "water"
				break
			}
			if world.IsSolid(fl) && world.IsPassable(ft) && world.IsPassable(hd) {
				foundY = y
				surface = fl
				break
			}
		}
		if foundY == math.MinInt {
			wall := tb.World.GetBlockName(sx, baseY+1, sz)
			if world.IsAir(wall) {
				wall = "wall"
			}
			out = append(out, terrainSample{Dir: d.name, X: sx, Z: sz, By: wall})
		} else {
			rise := foundY - baseY
			entry := terrainSample{Dir: d.name, X: sx, Z: sz, Surface: surface, Rise: rise}
			if surface == "water" {
				entry.By = "water"
			} else if rise > 0 {
				entry.By = "step_up"
			} else if rise <= -2 {
				entry.By = "drop"
			}
			out = append(out, entry)
		}
	}
	return out
}

type walkableWay struct {
	Dir string `json:"dir"`
	X   int    `json:"x"`
	Y   int    `json:"y"`
	Z   int    `json:"z"`
}

func (tb *Toolbox) findWalkableWays() []walkableWay {
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	tb.World.Mu.RUnlock()

	baseY := int(math.Floor(py))
	dirs := []struct {
		name      string
		offsetDeg float64
	}{
		{"front", 0},
		{"front_right", 45},
		{"right", 90},
		{"back_right", 135},
		{"back", 180},
		{"back_left", -135},
		{"left", -90},
		{"front_left", -45},
	}
	ways := make([]walkableWay, 0, 4)
	for _, d := range dirs {
		rad := (float64(yawDeg) + d.offsetDeg) * math.Pi / 180.0
		for _, dist := range []float64{4.0, 2.5} {
			sx := int(math.Floor(px - math.Sin(rad)*dist))
			sz := int(math.Floor(pz + math.Cos(rad)*dist))
			foundY := math.MinInt
			for y := baseY + 1; y >= baseY-2; y-- {
				fl := tb.World.GetBlockName(sx, y-1, sz)
				ft := tb.World.GetBlockName(sx, y, sz)
				hd := tb.World.GetBlockName(sx, y+1, sz)
				if world.IsSolid(fl) && !world.IsLiquid(fl) && world.IsPassable(ft) && !world.IsLiquid(ft) && world.IsPassable(hd) {
					foundY = y
					break
				}
			}
			if foundY != math.MinInt {
				ways = append(ways, walkableWay{Dir: d.name, X: sx, Y: foundY, Z: sz})
				break
			}
		}
		if len(ways) >= 4 {
			break
		}
	}
	return ways
}

type nearbyBlock struct {
	Name string `json:"name"`
	Dist int    `json:"dist"`
	Rise int    `json:"rise"`
	Pos  [3]int `json:"pos"`
}

func isInterestingBlock(name string) bool {
	if world.IsAir(name) {
		return false
	}
	if strings.HasSuffix(name, "_ore") || strings.HasSuffix(name, "_log") {
		return true
	}
	for _, kw := range interestingBlockKeywords {
		if strings.Contains(name, kw) {
			return true
		}
	}
	return false
}

func (tb *Toolbox) scanNearbyBlocks(radius, maxOut int) []nearbyBlock {
	if radius < 4 {
		radius = 4
	} else if radius > 16 {
		radius = 16
	}
	px, py, pz := tb.World.Pos()
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))

	type cand struct {
		name string
		pos  [3]int
		dist float64
		rise int
	}
	var cands []cand
	for dx := -radius; dx <= radius; dx++ {
		for dy := -4; dy <= 6; dy++ {
			for dz := -radius; dz <= radius; dz++ {
				x, y, z := bx+dx, by+dy, bz+dz
				name := tb.World.GetBlockName(x, y, z)
				if !isInterestingBlock(name) {
					continue
				}
				d := math.Sqrt(float64(dx*dx + dy*dy + dz*dz))
				if d <= float64(radius) {
					cands = append(cands, cand{
						name: name,
						pos:  [3]int{x, y, z},
						dist: d,
						rise: int(math.Round(float64(y) - py)),
					})
				}
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].dist < cands[j].dist })

	picked := make([]nearbyBlock, 0, maxOut)
	for _, c := range cands {
		tooClose := false
		for _, p := range picked {
			if p.Name == c.name && math.Hypot(float64(p.Pos[0]-c.pos[0]), float64(p.Pos[2]-c.pos[2])) < 3.5 {
				tooClose = true
				break
			}
		}
		if tooClose {
			continue
		}
		picked = append(picked, nearbyBlock{
			Name: c.name,
			Dist: int(math.Round(c.dist)),
			Rise: c.rise,
			Pos:  c.pos,
		})
		if len(picked) >= maxOut {
			break
		}
	}
	return picked
}

func (tb *Toolbox) nearSummary() map[string]any {
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	type nearEnt struct {
		Name string `json:"name"`
		Dist int    `json:"dist"`
		Pos  [3]int `json:"pos"`
	}
	var ents []nearEnt
	var drops []nearEnt
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID || e.TypeName == "experience_orb" {
			continue
		}
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
		if e.TypeName == "item" {
			if d <= 8 {
				dropName := e.ItemName
				if dropName == "" {
					dropName = "item"
				}
				drops = append(drops, nearEnt{
					Name: dropName,
					Dist: int(math.Round(d)),
					Pos:  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
				})
			}
			continue
		}
		if d > 12 {
			continue
		}
		name := e.TypeName
		if e.TypeName == "player" && e.PlayerName != "" {
			name = e.PlayerName
		}
		ents = append(ents, nearEnt{
			Name: name,
			Dist: int(math.Round(d)),
			Pos:  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
		})
	}
	tb.World.Mu.RUnlock()

	sort.Slice(ents, func(i, j int) bool { return ents[i].Dist < ents[j].Dist })
	if len(ents) > 3 {
		ents = ents[:3]
	}
	sort.Slice(drops, func(i, j int) bool { return drops[i].Dist < drops[j].Dist })
	if len(drops) > 4 {
		drops = drops[:4]
	}
	blocks := tb.scanNearbyBlocks(12, 3)

	out := map[string]any{}
	if len(ents) > 0 {
		out["entities"] = ents
	}
	if len(drops) > 0 {
		out["drops"] = drops
	}
	if len(blocks) > 0 {
		out["blocks"] = blocks
	}
	return out
}

func (tb *Toolbox) Observe(radius int) map[string]any {
	if !tb.World.IsInvSynced() {
		tb.syncInventoryNow()
	}
	if radius < 4 || radius > 24 {
		radius = 16
	}
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	rx, ry, rz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	hp, food := int(math.Round(float64(tb.World.Health))), tb.World.Food
	gm := tb.World.GameMode
	dim := strings.TrimPrefix(tb.World.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	dt := tb.World.DayTime
	held := tb.World.Inv[36+tb.World.HeldSlot].Name
	chunks := tb.World.ChunksLoaded

	usedSlots := 0
	for i := 9; i <= 44; i++ {
		if tb.World.Inv[i].Count > 0 && tb.World.Inv[i].Name != "" {
			usedSlots++
		}
	}
	slotName := func(idx int) any {
		if tb.World.Inv[idx].Count > 0 && tb.World.Inv[idx].Name != "" {
			return tb.World.Inv[idx].Name
		}
		return nil
	}
	armor := map[string]any{
		"head":    slotName(5),
		"torso":   slotName(6),
		"legs":    slotName(7),
		"feet":    slotName(8),
		"offHand": slotName(45),
	}

	type entView struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Dist int    `json:"dist"`
		Rise int    `json:"rise"`
		Dir  string `json:"dir"`
		Pos  [3]int `json:"pos"`
	}
	var players, hostiles, others, loot []entView
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID {
			continue
		}
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
		if d > float64(radius) {
			continue
		}
		ev := entView{
			Name: e.TypeName,
			Type: "mob",
			Dist: int(math.Round(d)),
			Rise: int(math.Round(e.Y - py)),
			Dir:  relativeDirection(yawDeg, e.X-px, e.Z-pz),
			Pos:  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
		}
		if e.TypeName == "player" {
			if e.PlayerName != "" {
				ev.Name = e.PlayerName
			}
			ev.Type = "player"
			players = append(players, ev)
		} else if world.HostileNames[e.TypeName] {
			ev.Type = "hostile"
			hostiles = append(hostiles, ev)
		} else if e.TypeName == "item" {
			if e.ItemName != "" {
				ev.Name = e.ItemName
			}
			ev.Type = "item"
			loot = append(loot, ev)
		} else if e.TypeName != "experience_orb" {
			others = append(others, ev)
		}
	}
	onlinePlayers := make([]string, 0, len(tb.World.Players))
	for _, pname := range tb.World.Players {
		if pname != "" {
			onlinePlayers = append(onlinePlayers, pname)
		}
	}
	sort.Strings(onlinePlayers)
	lastOverlay := ""
	if tb.World.LastOverlayMsg != "" && time.Since(tb.World.LastOverlayAt) < 10*time.Second {
		lastOverlay = tb.World.LastOverlayMsg
	}
	tb.World.Mu.RUnlock()

	sort.Slice(players, func(i, j int) bool { return players[i].Dist < players[j].Dist })
	sort.Slice(hostiles, func(i, j int) bool { return hostiles[i].Dist < hostiles[j].Dist })
	if len(hostiles) > 8 {
		hostiles = hostiles[:8]
	}
	sort.Slice(others, func(i, j int) bool { return others[i].Dist < others[j].Dist })
	if len(others) > 8 {
		others = others[:8]
	}
	sort.Slice(loot, func(i, j int) bool { return loot[i].Dist < loot[j].Dist })
	if len(loot) > 6 {
		loot = loot[:6]
	}

	standingOn := tb.World.GetBlockName(int(math.Floor(px)), int(math.Floor(py-0.5)), int(math.Floor(pz)))
	ways := tb.findWalkableWays()
	terrain := tb.sampleTerrain4(px, py, pz, yawDeg)
	blocks := tb.scanNearbyBlocks(radius, 8)

	timeStr, nextPhase := formatTimePhase(dt)
	var heldVal any
	if held != "" {
		heldVal = held
	}

	out := map[string]any{
		"ok": true,
		"world": map[string]any{
			"time":          timeStr,
			"nextPhase":     nextPhase,
			"timeOfDay":     dt,
			"dimension":     dim,
			"onlinePlayers": onlinePlayers,
		},
		"self": map[string]any{
			"pos":          [3]int{rx, ry, rz},
			"distFromHome": int(math.Round(math.Hypot(px-float64(HomePos[0]), pz-float64(HomePos[2])))),
			"gameMode":     gm,
			"hp":           hp,
			"food":         food,
			"standingOn":   standingOn,
			"heldItem":     heldVal,
			"armor":        armor,
			"invSlots":     fmt.Sprintf("%d/36", usedSlots),
			"time":         timeStr,
			"chunks":       chunks,
			"ways":         ways,
		},
		"terrain":  terrain,
		"players":  players,
		"hostiles": hostiles,
		"mobs":     others,
		"blocks":   blocks,
		"inv":      tb.World.InvSummary(),
		"marks":    tb.Marks.List(),
	}
	if len(loot) > 0 {
		if usedSlots >= 36 {
			out["lootHint"] = "背包已满(36/36)，无法捡起新种类掉落物，请先去箱子存货或丢弃杂物。"
		} else {
			out["loot"] = loot
		}
	}
	if usedSlots >= 36 {
		out["self"].(map[string]any)["invFull"] = true
	}
	if lastOverlay != "" {
		out["serverNotice"] = lastOverlay
	}
	return out
}

func blockStateProps(flags uint16) map[string]any {
	props := map[string]any{}
	if flags&proto.BlockFlagOpen != 0 {
		props["open"] = true
	}
	if flags&proto.BlockFlagHalfTop != 0 {
		props["half"] = "top"
	}
	if flags&proto.BlockFlagSlabTop != 0 {
		props["type"] = "top"
	} else if flags&proto.BlockFlagSlabDouble != 0 {
		props["type"] = "double"
	}
	if flags&proto.BlockFlagWaterlogged != 0 {
		props["waterlogged"] = true
	}
	if flags&proto.BlockFlagOccupied != 0 {
		props["occupied"] = true
	}
	if layers := (flags & proto.BlockFlagSnowMask) >> proto.BlockFlagSnowShift; layers > 0 {
		props["layers"] = int(layers)
	}
	switch (flags & proto.BlockFlagFacingMask) >> proto.BlockFlagFacingShift {
	case proto.FacingNorth:
		props["facing"] = "north"
	case proto.FacingSouth:
		props["facing"] = "south"
	case proto.FacingWest:
		props["facing"] = "west"
	case proto.FacingEast:
		props["facing"] = "east"
	}
	return props
}

// ObserveBlock inspects a specific (x, y, z) block directly from loaded chunk memory
// along with its block state properties, vertical column (y-3..y+2), and 4 horizontal neighbors.
func (tb *Toolbox) ObserveBlock(x, y, z int) map[string]any {
	if !tb.World.HasChunkAt(x, z) {
		return map[string]any{
			"ok":          false,
			"pos":         [3]int{x, y, z},
			"chunkLoaded": false,
			"reason":      "chunk_not_loaded",
			"hint":        "该坐标所在区块尚未加载，先靠近或传送到附近再观察。",
		}
	}
	st := tb.World.GetBlockState(x, y, z)
	name := proto.BlockNameByState(st)
	props := blockStateProps(proto.BlockFlagsByState(st))
	proto.MergeExtraBlockProps(st, props)
	col := make([]map[string]any, 0, 6)
	for dy := 2; dy >= -3; dy-- {
		col = append(col, map[string]any{
			"y":     y + dy,
			"block": tb.World.GetBlockName(x, y+dy, z),
		})
	}
	neighbors := map[string]string{
		"north": tb.World.GetBlockName(x, y, z-1),
		"south": tb.World.GetBlockName(x, y, z+1),
		"west":  tb.World.GetBlockName(x-1, y, z),
		"east":  tb.World.GetBlockName(x+1, y, z),
	}
	out := map[string]any{
		"ok":          true,
		"pos":         [3]int{x, y, z},
		"chunkLoaded": true,
		"block":       name,
		"solid":       world.IsSolid(name),
		"passable":    world.IsPassable(name),
		"column":      col,
		"neighbors":   neighbors,
	}
	if len(props) > 0 {
		out["properties"] = props
	}
	return out
}

// ObserveSearch searches loaded chunks around (cx, cy, cz) for blocks matching keyword (read-only, 0ms).
func (tb *Toolbox) ObserveSearch(cx, cy, cz, radius int, blockKW string) map[string]any {
	if radius <= 0 {
		radius = 16
	}
	if radius > 24 {
		radius = 24
	}
	kw := strings.ToLower(strings.TrimSpace(blockKW))
	exactAir := kw == "air" || kw == "minecraft:air"
	kw = strings.TrimPrefix(kw, "minecraft:")

	type hit struct {
		pos   [3]int
		name  string
		state int32
		dist  float64
	}
	counts := map[string]int{}
	var hits []hit
	total := 0
	yMin := max(world.OverworldMinY, cy-8)
	yMax := min(319, cy+12)

	for x := cx - radius; x <= cx+radius; x++ {
		for z := cz - radius; z <= cz+radius; z++ {
			if !tb.World.HasChunkAt(x, z) {
				continue
			}
			for y := yMin; y <= yMax; y++ {
				st := tb.World.GetBlockState(x, y, z)
				name := proto.BlockNameByState(st)
				matched := false
				if exactAir {
					matched = name == "air" || name == "cave_air"
				} else {
					matched = strings.Contains(name, kw)
				}
				if !matched {
					continue
				}
				total++
				counts[name]++
				if len(hits) < 256 {
					d := math.Sqrt(float64((x-cx)*(x-cx) + (y-cy)*(y-cy) + (z-cz)*(z-cz)))
					hits = append(hits, hit{pos: [3]int{x, y, z}, name: name, state: st, dist: d})
				}
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].dist < hits[j].dist })
	limit := min(40, len(hits))
	matches := make([]map[string]any, 0, limit)
	for i := 0; i < limit; i++ {
		m := map[string]any{
			"pos":   hits[i].pos,
			"block": hits[i].name,
			"dist":  int(math.Round(hits[i].dist)),
		}
		if age, mature, ok := proto.LookupCropAge(hits[i].state); ok {
			m["age"] = age
			m["mature"] = mature
		}
		matches = append(matches, m)
	}
	return map[string]any{
		"ok":      true,
		"mode":    "search",
		"query":   blockKW,
		"center":  [3]int{cx, cy, cz},
		"radius":  radius,
		"total":   total,
		"counts":  counts,
		"matches": matches,
	}
}

// ObserveRegion inspects a 3D bounding box [x1..x2, y1..y2, z1..z2] directly from loaded chunk memory.
// Returns block counts histogram, optional filtered coordinates, and a 2D ASCII slice if flat (1 block thick, <=20x20).
func (tb *Toolbox) ObserveRegion(x1, y1, z1, x2, y2, z2 int, blockKW string) map[string]any {
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	if z1 > z2 {
		z1, z2 = z2, z1
	}
	dx, dy, dz := x2-x1+1, y2-y1+1, z2-z1+1
	vol := dx * dy * dz
	if vol > 32768 {
		return map[string]any{
			"ok":     false,
			"reason": "region_too_large",
			"volume": vol,
			"hint":   "单次区域扫描上限 32768 格（如 32x32x32），请缩小范围后分片查看。",
		}
	}

	kw := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(blockKW)), "minecraft:")
	exactAir := kw == "air"

	counts := map[string]int{}
	var matches [][3]int
	matchTotal := 0
	unloaded := 0

	for x := x1; x <= x2; x++ {
		for z := z1; z <= z2; z++ {
			if !tb.World.HasChunkAt(x, z) {
				unloaded += dy
				continue
			}
			for y := y1; y <= y2; y++ {
				name := tb.World.GetBlockName(x, y, z)
				counts[name]++
				if kw != "" {
					ok := (exactAir && (name == "air" || name == "cave_air")) || (!exactAir && strings.Contains(name, kw))
					if ok {
						matchTotal++
						if len(matches) < 60 {
							matches = append(matches, [3]int{x, y, z})
						}
					}
				}
			}
		}
	}

	out := map[string]any{
		"ok":     true,
		"mode":   "region",
		"from":   [3]int{x1, y1, z1},
		"to":     [3]int{x2, y2, z2},
		"volume": vol,
		"counts": counts,
	}
	if unloaded > 0 {
		out["unloadedBlocks"] = unloaded
	}
	if kw != "" {
		out["query"] = blockKW
		out["matchTotal"] = matchTotal
		out["matches"] = matches
	}

	// For 1-block-thick slices <= 20x20, emit a compact 2D ASCII floorplan / cross-section!
	if (dy == 1 && dx <= 20 && dz <= 20) || (dx == 1 && dy <= 20 && dz <= 20) || (dz == 1 && dx <= 20 && dy <= 20) {
		const symbols = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789#@$%&*"
		symMap := map[string]byte{"air": '.', "cave_air": '.'}
		legend := map[string]string{".": "air"}
		nextSym := 0
		symFor := func(name string) byte {
			if b, ok := symMap[name]; ok {
				return b
			}
			if nextSym < len(symbols) {
				b := symbols[nextSym]
				nextSym++
				symMap[name] = b
				legend[string(b)] = name
				return b
			}
			return '?'
		}
		var rows []string
		if dy == 1 {
			for z := z1; z <= z2; z++ {
				var sb strings.Builder
				for x := x1; x <= x2; x++ {
					sb.WriteByte(symFor(tb.World.GetBlockName(x, y1, z)))
				}
				rows = append(rows, fmt.Sprintf("z=%d: %s", z, sb.String()))
			}
			out["sliceAxis"] = fmt.Sprintf("horizontal y=%d (cols x=%d..%d)", y1, x1, x2)
		} else if dz == 1 {
			for y := y2; y >= y1; y-- {
				var sb strings.Builder
				for x := x1; x <= x2; x++ {
					sb.WriteByte(symFor(tb.World.GetBlockName(x, y, z1)))
				}
				rows = append(rows, fmt.Sprintf("y=%d: %s", y, sb.String()))
			}
			out["sliceAxis"] = fmt.Sprintf("vertical z=%d (cols x=%d..%d)", z1, x1, x2)
		} else {
			for y := y2; y >= y1; y-- {
				var sb strings.Builder
				for z := z1; z <= z2; z++ {
					sb.WriteByte(symFor(tb.World.GetBlockName(x1, y, z)))
				}
				rows = append(rows, fmt.Sprintf("y=%d: %s", y, sb.String()))
			}
			out["sliceAxis"] = fmt.Sprintf("vertical x=%d (cols z=%d..%d)", x1, z1, z2)
		}
		out["slice"] = rows
		out["legend"] = legend
	}
	return out
}
