package tools

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/mapvec"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/spatial"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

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

func (tb *Toolbox) spatialEngine() *spatial.Engine {
	if tb.Spatial == nil {
		tb.Spatial = spatial.NewEngine(tb.World)
	}
	return tb.Spatial
}

func (tb *Toolbox) selfEyeCell() [3]int {
	px, py, pz := tb.World.Pos()
	return [3]int{int(math.Floor(px)), int(math.Floor(py + 1.62)), int(math.Floor(pz))}
}

// Observe is a convenience wrapper defaulting to mode="scan" for probe/debug callers.
func (tb *Toolbox) Observe(radius int) map[string]any {
	return tb.ObserveDispatch(map[string]any{"mode": "scan", "radius": float64(radius)})
}

// ObserveDispatch routes all observe queries strictly across the five orthogonal modes:
// scan, read, match, relate, diff.
func (tb *Toolbox) ObserveDispatch(args map[string]any) map[string]any {
	mode := strings.ToLower(strings.TrimSpace(strArg(args, "mode")))

	// Reject legacy stray coordinate keys so the LLM never silently falls back to wrong behavior.
	for _, legacyKey := range []string{"x2", "y2", "z2"} {
		if _, exists := args[legacyKey]; exists {
			return map[string]any{
				"ok":     false,
				"reason": "invalid_params",
				"hint":   "observe 已升级为空间查询引擎，请传 mode(scan/read/match/relate/diff) 并用 box:[x1,y1,z1,x2,y2,z2] 或 pos:[x,y,z] 指定范围，不再使用 x2/y2/z2。",
			}
		}
	}

	if mode == "" {
		_, hasBox := args["box"]
		_, hasPos := args["pos"]
		_, hasTo := args["to"]
		_, hasBoxA := args["box_a"]
		_, hasBoxB := args["box_b"]
		_, hasSince := args["since"]
		_, hasFloor := args["floor"]
		_, hasVolume := args["volume"]
		_, hasFootprint := args["footprint"]
		switch {
		case hasTo:
			mode = "relate"
		case hasBoxA || hasBoxB || hasSince || strings.EqualFold(strArg(args, "action"), "snapshot"):
			mode = "diff"
		case hasFloor || hasVolume || hasFootprint:
			mode = "match"
		case hasBox || hasPos || strArg(args, "ref") != "":
			mode = "read"
		default:
			mode = "scan"
		}
	}

	switch mode {
	case "scan":
		return tb.observeScan(args)
	case "read":
		return tb.observeRead(args)
	case "match":
		return tb.observeMatch(args)
	case "relate":
		return tb.observeRelate(args)
	case "diff":
		return tb.observeDiff(args)
	case "vector":
		return tb.observeVector(args)
	case "recall":
		return tb.Mark(map[string]any{"action": "recall", "query": strArg(args, "query"), "name": strArg(args, "name")})
	default:
		return map[string]any{
			"ok":     false,
			"reason": "invalid_params",
			"hint":   fmt.Sprintf("未知 mode=%q，仅支持 scan / read / match / relate / diff / vector。", mode),
		}
	}
}

func parseInt3(v any) ([3]int, bool) {
	switch x := v.(type) {
	case []any:
		if len(x) != 3 {
			return [3]int{}, false
		}
		var out [3]int
		for i := 0; i < 3; i++ {
			f, ok := toFloat(x[i])
			if !ok {
				return [3]int{}, false
			}
			out[i] = int(math.Floor(f))
		}
		return out, true
	case map[string]any:
		fx, okX := toFloat(x["x"])
		fy, okY := toFloat(x["y"])
		fz, okZ := toFloat(x["z"])
		if okX && okY && okZ {
			return [3]int{int(math.Floor(fx)), int(math.Floor(fy)), int(math.Floor(fz))}, true
		}
		return [3]int{}, false
	case string:
		s := strings.TrimSpace(x)
		s = strings.Trim(s, "[]()")
		s = strings.ReplaceAll(s, ",", " ")
		parts := strings.Fields(s)
		if len(parts) != 3 {
			return [3]int{}, false
		}
		var out [3]int
		for i := 0; i < 3; i++ {
			f, err := strconv.ParseFloat(parts[i], 64)
			if err != nil {
				return [3]int{}, false
			}
			out[i] = int(math.Floor(f))
		}
		return out, true
	default:
		return [3]int{}, false
	}
}

func parseBox6(v any) (spatial.Box, bool) {
	arr, ok := v.([]any)
	if !ok || len(arr) != 6 {
		return spatial.Box{}, false
	}
	var n [6]int
	for i := 0; i < 6; i++ {
		f, ok := toFloat(arr[i])
		if !ok {
			return spatial.Box{}, false
		}
		n[i] = int(math.Floor(f))
	}
	return (spatial.Box{
		MinX: n[0], MinY: n[1], MinZ: n[2],
		MaxX: n[3], MaxY: n[4], MaxZ: n[5],
	}).Normalized(), true
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func maxCharsArg(args map[string]any) int {
	m := int(numArg(args, "max_chars", 3200))
	if m < 800 {
		m = 800
	}
	if m > 8000 {
		m = 8000
	}
	return m
}

// resolveRef resolves "self", "region:x,y,z", "entity:<id>", or [x,y,z] into world coordinates and optional region box.
func (tb *Toolbox) resolveTarget(v any) (pos [3]int, regionBox *spatial.Box, label string, ok bool) {
	if v == nil {
		return [3]int{}, nil, "", false
	}
	if p, isArr := parseInt3(v); isArr {
		return p, nil, fmt.Sprintf("[%d,%d,%d]", p[0], p[1], p[2]), true
	}
	s, isStr := v.(string)
	if !isStr {
		return [3]int{}, nil, "", false
	}
	s = strings.TrimSpace(s)
	if s == "" || s == "self" {
		px, py, pz := tb.World.Pos()
		return [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))}, nil, "self", true
	}
	if anchor, isReg := spatial.ParseRegionRef(s); isReg {
		// Look up live region around anchor to recover its current bounding box
		win := spatial.Box{
			MinX: anchor[0] - 16, MinY: anchor[1] - 6, MinZ: anchor[2] - 16,
			MaxX: anchor[0] + 16, MaxY: anchor[1] + 8, MaxZ: anchor[2] + 16,
		}
		_, g := tb.spatialEngine().GetHeightfieldAndGraph(win)
		if reg, exists := g.RegionByRef[s]; exists {
			b := spatial.Box{
				MinX: reg.Box[0], MinY: reg.Box[1], MinZ: reg.Box[2],
				MaxX: reg.Box[3], MaxY: reg.Box[4], MaxZ: reg.Box[5],
			}
			return reg.Anchor, &b, s, true
		}
		if ref, exists := g.CellToRegion[anchor]; exists {
			if reg := g.RegionByRef[ref]; reg != nil {
				b := spatial.Box{
					MinX: reg.Box[0], MinY: reg.Box[1], MinZ: reg.Box[2],
					MaxX: reg.Box[3], MaxY: reg.Box[4], MaxZ: reg.Box[5],
				}
				return reg.Anchor, &b, ref, true
			}
		}
		return anchor, nil, s, true
	}
	if strings.HasPrefix(s, "entity:") {
		idStr := strings.TrimPrefix(s, "entity:")
		id, err := strconv.Atoi(idStr)
		if err != nil {
			return [3]int{}, nil, "", false
		}
		tb.World.Mu.RLock()
		ent, exists := tb.World.Entities[int32(id)]
		var ex, ey, ez float64
		if exists {
			ex, ey, ez = ent.X, ent.Y, ent.Z
		}
		tb.World.Mu.RUnlock()
		if !exists {
			return [3]int{}, nil, "", false
		}
		return [3]int{int(math.Floor(ex)), int(math.Floor(ey)), int(math.Floor(ez))}, nil, s, true
	}
	return [3]int{}, nil, "", false
}

// -----------------------------------------------------------------------------
// Mode 1: scan — Macro spatial topology, regions, portals, entities, and self
// -----------------------------------------------------------------------------

func (tb *Toolbox) observeScan(args map[string]any) map[string]any {
	radius := int(numArg(args, "radius", 24))
	if radius < 4 {
		radius = 4
	}
	if radius > 48 {
		radius = 48
	}
	budget := maxCharsArg(args)

	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	hp, food, gm := tb.World.Health, tb.World.Food, tb.World.GameMode
	dim := strings.TrimPrefix(tb.World.Dimension, "minecraft:")
	if dim == "" {
		dim = "overworld"
	}
	dayTime := tb.World.DayTime
	invSynced := tb.World.InvSynced
	held := tb.World.Inv[36+tb.World.HeldSlot]
	tb.World.Mu.RUnlock()

	selfCell := [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))}
	center := selfCell
	isSelfCenter := true
	if rawC, ok := args["center"]; ok && rawC != nil {
		if c, ok2 := parseInt3(rawC); ok2 {
			center = c
			isSelfCenter = false
		} else {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "center 必须为 [x,y,z] 整数数组。"}
		}
	}

	yDown, yUp := 10, 14
	if yr, ok := args["y_range"].([]any); ok && len(yr) == 2 {
		if y0, ok0 := toFloat(yr[0]); ok0 {
			if y1, ok1 := toFloat(yr[1]); ok1 {
				winMinY, winMaxY := int(math.Floor(y0)), int(math.Floor(y1))
				if winMinY > winMaxY {
					winMinY, winMaxY = winMaxY, winMinY
				}
				if winMaxY-winMinY > 40 {
					winMaxY = winMinY + 40
				}
				yDown = center[1] - winMinY
				yUp = winMaxY - center[1]
				if yDown < 0 {
					yDown = 0
				}
				if yUp < 0 {
					yUp = 0
				}
				if yDown+yUp > 40 {
					yUp = 40 - yDown
				}
			}
		}
	}

	win := spatial.Box{
		MinX: center[0] - radius,
		MinY: center[1] - yDown,
		MinZ: center[2] - radius,
		MaxX: center[0] + radius,
		MaxY: center[1] + yUp,
		MaxZ: center[2] + radius,
	}

	hf, graph := tb.spatialEngine().GetHeightfieldAndGraph(win)
	vis := spatial.BuildVisibilityMask(tb.World, win, tb.selfEyeCell())

	// Find self region & sky exposure
	selfRegion := graph.CellToRegion[selfCell]
	if selfRegion == "" {
		for _, dy := range []int{-1, 1} {
			if r := graph.CellToRegion[[3]int{selfCell[0], selfCell[1] + dy, selfCell[2]}]; r != "" {
				selfRegion = r
				break
			}
		}
	}
	selfSky := true
	for _, sp := range hf.SpansAt(selfCell[0], selfCell[2]) {
		if sp.YFloor == selfCell[1] || sp.YFloor == selfCell[1]-1 {
			selfSky = sp.SkyExposed
			break
		}
	}

	// Filter regions to visible cavity (preventing X-ray into sealed underground caves) and sort by distance.
	regs := make([]spatial.Region, 0, len(graph.Regions))
	for _, r := range graph.Regions {
		if r.Ref == selfRegion || vis.IsVisible(r.Anchor[0], r.Anchor[1], r.Anchor[2]) || vis.IsVisible(r.Anchor[0], r.Anchor[1]+1, r.Anchor[2]) {
			regs = append(regs, r)
		}
	}
	distSq := func(a, b [3]int) int {
		dx, dy, dz := a[0]-b[0], a[1]-b[1], a[2]-b[2]
		return dx*dx + dy*dy + dz*dz
	}
	sort.Slice(regs, func(i, j int) bool {
		if regs[i].Ref == selfRegion {
			return true
		}
		if regs[j].Ref == selfRegion {
			return false
		}
		di, dj := distSq(regs[i].Anchor, center), distSq(regs[j].Anchor, center)
		return di < dj
	})

	// Collect nearby entities with their stable ref and region ref
	type entView struct {
		Ref    string  `json:"ref"`
		Type   string  `json:"type"`
		Name   string  `json:"name,omitempty"`
		Pos    [3]int  `json:"pos"`
		Dist   float64 `json:"dist"`
		Dir    string  `json:"dir"`
		Region string  `json:"region,omitempty"`
	}
	isDistantLandmark := func(t string) bool {
		switch t {
		case "end_crystal", "ender_dragon", "wither", "ghast", "phantom", "warden", "elder_guardian", "item_frame", "glow_item_frame", "shulker":
			return true
		}
		return false
	}
	var priorityEnts []entView
	var normalEnts []entView
	tb.World.Mu.RLock()
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID {
			continue
		}
		d := math.Sqrt((e.X-float64(center[0]))*(e.X-float64(center[0])) +
			(e.Y-float64(center[1]))*(e.Y-float64(center[1])) +
			(e.Z-float64(center[2]))*(e.Z-float64(center[2])))
		landmark := isDistantLandmark(e.TypeName)
		maxEntDist := float64(radius)
		if landmark && maxEntDist < 100 {
			maxEntDist = 100
		}
		if d > maxEntDist {
			continue
		}
		ep := [3]int{int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))}
		inScope := ep[0] >= win.MinX && ep[0] <= win.MaxX &&
			ep[1] >= win.MinY && ep[1] <= win.MaxY &&
			ep[2] >= win.MinZ && ep[2] <= win.MaxZ
		if inScope {
			if !vis.IsVisible(ep[0], ep[1], ep[2]) && !vis.IsVisible(ep[0], ep[1]+1, ep[2]) && !(landmark && vis.IsVisible(ep[0], ep[1]+2, ep[2])) {
				continue
			}
		} else if !landmark {
			continue
		}
		regRef := graph.CellToRegion[ep]
		ev := entView{
			Ref:    fmt.Sprintf("entity:%d", e.ID),
			Type:   e.TypeName,
			Pos:    ep,
			Dist:   math.Round(d*10) / 10,
			Dir:    relativeDirection(yawDeg, e.X-px, e.Z-pz),
			Region: regRef,
		}
		if e.PlayerName != "" {
			ev.Name = e.PlayerName
		} else if e.ItemName != "" {
			ev.Name = e.ItemName
		}
		if landmark || e.TypeName == "player" {
			priorityEnts = append(priorityEnts, ev)
		} else {
			normalEnts = append(normalEnts, ev)
		}
	}
	tb.World.Mu.RUnlock()
	sort.Slice(priorityEnts, func(i, j int) bool { return priorityEnts[i].Dist < priorityEnts[j].Dist })
	sort.Slice(normalEnts, func(i, j int) bool { return normalEnts[i].Dist < normalEnts[j].Dist })
	const maxEntitiesOut = 16
	var entities []entView
	if len(priorityEnts) >= maxEntitiesOut {
		entities = priorityEnts[:maxEntitiesOut]
	} else {
		entities = append(entities, priorityEnts...)
		rem := maxEntitiesOut - len(entities)
		if len(normalEnts) > rem {
			normalEnts = normalEnts[:rem]
		}
		entities = append(entities, normalEnts...)
	}
	sort.Slice(entities, func(i, j int) bool { return entities[i].Dist < entities[j].Dist })

	tb.World.Mu.RLock()
	offhand := tb.World.Inv[45]
	armor := map[string]string{}
	for _, as := range []struct {
		idx   int
		label string
	}{{5, "head"}, {6, "chest"}, {7, "legs"}, {8, "feet"}} {
		if sl := tb.World.Inv[as.idx]; sl.Count > 0 && sl.Name != "" {
			armor[as.label] = sl.Name
		}
	}
	tb.World.Mu.RUnlock()

	heldLabel := held.Name
	if d := world.FormatSlotDetail(held); d != "" {
		heldLabel = d
	}
	offhandLabel := offhand.Name
	if d := world.FormatSlotDetail(offhand); d != "" {
		offhandLabel = d
	}

	clock, _ := formatWorldClock(dayTime)
	toNight, toDawn := timeCycleFacts(dayTime)
	selfInfo := map[string]any{
		"pos":              selfCell,
		"yaw":              int(math.Round(float64(yawDeg))),
		"dir":              yawCardinalName(yawDeg),
		"region":           selfRegion,
		"sky":              selfSky,
		"hp":               math.Round(float64(hp)*10) / 10,
		"food":             food,
		"gamemode":         gm,
		"dim":              dim,
		"time":             clock,
		"seconds_to_night": toNight,
		"seconds_to_dawn":  toDawn,
		"held":             heldLabel,
	}
	if offhandLabel != "" {
		selfInfo["offhand"] = offhandLabel
	}
	if len(armor) > 0 {
		selfInfo["armor"] = armor
	}

	out := map[string]any{
		"ok":     true,
		"mode":   "scan",
		"window": win.Array(),
		"self":   selfInfo,
	}
	if isSelfCenter {
		if !invSynced {
			out["inv_syncing"] = true
		} else {
			out["inv"] = tb.World.InvSummary()
			if details := tb.World.InvDetails(); len(details) > 0 {
				out["invDetails"] = details
			}
		}
		if tb.Marks != nil {
			if ms := tb.Marks.List(); len(ms) > 0 {
				out["marks"] = ms
			}
		}
	}
	if len(entities) > 0 {
		out["entities"] = entities
	}
	if visSurfaces := spatial.SummarizeVisibleSurfaces(tb.World, win, vis, selfCell, 12); len(visSurfaces) > 0 {
		out["visible_surfaces"] = visSurfaces
	}

	// Trim regions to fit deterministic character budget
	kept := regs
	truncated := false
	omitted := 0
	for len(kept) > 1 {
		out["regions"] = kept
		b, _ := json.Marshal(out)
		if len(b) <= budget {
			break
		}
		kept = kept[:len(kept)-1]
		truncated = true
		omitted++
	}
	out["regions"] = kept
	if truncated {
		out["truncated"] = true
		out["omitted_regions"] = omitted
	}
	return out
}

func yawCardinalName(yawDeg float32) string {
	dir, _, _ := yawToCardinal(yawDeg)
	return dir
}

// -----------------------------------------------------------------------------
// Mode 2: read — Lossless 3D box decomposition, heightfield, or exact voxels
// -----------------------------------------------------------------------------

func (tb *Toolbox) observeRead(args map[string]any) map[string]any {
	budget := maxCharsArg(args)
	repr := strings.ToLower(strings.TrimSpace(strArg(args, "repr")))
	if repr == "" {
		repr = "boxes"
	}
	if repr != "boxes" && repr != "heightfield" && repr != "voxels" && repr != "slice" {
		return map[string]any{"ok": false, "reason": "invalid_params", "hint": "read 模式的 repr 仅支持 boxes / heightfield / voxels / slice。"}
	}
	includeAir := boolArg(args, "include_air", false)

	var box spatial.Box
	var hasBox bool
	var resolvedRef string
	var refStale bool

	if rawBox, ok := args["box"]; ok && rawBox != nil {
		b, ok2 := parseBox6(rawBox)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "box 必须为 6 元整数数组 [x1,y1,z1,x2,y2,z2]。"}
		}
		box = b
		hasBox = true
	} else if rawPos, ok := args["pos"]; ok && rawPos != nil {
		p, ok2 := parseInt3(rawPos)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "pos 必须为 3 元整数数组 [x,y,z]。"}
		}
		// Single-point read returns exact block + 7-block vertical column + 4 horizontal neighbors
		return tb.readSingleVoxel(p)
	} else if rawRef, ok := args["ref"]; ok && rawRef != nil {
		anchor, regBox, lbl, ok2 := tb.resolveTarget(rawRef)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "无法解析 ref，支持 self / region:x,y,z / entity:<id> / [x,y,z]。"}
		}
		resolvedRef = lbl
		if regBox != nil {
			// Expand by 1 block on each side so walls & floor bounding the region are included!
			box = spatial.Box{
				MinX: regBox.MinX - 1, MinY: regBox.MinY - 1, MinZ: regBox.MinZ - 1,
				MaxX: regBox.MaxX + 1, MaxY: regBox.MaxY + 1, MaxZ: regBox.MaxZ + 1,
			}
		} else {
			refStale = strings.HasPrefix(strArg(args, "ref"), "region:")
			box = spatial.Box{
				MinX: anchor[0] - 3, MinY: anchor[1] - 1, MinZ: anchor[2] - 3,
				MaxX: anchor[0] + 3, MaxY: anchor[1] + 4, MaxZ: anchor[2] + 3,
			}
		}
		hasBox = true
	} else if hasXYZ(args) {
		p := [3]int{
			int(math.Floor(numArg(args, "x", 0))),
			int(math.Floor(numArg(args, "y", 0))),
			int(math.Floor(numArg(args, "z", 0))),
		}
		return tb.readSingleVoxel(p)
	}

	if !hasBox {
		// Default to a compact local window around self (or center if given) when box/pos/ref are omitted.
		px, py, pz := tb.World.Pos()
		c := [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))}
		if rawC, ok := args["center"]; ok && rawC != nil {
			if cp, ok2 := parseInt3(rawC); ok2 {
				c = cp
			} else {
				return map[string]any{"ok": false, "reason": "invalid_params", "hint": "center 必须为 [x,y,z] 整数数组。"}
			}
		}
		r := int(numArg(args, "radius", 5))
		if r < 1 {
			r = 1
		}
		if r > 12 {
			r = 12
		}
		box = spatial.Box{
			MinX: c[0] - r, MinY: c[1] - 4, MinZ: c[2] - r,
			MaxX: c[0] + r, MaxY: c[1] + 4, MaxZ: c[2] + r,
		}
		resolvedRef = "self"
	}

	requestedBox := box.Array()
	clipped := false
	vol := box.Volume()
	if vol > 32768 {
		box = clipBoxAround(box, selfPos(tb.World), 32, 32, 32)
		vol = box.Volume()
		clipped = true
	}

	out := map[string]any{
		"ok":     true,
		"mode":   "read",
		"repr":   repr,
		"box":    box.Array(),
		"volume": vol,
	}
	if clipped {
		out["clipped"] = true
		out["requested_box"] = requestedBox
		out["clip_hint"] = "请求范围超过 32,768 格上限，已自动裁剪至合法窗口返回。"
	}
	if resolvedRef != "" {
		out["ref"] = resolvedRef
	}
	if refStale {
		out["ref_stale"] = true
	}

	vis := spatial.BuildVisibilityMask(tb.World, box, tb.selfEyeCell())

	switch repr {
	case "boxes":
		allBoxes, unloaded := spatial.DecomposeVisibleBoxes(tb.World, box, vis, true)
		if unloaded > 0 {
			out["unloaded_voxels"] = unloaded
		}
		var boxes []spatial.VoxelBox
		var airBoxes [][6]int
		if includeAir {
			boxes = allBoxes
		} else {
			for _, vb := range allBoxes {
				if world.IsAir(vb.Block) {
					if vb.Box != nil {
						airBoxes = append(airBoxes, *vb.Box)
					} else if vb.Pos != nil {
						p := *vb.Pos
						airBoxes = append(airBoxes, [6]int{p[0], p[1], p[2], p[0], p[1], p[2]})
					}
					continue
				}
				if vb.Block == "unseen" && !includeAir {
					continue
				}
				boxes = append(boxes, vb)
			}
			if len(airBoxes) > 16 {
				airBoxes = airBoxes[:16]
			}
		}

		kept := boxes
		keptAir := airBoxes
		truncated := false
		omitted := 0
		for {
			out["boxes"] = kept
			if len(keptAir) > 0 {
				out["air_boxes"] = keptAir
			} else {
				delete(out, "air_boxes")
			}
			b, _ := json.Marshal(out)
			if len(b) <= budget {
				break
			}
			// Trim air_boxes first so solid structure is never crowded out
			if len(keptAir) > 0 {
				cut := len(keptAir) / 2
				if cut < 1 {
					cut = 1
				}
				keptAir = keptAir[:len(keptAir)-cut]
				continue
			}
			if len(kept) <= 1 {
				break
			}
			// Drop 20% at a time for fast convergence when many tiny boxes exist
			cut := len(kept) / 5
			if cut < 1 {
				cut = 1
			}
			kept = kept[:len(kept)-cut]
			truncated = true
			omitted += cut
		}
		out["boxes"] = kept
		if len(keptAir) > 0 {
			out["air_boxes"] = keptAir
		} else {
			delete(out, "air_boxes")
		}
		if truncated {
			out["truncated"] = true
			out["omitted_boxes"] = omitted
		}
		return out

	case "heightfield":
		hf, _ := tb.spatialEngine().GetHeightfieldAndGraph(box)
		type colEntry struct {
			XZ    [2]int         `json:"xz"`
			Spans []spatial.Span `json:"spans"`
		}
		var cols []colEntry
		for z := box.MinZ; z <= box.MaxZ; z++ {
			for x := box.MinX; x <= box.MaxX; x++ {
				var visSpans []spatial.Span
				for _, sp := range hf.SpansAt(x, z) {
					if vis.IsVisible(x, sp.YFloor, z) {
						visSpans = append(visSpans, sp)
					}
				}
				if len(visSpans) > 0 {
					cols = append(cols, colEntry{XZ: [2]int{x, z}, Spans: visSpans})
				}
			}
		}
		kept := cols
		truncated := false
		omitted := 0
		for len(kept) > 1 {
			out["columns"] = kept
			b, _ := json.Marshal(out)
			if len(b) <= budget {
				break
			}
			cut := len(kept) / 5
			if cut < 1 {
				cut = 1
			}
			kept = kept[:len(kept)-cut]
			truncated = true
			omitted += cut
		}
		out["columns"] = kept
		if truncated {
			out["truncated"] = true
			out["omitted_columns"] = omitted
		}
		return out

	case "slice":
		dx := box.MaxX - box.MinX + 1
		dy := box.MaxY - box.MinY + 1
		dz := box.MaxZ - box.MinZ + 1
		if dx*dz > 900 || dy > 8 {
			reqArr := box.Array()
			box = clipBoxAround(box, selfPos(tb.World), 30, 8, 30)
			dx = box.MaxX - box.MinX + 1
			dy = box.MaxY - box.MinY + 1
			dz = box.MaxZ - box.MinZ + 1
			out["box"] = box.Array()
			out["volume"] = box.Volume()
			out["clipped"] = true
			out["requested_box"] = reqArr
			out["clip_hint"] = "slice 请求超过 900 格面积或 8 层高度上限，已自动裁剪至合法窗口返回。"
		}
		// Count non-air visible block frequencies to assign deterministic single-char symbols.
		counts := map[string]int{}
		for y := box.MinY; y <= box.MaxY; y++ {
			for z := box.MinZ; z <= box.MaxZ; z++ {
				for x := box.MinX; x <= box.MaxX; x++ {
					if !tb.World.HasChunkAt(x, z) || !vis.IsVisible(x, y, z) {
						continue
					}
					b := tb.World.GetBlockName(x, y, z)
					if !world.IsAir(b) {
						counts[b]++
					}
				}
			}
		}
		type blkFreq struct {
			name string
			cnt  int
		}
		freqs := make([]blkFreq, 0, len(counts))
		for k, v := range counts {
			freqs = append(freqs, blkFreq{name: k, cnt: v})
		}
		sort.Slice(freqs, func(i, j int) bool {
			if freqs[i].cnt != freqs[j].cnt {
				return freqs[i].cnt > freqs[j].cnt
			}
			return freqs[i].name < freqs[j].name
		})
		const palette = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		symByBlock := make(map[string]byte, len(freqs))
		legend := map[string]string{".": "air", "?": "occluded_or_unloaded"}
		for i, f := range freqs {
			var ch byte = '#'
			if i < len(palette) {
				ch = palette[i]
				legend[string(ch)] = f.name
			} else {
				legend["#"] = "other_solid"
			}
			symByBlock[f.name] = ch
		}
		type sliceLayer struct {
			Y    int      `json:"y"`
			Rows []string `json:"rows"`
		}
		layers := make([]sliceLayer, 0, dy)
		for y := box.MinY; y <= box.MaxY; y++ {
			rows := make([]string, 0, dz)
			for z := box.MinZ; z <= box.MaxZ; z++ {
				var sb strings.Builder
				sb.Grow(dx + 10)
				fmt.Fprintf(&sb, "z=%d: ", z)
				for x := box.MinX; x <= box.MaxX; x++ {
					if !tb.World.HasChunkAt(x, z) || !vis.IsVisible(x, y, z) {
						sb.WriteByte('?')
						continue
					}
					b := tb.World.GetBlockName(x, y, z)
					if world.IsAir(b) {
						sb.WriteByte('.')
					} else if ch, ok := symByBlock[b]; ok {
						sb.WriteByte(ch)
					} else {
						sb.WriteByte('#')
					}
				}
				rows = append(rows, sb.String())
			}
			layers = append(layers, sliceLayer{Y: y, Rows: rows})
		}
		out["x_range"] = [2]int{box.MinX, box.MaxX}
		out["legend"] = legend
		out["layers"] = layers
		return out

	case "voxels":
		if vol > 512 {
			return map[string]any{
				"ok":     false,
				"reason": "region_too_large",
				"volume": vol,
				"hint":   "repr=\"voxels\" 逐格输出上限 512 格；更大区域请用 repr=\"boxes\"（无损压缩）。",
			}
		}
		flat, unloaded := spatial.ReadFlatVoxels(tb.World, box)
		if unloaded > 0 {
			out["unloaded_voxels"] = unloaded
		}
		type vox struct {
			Pos   [3]int         `json:"pos"`
			B     string         `json:"b"`
			Props map[string]any `json:"props,omitempty"`
		}
		var list []vox
		idx := 0
		for y := box.MinY; y <= box.MaxY; y++ {
			for z := box.MinZ; z <= box.MaxZ; z++ {
				for x := box.MinX; x <= box.MaxX; x++ {
					name := flat[idx]
					idx++
					if !vis.IsVisible(x, y, z) {
						if includeAir {
							list = append(list, vox{Pos: [3]int{x, y, z}, B: "unseen"})
						}
						continue
					}
					if !includeAir && world.IsAir(name) {
						continue
					}
					st := tb.World.GetBlockState(x, y, z)
					list = append(list, vox{Pos: [3]int{x, y, z}, B: name, Props: tb.enrichBlockProps(st, name, x, y, z)})
				}
			}
		}
		out["voxels"] = list
		return out
	}
	return out
}

func (tb *Toolbox) enrichBlockProps(st int32, name string, x, y, z int) map[string]any {
	props := proto.StatePropsMap(st)
	if strings.Contains(name, "sign") {
		if txt := tb.World.SignTextAt(x, y, z); txt != "" {
			if props == nil {
				props = map[string]any{}
			}
			props["sign_text"] = txt
		}
	}
	return props
}

func (tb *Toolbox) readSingleVoxel(p [3]int) map[string]any {
	if !tb.World.HasChunkAt(p[0], p[2]) {
		return map[string]any{"ok": false, "reason": "chunk_unloaded", "pos": p, "hint": "该坐标所在区块尚未加载。"}
	}
	win := spatial.Box{MinX: p[0] - 2, MinY: p[1] - 4, MinZ: p[2] - 2, MaxX: p[0] + 2, MaxY: p[1] + 3, MaxZ: p[2] + 2}
	vis := spatial.BuildVisibilityMask(tb.World, win, tb.selfEyeCell())
	visBlock := func(x, y, z int) string {
		if !vis.IsVisible(x, y, z) {
			return "unseen"
		}
		return tb.World.GetBlockName(x, y, z)
	}
	blk := visBlock(p[0], p[1], p[2])
	var props map[string]any
	isOpen := false
	if blk != "unseen" {
		st := tb.World.GetBlockState(p[0], p[1], p[2])
		props = tb.enrichBlockProps(st, blk, p[0], p[1], p[2])
		isOpen = proto.HasStateOpen(st) && proto.IsStateOpen(st)
	}
	var col []map[string]any
	for y := p[1] + 2; y >= p[1]-3; y-- {
		col = append(col, map[string]any{"y": y, "b": visBlock(p[0], y, p[2])})
	}
	out := map[string]any{
		"ok":       true,
		"mode":     "read",
		"pos":      p,
		"block":    blk,
		"solid":    blk == "unseen" || (world.IsSolid(blk) && !isOpen),
		"passable": blk != "unseen" && (world.IsPassable(blk) || isOpen),
		"portal":   blk != "unseen" && spatial.IsPortalBlock(blk),
		"column":   col,
		"neighbors": map[string]string{
			"north": visBlock(p[0], p[1], p[2]-1),
			"south": visBlock(p[0], p[1], p[2]+1),
			"east":  visBlock(p[0]+1, p[1], p[2]),
			"west":  visBlock(p[0]-1, p[1], p[2]),
		},
	}
	if len(props) > 0 {
		out["props"] = props
	}
	return out
}

// -----------------------------------------------------------------------------
// Mode 3: match — Composable geometric & physical spatial query
// -----------------------------------------------------------------------------

func (tb *Toolbox) observeMatch(args map[string]any) map[string]any {
	px, py, pz := tb.World.Pos()
	origin := [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))}

	var scope spatial.Box
	if rawBox, ok := args["box"]; ok && rawBox != nil {
		b, ok2 := parseBox6(rawBox)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "box 必须为 6 元整数数组 [x1,y1,z1,x2,y2,z2]。"}
		}
		scope = b
	} else if rawRef, ok := args["ref"]; ok && rawRef != nil {
		anchor, regBox, _, ok2 := tb.resolveTarget(rawRef)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "无法解析 ref。"}
		}
		if regBox != nil {
			scope = *regBox
		} else {
			scope = spatial.Box{
				MinX: anchor[0] - 8, MinY: anchor[1] - 4, MinZ: anchor[2] - 8,
				MaxX: anchor[0] + 8, MaxY: anchor[1] + 6, MaxZ: anchor[2] + 8,
			}
		}
	} else {
		r := int(numArg(args, "radius", 20))
		if r < 2 {
			r = 2
		}
		if r > 32 {
			r = 32
		}
		ry := r
		if ry < 10 {
			ry = 10
		}
		scope = spatial.Box{
			MinX: origin[0] - r, MinY: origin[1] - ry, MinZ: origin[2] - r,
			MaxX: origin[0] + r, MaxY: origin[1] + ry, MaxZ: origin[2] + r,
		}
	}

	matchClipped := false
	reqScope := scope.Array()
	if scope.Volume() > 280000 {
		scope = clipBoxAround(scope, origin, 64, 64, 64)
		matchClipped = true
	}

	floorArg := strArg(args, "floor")
	volArg := strArg(args, "volume")
	if volArg == "" && floorArg == "" {
		if b := strArg(args, "block"); b != "" {
			volArg = b
		} else if q := strArg(args, "query"); q != "" {
			volArg = q
		}
	}

	fp := [3]int{1, 2, 1}
	if rawFP, ok := args["footprint"]; ok && rawFP != nil {
		p, ok2 := parseInt3(rawFP)
		if !ok2 || p[0] <= 0 || p[1] <= 0 || p[2] <= 0 || p[0] > 12 || p[1] > 12 || p[2] > 12 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "footprint 必须为 [dx,dy,dz] 正整数数组（每维 1..12）。"}
		}
		fp = p
	} else if volArg != "" && floorArg == "" {
		// When searching for a specific block type without a floor constraint, default footprint to 1x1x1.
		fp = [3]int{1, 1, 1}
	}

	var skyPtr *bool
	if rawSky, ok := args["sky"]; ok && rawSky != nil {
		if b, isBool := rawSky.(bool); isBool {
			skyPtr = &b
		} else {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "sky 必须为布尔值 true 或 false。"}
		}
	}

	nearArg := strArg(args, "near")
	isKnownEntityQuery := func(raw string) bool {
		q := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "minecraft:"))
		switch q {
		case "item_frame", "glow_item_frame", "armor_stand", "painting", "end_crystal",
			"boat", "chest_boat", "minecart", "chest_minecart", "hopper_minecart", "shulker", "villager":
			return true
		}
		return false
	}
	entityQuery := ""
	if isKnownEntityQuery(volArg) && floorArg == "" {
		entityQuery = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(volArg), "minecraft:"))
	} else if isKnownEntityQuery(nearArg) && volArg == "" && floorArg == "" {
		entityQuery = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(nearArg), "minecraft:"))
	}
	if entityQuery != "" {
		limit := int(numArg(args, "limit", 8))
		if limit <= 0 {
			limit = 8
		}
		type entCand struct {
			Box      [6]int  `json:"box"`
			Dist     float64 `json:"dist"`
			Entity   string  `json:"entity"`
			EntityID int32   `json:"entity_id"`
			Item     string  `json:"item,omitempty"`
		}
		var matched []entCand
		tb.World.Mu.RLock()
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		for _, e := range tb.World.Entities {
			if e == nil || e.ID == tb.World.EntityID {
				continue
			}
			et := strings.ToLower(e.TypeName)
			if et != entityQuery && !(entityQuery == "item_frame" && et == "glow_item_frame") {
				continue
			}
			ex, ey, ez := int(math.Floor(e.X)), int(math.Floor(e.Y)), int(math.Floor(e.Z))
			if ex < scope.MinX || ex > scope.MaxX || ey < scope.MinY || ey > scope.MaxY || ez < scope.MinZ || ez > scope.MaxZ {
				continue
			}
			d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
			matched = append(matched, entCand{
				Box:      [6]int{ex, ey, ez, ex, ey, ez},
				Dist:     math.Round(d*10) / 10,
				Entity:   e.TypeName,
				EntityID: e.ID,
				Item:     e.ItemName,
			})
		}
		tb.World.Mu.RUnlock()
		sort.Slice(matched, func(i, j int) bool { return matched[i].Dist < matched[j].Dist })
		totalEnt := len(matched)
		if len(matched) > limit {
			matched = matched[:limit]
		}
		res := map[string]any{
			"ok":         true,
			"mode":       "match",
			"scope":      scope.Array(),
			"entity":     entityQuery,
			"total":      totalEnt,
			"candidates": matched,
		}
		cx := float64(scope.MinX+scope.MaxX) * 0.5
		cy := float64(scope.MinY+scope.MaxY) * 0.5
		cz := float64(scope.MinZ+scope.MaxZ) * 0.5
		scopeDist := math.Sqrt((cx-px)*(cx-px) + (cy-py)*(cy-py) + (cz-pz)*(cz-pz))
		if totalEnt == 0 && scopeDist > 48 {
			res["entity_tracking_note"] = fmt.Sprintf("%s 在 Minecraft 中属于实体（非方块），服务端仅在距离玩家约 48~64 格内同步实体（当前窗口中心距你 %.0f 格）；请先靠近到 48 格内再扫描实体。", entityQuery, scopeDist)
		}
		return res
	}

	vis := spatial.BuildVisibilityMask(tb.World, scope, tb.selfEyeCell())
	req := spatial.MatchRequest{
		Scope:       scope,
		Origin:      origin,
		Footprint:   fp,
		Floor:       floorArg,
		Volume:      volArg,
		Sky:         skyPtr,
		Reachable:   boolArg(args, "reachable", false),
		NearBlock:   nearArg,
		NearDist:    int(numArg(args, "near_dist", 4)),
		NotNearBlk:  strArg(args, "not_near"),
		NotNearDist: int(numArg(args, "not_near_dist", 4)),
		Vis:         vis,
		Limit:       int(numArg(args, "limit", 8)),
	}

	cands, total := tb.spatialEngine().Match(req)
	res := map[string]any{
		"ok":         true,
		"mode":       "match",
		"scope":      scope.Array(),
		"footprint":  fp,
		"total":      total,
		"candidates": cands,
	}
	if matchClipped {
		res["clipped"] = true
		res["requested_box"] = reqScope
		res["clip_hint"] = "match 搜索范围超过 131,072 格上限，已自动裁剪至合法窗口返回。"
	}
	return res
}

// -----------------------------------------------------------------------------
// Mode 4: relate — Deterministic distance, reach, 3D LOS, and A* path/portals
// -----------------------------------------------------------------------------

func (tb *Toolbox) observeRelate(args map[string]any) map[string]any {
	rawTo, hasTo := args["to"]
	if !hasTo || rawTo == nil {
		return map[string]any{"ok": false, "reason": "invalid_params", "hint": "relate 模式必须传入 to（[x,y,z] / region:x,y,z / entity:<id>）。"}
	}
	toPos, _, toLabel, ok := tb.resolveTarget(rawTo)
	if !ok {
		return map[string]any{"ok": false, "reason": "invalid_params", "hint": "无法解析 to，支持 [x,y,z] / region:x,y,z / entity:<id>。"}
	}

	rawFrom := args["from"]
	if rawFrom == nil {
		rawFrom = "self"
	}
	fromPos, _, fromLabel, ok := tb.resolveTarget(rawFrom)
	if !ok {
		return map[string]any{"ok": false, "reason": "invalid_params", "hint": "无法解析 from，支持 self / [x,y,z] / region:x,y,z / entity:<id>。"}
	}

	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	tb.World.Mu.RUnlock()

	eyeX, eyeY, eyeZ := float64(fromPos[0])+0.5, float64(fromPos[1])+1.62, float64(fromPos[2])+0.5
	if fromLabel == "self" {
		eyeX, eyeY, eyeZ = px, py+1.62, pz
	}

	dx := float64(toPos[0]) + 0.5 - eyeX
	dyEye := float64(toPos[1]) + 0.5 - eyeY
	dz := float64(toPos[2]) + 0.5 - eyeZ
	dist := math.Sqrt(dx*dx + dyEye*dyEye + dz*dz)
	manh := int(math.Abs(float64(toPos[0]-fromPos[0])) + math.Abs(float64(toPos[1]-fromPos[1])) + math.Abs(float64(toPos[2]-fromPos[2])))

	eng := tb.spatialEngine()
	los := eng.RaycastLOS(eyeX, eyeY, eyeZ, toPos[0], toPos[1], toPos[2])
	path := eng.FindPath(fromPos, toPos, 4000)

	// Check topological region containment within a local window covering both points
	minX := minInt(fromPos[0], toPos[0]) - 6
	maxX := maxInt(fromPos[0], toPos[0]) + 6
	minY := minInt(fromPos[1], toPos[1]) - 4
	maxY := maxInt(fromPos[1], toPos[1]) + 6
	minZ := minInt(fromPos[2], toPos[2]) - 6
	maxZ := maxInt(fromPos[2], toPos[2]) + 6
	var fromReg, toReg string
	if (maxX-minX+1)*(maxZ-minZ+1) <= 2500 {
		_, g := eng.GetHeightfieldAndGraph(spatial.Box{MinX: minX, MinY: minY, MinZ: minZ, MaxX: maxX, MaxY: maxY, MaxZ: maxZ})
		fromReg = g.CellToRegion[fromPos]
		toReg = g.CellToRegion[toPos]
	}

	out := map[string]any{
		"ok":        true,
		"mode":      "relate",
		"from":      fromLabel,
		"from_pos":  fromPos,
		"to":        toLabel,
		"to_pos":    toPos,
		"dist":      math.Round(dist*10) / 10,
		"manhattan": manh,
		"dy":        toPos[1] - fromPos[1],
		"dir":       relativeDirection(yawDeg, float64(toPos[0]-fromPos[0]), float64(toPos[2]-fromPos[2])),
		"reach":     dist <= 4.5,
		"los":       los,
		"path":      path,
	}
	if fromReg != "" || toReg != "" {
		out["from_region"] = fromReg
		out["to_region"] = toReg
		out["same_region"] = fromReg != "" && fromReg == toReg
	}
	return out
}

// -----------------------------------------------------------------------------
// Mode 5: diff — Temporal snapshot diff & spatial box comparison
// -----------------------------------------------------------------------------

func (tb *Toolbox) observeDiff(args map[string]any) map[string]any {
	action := strings.ToLower(strings.TrimSpace(strArg(args, "action")))
	since := strings.TrimSpace(strArg(args, "since"))
	eng := tb.spatialEngine()

	// 1. Save temporal snapshot
	if action == "snapshot" {
		rawBox, ok := args["box"]
		if !ok || rawBox == nil {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "diff action=\"snapshot\" 需要传入 box:[x1,y1,z1,x2,y2,z2]。"}
		}
		box, ok2 := parseBox6(rawBox)
		if !ok2 {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "box 必须为 6 元整数数组。"}
		}
		if box.Volume() > 32768 {
			return map[string]any{"ok": false, "reason": "region_too_large", "volume": box.Volume(), "hint": "单次快照上限 32,768 格。"}
		}
		id, vol, unloaded := eng.SaveSnapshot(box)
		out := map[string]any{"ok": true, "mode": "diff", "action": "snapshot", "snapshot_id": id, "box": box.Array(), "volume": vol}
		if unloaded > 0 {
			out["unloaded_voxels"] = unloaded
		}
		return out
	}

	// 2. Compare live world against a saved snapshot
	if since != "" {
		res, box, ok := eng.DiffSince(since)
		if !ok {
			return map[string]any{"ok": false, "reason": "snapshot_not_found", "hint": fmt.Sprintf("未找到快照 %s（内存中保留最近 16 个快照）。", since)}
		}
		return map[string]any{
			"ok":         true,
			"mode":       "diff",
			"since":      since,
			"box":        box.Array(),
			"total_diff": res.Total,
			"added":      res.Added,
			"removed":    res.Removed,
			"changed":    res.Changed,
		}
	}

	// 3. Spatial comparison between box_a and box_b
	rawA, okA := args["box_a"]
	rawB, okB := args["box_b"]
	if okA && okB && rawA != nil && rawB != nil {
		boxA, validA := parseBox6(rawA)
		boxB, validB := parseBox6(rawB)
		if !validA || !validB {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "box_a 和 box_b 必须为 6 元整数数组。"}
		}
		if boxA.Volume() > 32768 {
			return map[string]any{"ok": false, "reason": "region_too_large", "volume": boxA.Volume(), "hint": "单次空间对比上限 32,768 格。"}
		}
		mirror := strings.ToLower(strings.TrimSpace(strArg(args, "mirror")))
		if mirror != "" && mirror != "x" && mirror != "z" {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": "mirror 仅支持 x 或 z。"}
		}
		res, err := eng.DiffBoxes(boxA, boxB, mirror)
		if err != nil {
			return map[string]any{"ok": false, "reason": "invalid_params", "hint": err.Error()}
		}
		return map[string]any{
			"ok":         true,
			"mode":       "diff",
			"box_a":      boxA.Array(),
			"box_b":      boxB.Array(),
			"mirror":     mirror,
			"total_diff": res.Total,
			"added":      res.Added,
			"removed":    res.Removed,
			"changed":    res.Changed,
		}
	}

	return map[string]any{
		"ok":     false,
		"reason": "invalid_params",
		"hint":   "diff 模式请传 action=\"snapshot\"+box、since=\"snap_id\"，或 box_a+box_b。",
	}
}

func selfPos(w *world.World) [3]int {
	if w == nil {
		return [3]int{}
	}
	px, py, pz := w.Pos()
	return [3]int{int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))}
}

// clipAxis trims [lo, hi] to at most maxLen cells while keeping anchor inside when possible.
func clipAxis(lo, hi, anchor, maxLen int) (int, int) {
	if hi-lo+1 <= maxLen {
		return lo, hi
	}
	center := anchor
	if center < lo || center > hi {
		center = (lo + hi) / 2
	}
	half := maxLen / 2
	nlo := center - half
	nhi := nlo + maxLen - 1
	if nlo < lo {
		nlo = lo
		nhi = lo + maxLen - 1
	}
	if nhi > hi {
		nhi = hi
		nlo = hi - maxLen + 1
	}
	return nlo, nhi
}

func clipBoxAround(b spatial.Box, anchor [3]int, maxX, maxY, maxZ int) spatial.Box {
	b.MinX, b.MaxX = clipAxis(b.MinX, b.MaxX, anchor[0], maxX)
	b.MinY, b.MaxY = clipAxis(b.MinY, b.MaxY, anchor[1], maxY)
	b.MinZ, b.MaxZ = clipAxis(b.MinZ, b.MaxZ, anchor[2], maxZ)
	return b
}

func boolArg(args map[string]any, key string, def bool) bool {
	v, ok := args[key]
	if !ok || v == nil {
		return def
	}
	if b, ok := v.(bool); ok {
		return b
	}
	return def
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// observeVector answers long-range terrain & site-selection queries (up to 512 blocks, including
// unloaded chunks!) in O(1) per chunk from the persistent quadtree + 8-dim feature vector store.
func (tb *Toolbox) observeVector(args map[string]any) map[string]any {
	if tb == nil || tb.World == nil || tb.MapVec == nil {
		return map[string]any{"ok": false, "reason": "vector_map_unavailable"}
	}
	px, py, pz := tb.World.Pos()
	cx, cy, cz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	if rawC, ok := args["center"]; ok && rawC != nil {
		if c, ok2 := parseInt3(rawC); ok2 {
			cx, cy, cz = c[0], c[1], c[2]
		}
	}
	_ = cy
	dim := normalizeDimName(tb.World.DimName())
	radius := int(numArg(args, "radius", 160))
	if radius < 16 {
		radius = 16
	}
	if radius > 512 {
		radius = 512
	}
	target := strings.ToLower(strings.TrimSpace(strArg(args, "target")))
	reg := tb.MapVec.SummarizeRegion(dim, cx, cz, minInt(16, radius/16+1))
	totalChunks, totalBytes := tb.MapVec.Totals()
	out := map[string]any{
		"ok":          true,
		"mode":        "vector",
		"center":      [3]int{cx, cy, cz},
		"radius":      radius,
		"region":      reg,
		"storeChunks": totalChunks,
		"storeKB":     math.Round(float64(totalBytes)/102.4) / 10,
	}
	if pos, hasPos := parseInt3(args["pos"]); hasPos {
		if h, cls, seen, ok := tb.MapVec.SurfaceAt(dim, pos[0], pos[2]); ok {
			out["surface"] = map[string]any{"x": pos[0], "z": pos[2], "y": h, "class": cls.String(), "seen": seen}
		} else {
			out["surface"] = nil
		}
	}
	switch target {
	case "flat", "build", "site", "house", "farm_site":
		if sx, sy, sz, ok := tb.MapVec.NearestFlatSite(dim, cx, cz, 14, radius); ok {
			out["nearestFlatSite"] = [3]int{sx, sy, sz}
		}
	case "":
		if wx, wz, wh, ok := tb.MapVec.NearestClass(dim, cx, cz, mapvec.ClassWater, radius); ok {
			out["nearestWater"] = [3]int{wx, wh, wz}
		}
		if fx, fz, fh, ok := tb.MapVec.NearestClass(dim, cx, cz, mapvec.ClassPlant, radius); ok {
			out["nearestForest"] = [3]int{fx, fh, fz}
		}
		if sx, sy, sz, ok := tb.MapVec.NearestFlatSite(dim, cx, cz, 14, radius); ok {
			out["nearestFlatSite"] = [3]int{sx, sy, sz}
		}
	default:
		if cls, ok := mapvec.ParseClass(target); ok {
			if tx, tz, th, found := tb.MapVec.NearestClass(dim, cx, cz, cls, radius); found {
				out["nearest"] = map[string]any{"class": cls.String(), "pos": [3]int{tx, th, tz}}
			}
		}
	}
	return out
}
