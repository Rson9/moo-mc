package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/motion"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/rcon"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

var HomePos = [3]int{304, 66, -468}

var interestingBlockKeywords = []string{
	"chest", "barrel", "bed", "crafting_table", "furnace", "blast_furnace",
	"smoker", "enchanting_table", "anvil", "bell", "composter", "lectern",
	"lever", "button", "cauldron", "sign",
	"sugar_cane", "melon", "wheat", "carrots", "potatoes", "nether_portal",
}

var liquidItems = map[string]bool{
	"bucket":       true,
	"water_bucket": true,
	"lava_bucket":  true,
	"glass_bottle": true,
	"fishing_rod":  true,
}

var (
	reNonIdent  = regexp.MustCompile(`[^a-zA-Z0-9_]`)
	reFurnSlot  = regexp.MustCompile(`Slot:\s*(\d+)b`)
	reFurnCount = regexp.MustCompile(`count:\s*(\d+)`)
	reFurnID    = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
)

type ToolDef struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type Toolbox struct {
	Client   *proto.Client
	World    *world.World
	Ctrl     *motion.Controller
	RCON     *rcon.Client
	Marks    *MarkStore
	Username string
	OnAction func(label string)
}

func Definitions() []ToolDef {
	desc := map[string]any{"type": "string", "description": "用第一人称说一句你正在做什么，20字以内，不写坐标和工具名。"}
	return []ToolDef{
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "observe",
				Description: "观察当前世界：4方向地形、周边生物、附近可交互方块、穿戴护甲、背包与书签。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"radius":      map[string]any{"type": "number", "description": "扫描半径，默认16"},
					},
					"required": []string{"description"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "go",
				Description: "移动、转向或传送。point=A*寻路到x,z；target=走向玩家/生物；wander=自由探索；turn=转身；tp=直接传送。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"mode":        map[string]any{"type": "string", "enum": []string{"point", "target", "wander", "turn", "tp"}},
						"x":           map[string]any{"type": "number"},
						"y":           map[string]any{"type": "number"},
						"z":           map[string]any{"type": "number"},
						"target":      map[string]any{"type": "string"},
						"mark":        map[string]any{"type": "string"},
						"radius":      map[string]any{"type": "number"},
						"degrees":     map[string]any{"type": "number"},
					},
					"required": []string{"description", "mode"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "dig",
				Description: "破坏或采集方块（自动切最佳工具）。传具体坐标(x,y,z)或关键词 block + count 批量采集。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"x":           map[string]any{"type": "number"},
						"y":           map[string]any{"type": "number"},
						"z":           map[string]any{"type": "number"},
						"block":       map[string]any{"type": "string", "description": "方块名关键词，如 oak_log / iron_ore / stone"},
						"count":       map[string]any{"type": "number", "description": "采集数量 1~6"},
					},
					"required": []string{"description"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "place",
				Description: "放置背包里的方块或物品（插火把、补种、铺路、建造）。不传坐标默认放在当前脚下或身旁。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"item":        map[string]any{"type": "string"},
						"x":           map[string]any{"type": "number"},
						"y":           map[string]any{"type": "number"},
						"z":           map[string]any{"type": "number"},
					},
					"required": []string{"description", "item"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "use",
				Description: "全能交互：eat、attack、sleep、chest(inspect/take/put)、craft、smelt(inspect/put/take)、trade(list/buy)、interact(打水/倒水/挤奶/剪羊毛/喂动物/骨粉/开关/上马/钓鱼)、equip、drop、dismount。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"action":      map[string]any{"type": "string", "enum": []string{"eat", "attack", "sleep", "chest", "craft", "smelt", "trade", "interact", "equip", "drop", "dismount"}},
						"op":          map[string]any{"type": "string", "description": "inspect / take / put / list / buy"},
						"chest_op":    map[string]any{"type": "string", "enum": []string{"inspect", "take", "put"}},
						"target":      map[string]any{"type": "string"},
						"block":       map[string]any{"type": "string"},
						"item":        map[string]any{"type": "string"},
						"slot":        map[string]any{"type": "string", "enum": []string{"hand", "off-hand", "head", "torso", "legs", "feet"}},
						"trade_index": map[string]any{"type": "number"},
						"count":       map[string]any{"type": "number"},
						"x":           map[string]any{"type": "number"},
						"y":           map[string]any{"type": "number"},
						"z":           map[string]any{"type": "number"},
					},
					"required": []string{"description", "action"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "mark",
				Description: fmt.Sprintf("保存、查看或删除自己命名的地点书签（最多%d个）。", MarkLimit),
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"action":      map[string]any{"type": "string", "enum": []string{"save", "list", "delete"}},
						"name":        map[string]any{"type": "string"},
						"note":        map[string]any{"type": "string"},
					},
					"required": []string{"description", "action"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "cmd",
				Description: "镇长全能命令工具：支持单条 command 或批量 commands（一次最多 20 条，单次 RCON 批量执行，避免逐条慢调）。可执行几乎所有 Minecraft 命令（仅服管开关服/白名单/OP 不可用）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"command":     map[string]any{"type": "string", "description": "单条 Minecraft 命令"},
						"commands":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "批量 Minecraft 命令列表（一次最多 20 条）"},
						"reason":      map[string]any{"type": "string", "description": "简短说明用途"},
					},
					"required": []string{"description"},
				},
			},
		},
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "chat",
				Description: "在游戏公屏发言（回应玩家、重要汇报或需要口头确认时使用）。",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": desc,
						"message":     map[string]any{"type": "string"},
					},
					"required": []string{"description", "message"},
				},
			},
		},
	}
}

func (tb *Toolbox) Heartbeat() map[string]any {
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	x, y, z := int(math.Round(px)), int(math.Round(py)), int(math.Round(pz))
	hp, food := int(math.Round(float64(tb.World.Health))), tb.World.Food
	gm := tb.World.GameMode
	dt := tb.World.DayTime
	held := tb.World.Inv[36+tb.World.HeldSlot].Name

	var players []string
	var hostiles []string
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID {
			continue
		}
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
		if e.TypeName == "player" {
			name := e.PlayerName
			if name == "" {
				name = "player"
			}
			players = append(players, fmt.Sprintf("%s(%dm)", name, int(math.Round(d))))
		} else if world.HostileNames[e.TypeName] && d <= 16 && math.Abs(e.Y-py) <= 3.5 && len(hostiles) < 3 {
			hostiles = append(hostiles, fmt.Sprintf("%s(%dm)", e.TypeName, int(math.Round(d))))
		}
	}
	tb.World.Mu.RUnlock()

	distHome := int(math.Round(math.Hypot(px-float64(HomePos[0]), pz-float64(HomePos[2]))))
	timeStr := "day"
	if dt >= 12500 && dt <= 23500 {
		timeStr = "night"
	}
	out := map[string]any{
		"pos":          [3]int{x, y, z},
		"distFromHome": distHome,
		"gameMode":     gm,
		"hp":           hp,
		"food":         food,
		"held":         held,
		"time":         timeStr,
	}
	if len(players) > 0 {
		out["players"] = players
	}
	if len(hostiles) > 0 {
		out["hostiles"] = hostiles
	}
	return out
}

func (tb *Toolbox) Execute(ctx context.Context, name string, rawArgs string) string {
	var args map[string]any
	if strings.TrimSpace(rawArgs) != "" {
		if err := json.Unmarshal([]byte(rawArgs), &args); err != nil {
			b, _ := json.Marshal(map[string]any{"ok": false, "reason": "bad_args", "hint": "请提供合法 JSON 参数"})
			return string(b)
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	if desc, _ := args["description"].(string); desc != "" && tb.OnAction != nil {
		tb.OnAction(truncateRunes(desc, 36))
	}

	var res any
	switch name {
	case "observe":
		res = tb.Observe(int(numArg(args, "radius", 16)))
	case "go":
		res = tb.Go(ctx, args)
	case "dig":
		res = tb.Dig(ctx, args)
	case "place":
		res = tb.Place(ctx, args)
	case "use":
		res = tb.Use(ctx, args)
	case "mark":
		res = tb.Mark(args)
	case "cmd":
		res = tb.RunMayorCmd(args)
	case "chat":
		msg := truncateRunes(strArg(args, "message"), 100)
		if msg == "" {
			res = map[string]any{"ok": false, "reason": "empty"}
		} else if err := tb.Client.SendChat(msg); err != nil {
			res = map[string]any{"ok": false, "error": err.Error()}
		} else {
			res = map[string]any{"ok": true, "said": msg}
		}
	default:
		res = map[string]any{"ok": false, "reason": "unknown_tool:" + name}
	}

	b, _ := json.Marshal(res)
	return string(b)
}

func (tb *Toolbox) isAdventure() bool {
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	return tb.World.GameMode == "adventure"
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
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID || e.TypeName == "item" || e.TypeName == "experience_orb" {
			continue
		}
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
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
	blocks := tb.scanNearbyBlocks(12, 3)

	out := map[string]any{}
	if len(ents) > 0 {
		out["entities"] = ents
	}
	if len(blocks) > 0 {
		out["blocks"] = blocks
	}
	return out
}

func (tb *Toolbox) Observe(radius int) map[string]any {
	if radius < 4 || radius > 24 {
		radius = 16
	}
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	rx, ry, rz := int(math.Round(px)), int(math.Round(py)), int(math.Round(pz))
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
	var players, hostiles, others []entView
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
		} else if e.TypeName != "item" && e.TypeName != "experience_orb" {
			others = append(others, ev)
		}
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

	standingOn := tb.World.GetBlockName(int(math.Floor(px)), int(math.Floor(py-0.5)), int(math.Floor(pz)))
	ways := tb.findWalkableWays()
	terrain := tb.sampleTerrain4(px, py, pz, yawDeg)
	blocks := tb.scanNearbyBlocks(radius, 8)

	timeStr := "day"
	if dt >= 12500 && dt <= 23500 {
		timeStr = "night"
	}
	var heldVal any
	if held != "" {
		heldVal = held
	}

	return map[string]any{
		"ok": true,
		"world": map[string]any{
			"time":      timeStr,
			"timeOfDay": dt,
			"dimension": dim,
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
}

func (tb *Toolbox) moveResult(mode string, res motion.GotoResult) map[string]any {
	if res.OK {
		out := map[string]any{
			"ok":      true,
			"mode":    mode,
			"arrived": res.Arrived,
			"moved":   res.Moved,
			"pos":     res.Pos,
			"near":    tb.nearSummary(),
		}
		if !res.Arrived && res.Moved >= 6 {
			out["hint"] = fmt.Sprintf("已顺利前进 %.0f 格但路途较远尚未抵达，可继续朝目标前进。", res.Moved)
		}
		return out
	}
	ways := tb.findWalkableWays()
	hint := "前方被挡住了，可以换个方向绕行或先 observe 查看周围地形。"
	if len(ways) > 0 {
		hint = "被挡住了。可用 self.ways 里的实测可走坐标绕开。"
	}
	return map[string]any{
		"ok":     false,
		"mode":   mode,
		"reason": res.Reason,
		"self": map[string]any{
			"pos":  res.Pos,
			"ways": ways,
		},
		"hint": hint,
	}
}

func (tb *Toolbox) isSafeStand(x, y, z int) bool {
	if y < -60 || y > 318 {
		return false
	}
	below := tb.World.GetBlockName(x, y-1, z)
	feet := tb.World.GetBlockName(x, y, z)
	head := tb.World.GetBlockName(x, y+1, z)
	if !world.IsSolid(below) || world.IsLiquid(below) || below == "lava" || below == "cactus" || below == "magma_block" || below == "fire" {
		return false
	}
	if !world.IsPassable(feet) || world.IsLiquid(feet) || feet == "fire" || feet == "sweet_berry_bush" {
		return false
	}
	if !world.IsPassable(head) || head == "lava" || head == "fire" {
		return false
	}
	return true
}

// safeTeleportY guarantees we never teleport the bot into mid-air or inside a solid block
// whenever the target chunk is loaded.
func (tb *Toolbox) safeTeleportY(ix, iz int, reqY float64, hasY bool) float64 {
	if !tb.World.HasChunkAt(ix, iz) {
		if hasY {
			return math.Floor(reqY)
		}
		return float64(HomePos[1])
	}

	refY := HomePos[1]
	if hasY {
		refY = int(math.Floor(reqY))
		if tb.isSafeStand(ix, refY, iz) {
			return float64(refY)
		}
	} else {
		_, py, _ := tb.World.Pos()
		if py >= -60 && py <= 318 {
			refY = int(math.Floor(py))
		}
	}

	// Search outward from refY within ±24 blocks first
	for d := 0; d <= 24; d++ {
		if tb.isSafeStand(ix, refY+d, iz) {
			return float64(refY + d)
		}
		if d > 0 && tb.isSafeStand(ix, refY-d, iz) {
			return float64(refY - d)
		}
	}
	// Fallback: top-down scan around column
	hi := min(318, refY+80)
	lo := max(-60, refY-60)
	for y := hi; y >= lo; y-- {
		if tb.isSafeStand(ix, y, iz) {
			return float64(y)
		}
	}
	if hasY {
		return math.Floor(reqY)
	}
	return float64(HomePos[1])
}

func (tb *Toolbox) Go(ctx context.Context, args map[string]any) map[string]any {
	mode := strArg(args, "mode")
	if mode == "" {
		mode = "point"
	}
	px, py, pz := tb.World.Pos()

	switch mode {
	case "turn":
		if _, hasX := args["x"]; hasX {
			tb.Ctrl.LookAt(numArg(args, "x", px), numArg(args, "y", py+1.5), numArg(args, "z", pz))
			return map[string]any{"ok": true, "mode": "turn"}
		}
		deg := float32(numArg(args, "degrees", 90))
		tb.World.Mu.Lock()
		tb.World.Yaw += deg
		yaw, pitch := tb.World.Yaw, tb.World.Pitch
		onGround := tb.World.OnGround
		tb.World.Mu.Unlock()
		var flags byte
		if onGround {
			flags = 1
		}
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayMovePlayerRot, pk.Float(yaw), pk.Float(pitch), pk.Byte(flags)))
		return map[string]any{"ok": true, "mode": "turn", "degrees": deg}

	case "tp":
		tb.Ctrl.Stop()
		if tb.RCON == nil || tb.RCON.Password == "" {
			return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法传送。"}
		}
		var cmd string
		if mk := strArg(args, "mark"); mk != "" {
			m, ok := tb.Marks.Find(mk)
			if !ok {
				return map[string]any{"ok": false, "reason": "mark_not_found", "hint": "没有这个书签，先 mark(list) 查看。"}
			}
			ix, iz := m.Pos[0], m.Pos[2]
			sy := tb.safeTeleportY(ix, iz, float64(m.Pos[1]), true)
			cmd = fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, float64(ix)+0.5, sy, float64(iz)+0.5)
		} else if tgt := strArg(args, "target"); tgt != "" {
			if e := tb.findEntityByName(tgt, 256); e != nil {
				ix, iz := int(math.Floor(e.X)), int(math.Floor(e.Z))
				sy := tb.safeTeleportY(ix, iz, e.Y, true)
				cmd = fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, float64(ix)+0.5, sy, float64(iz)+0.5)
			} else {
				clean := reNonIdent.ReplaceAllString(tgt, "")
				if clean == "" {
					return map[string]any{"ok": false, "reason": "target_not_found", "hint": "未找到传送目标。"}
				}
				cmd = fmt.Sprintf("tp %s %s", tb.Username, clean)
			}
		} else if _, hasX := args["x"]; hasX {
			if _, hasZ := args["z"]; !hasZ {
				return map[string]any{"ok": false, "reason": "invalid_coords", "hint": "请同时提供 x 和 z 坐标。"}
			}
			tx := numArg(args, "x", float64(HomePos[0]))
			tz := numArg(args, "z", float64(HomePos[2]))
			_, hasY := args["y"]
			reqY := numArg(args, "y", float64(HomePos[1]))
			ix, iz := int(math.Floor(tx)), int(math.Floor(tz))
			sy := tb.safeTeleportY(ix, iz, reqY, hasY)
			cmd = fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, float64(ix)+0.5, sy, float64(iz)+0.5)
		} else {
			ix, iz := HomePos[0], HomePos[2]
			sy := tb.safeTeleportY(ix, iz, float64(HomePos[1]), true)
			cmd = fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, float64(ix)+0.5, sy, float64(iz)+0.5)
		}
		resp := tb.RCON.ExecOne(cmd)
		tb.ensureUnstuckAfterTP()
		nx, ny, nz := tb.World.Pos()
		return map[string]any{
			"ok":   true,
			"mode": "tp",
			"pos":  [3]int{int(math.Round(nx)), int(math.Round(ny)), int(math.Round(nz))},
			"rcon": strings.TrimSpace(resp),
			"near": tb.nearSummary(),
		}

	case "target":
		wanted := strArg(args, "target")
		var e *world.Entity
		if wanted == "" {
			e = tb.findNearestPlayer(36)
		} else {
			e = tb.findEntityByName(wanted, 36)
		}
		if e == nil {
			return map[string]any{"ok": false, "reason": "target_not_found", "hint": "附近 36 格内没找到目标，先 observe 看看。"}
		}
		res := tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.2, 14*time.Second)
		tb.Ctrl.LookAt(e.X, e.Y+1.4, e.Z)
		return tb.moveResult("target", res)

	case "wander":
		rad := numArg(args, "radius", 12)
		if rad < 6 {
			rad = 6
		} else if rad > 20 {
			rad = 20
		}
		ways := tb.findWalkableWays()
		var tx, tz float64
		if len(ways) > 0 && rand.Float64() < 0.75 {
			pick := ways[rand.Intn(len(ways))]
			dx := float64(pick.X) - px
			dz := float64(pick.Z) - pz
			l := math.Max(1.0, math.Hypot(dx, dz))
			tx = math.Round(px + (dx/l)*rad)
			tz = math.Round(pz + (dz/l)*rad)
		} else {
			tx = math.Round(px + (rand.Float64()*2-1)*rad)
			tz = math.Round(pz + (rand.Float64()*2-1)*rad)
		}
		ty := tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz)))
		res := tb.Ctrl.Goto(ctx, tx, float64(ty), tz, 2.0, 14*time.Second)
		return tb.moveResult("wander", res)

	default: // point
		_, hasX := args["x"]
		_, hasZ := args["z"]
		if !hasX || !hasZ {
			return map[string]any{"ok": false, "reason": "invalid_coords", "hint": "请提供有效 x、z 坐标"}
		}
		tx := numArg(args, "x", px)
		tz := numArg(args, "z", pz)
		ty := float64(tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz))))
		if _, hasY := args["y"]; hasY {
			reqY := numArg(args, "y", py)
			if math.Abs(reqY-py) <= 3 {
				ty = reqY
			}
		}
		res := tb.Ctrl.Goto(ctx, tx, ty, tz, 1.8, 15*time.Second)
		return tb.moveResult("point", res)
	}
}

// MC 26.4.1 ServerboundPlayerActionPacket$Action enum ordinals
// (26.4 inserted CHANGE_DESTROY_DIRECTION at 1, shifting ABORT..STAB by +1).
const (
	actionStartDestroyBlock = 0
	actionAbortDestroyBlock = 2
	actionStopDestroyBlock  = 3
	actionDropAllItems      = 4
	actionDropItem          = 5
	actionReleaseUseItem    = 6
)

func (tb *Toolbox) digBlockAt(ctx context.Context, bx, by, bz int) (string, string) {
	blk := tb.World.GetBlockName(bx, by, bz)
	if world.IsAir(blk) || world.IsLiquid(blk) {
		return "", "air"
	}
	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.6 {
		return "", "out_of_reach"
	}
	tb.equipBestToolFor(blk)
	dur := world.DigDurationMs(blk, tb.World.HeldItem().Name)
	if dur < 0 {
		return "", "unbreakable"
	}
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	packedPos := pk.Long(world.EncodeBlockPos(bx, by, bz))
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStartDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	select {
	case <-ctx.Done():
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionAbortDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
		return "", "cancelled"
	case <-time.After(time.Duration(dur+150) * time.Millisecond):
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionStopDestroyBlock), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
	// Verify server actually broke the block (S2CPlayBlockUpdate) instead of blindly claiming success.
	for i := 0; i < 6; i++ {
		time.Sleep(50 * time.Millisecond)
		if tb.World.GetBlockName(bx, by, bz) != blk {
			return blk, ""
		}
	}
	return "", "not_broken"
}

func (tb *Toolbox) Dig(ctx context.Context, args map[string]any) map[string]any {
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式保护区，无法破坏方块；如需采集请离开保护区。"}
	}

	if hasXYZ(args) {
		bx, by, bz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		px, py, pz := tb.World.Pos()
		if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py+1.62, pz) > 4.4 {
			tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 9*time.Second)
		}
		if tb.isAdventure() {
			return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式保护区，无法破坏方块。"}
		}
		dugName, reason := tb.digBlockAt(ctx, bx, by, bz)
		if reason != "" {
			hint := "未能破坏该方块。"
			if reason == "out_of_reach" {
				hint = "目标方块超过 4.5 格够不到，请先走近或先挖掉脚下/表层的方块再往下挖。"
			} else if reason == "not_broken" {
				hint = "服务端未确认方块被破坏（可能被挡住、距离过远或工具不对），请不要假设已挖通。"
			}
			return map[string]any{"ok": false, "reason": reason, "pos": [3]int{bx, by, bz}, "hint": hint}
		}
		return map[string]any{"ok": true, "dug": dugName, "pos": [3]int{bx, by, bz}}
	}

	kw := strings.ToLower(strArg(args, "block"))
	if kw == "" {
		return map[string]any{"ok": false, "reason": "missing_target", "hint": "请提供坐标或 block 关键词"}
	}
	maxCount := int(numArg(args, "count", 3))
	if maxCount < 1 {
		maxCount = 1
	} else if maxCount > 6 {
		maxCount = 6
	}

	cands := tb.findBlocksByKeyword(kw, 16, 24)
	if len(cands) == 0 {
		return map[string]any{"ok": false, "reason": "none_dug", "hint": fmt.Sprintf("附近没找到可采集的 %s。", kw)}
	}

	dug := 0
	summary := map[string]int{}
	for _, pos := range cands {
		if dug >= maxCount {
			break
		}
		blk := tb.World.GetBlockName(pos[0], pos[1], pos[2])
		if world.IsAir(blk) || world.IsLiquid(blk) {
			continue
		}
		// Preserve bottom block of sugar_cane so it regrows
		if blk == "sugar_cane" && tb.World.GetBlockName(pos[0], pos[1]-1, pos[2]) != "sugar_cane" {
			continue
		}
		px, py, pz := tb.World.Pos()
		if dist3(float64(pos[0])+0.5, float64(pos[1])+0.5, float64(pos[2])+0.5, px, py, pz) > 4.2 {
			res := tb.Ctrl.Goto(ctx, float64(pos[0])+0.5, float64(pos[1]), float64(pos[2])+0.5, 2.8, 7*time.Second)
			if !res.OK {
				continue
			}
		}
		if tb.isAdventure() {
			break
		}
		dugName, reason := tb.digBlockAt(ctx, pos[0], pos[1], pos[2])
		if reason == "cancelled" {
			break
		}
		if reason == "" {
			dug++
			summary[dugName]++
		}
	}
	if dug == 0 {
		return map[string]any{"ok": false, "reason": "none_dug", "hint": fmt.Sprintf("附近没找到可采集的 %s。", kw)}
	}
	return map[string]any{"ok": true, "dug": dug, "items": summary}
}

type placeSupport struct {
	refX, refY, refZ int
	face             int32
	cx, cy, cz       float32
}

// findPlaceSupport finds an adjacent solid block to place against (preferring below/top-face first).
func (tb *Toolbox) findPlaceSupport(tx, ty, tz int, onlyBelow bool) (placeSupport, bool) {
	candidates := []placeSupport{
		{tx, ty - 1, tz, 1, 0.5, 1.0, 0.5}, // Top of block below
	}
	if !onlyBelow {
		candidates = append(candidates,
			placeSupport{tx, ty, tz + 1, 2, 0.5, 0.5, 0.0}, // North face of +Z neighbor
			placeSupport{tx, ty, tz - 1, 3, 0.5, 0.5, 1.0}, // South face of -Z neighbor
			placeSupport{tx + 1, ty, tz, 4, 0.0, 0.5, 0.5}, // West face of +X neighbor
			placeSupport{tx - 1, ty, tz, 5, 1.0, 0.5, 0.5}, // East face of -X neighbor
			placeSupport{tx, ty + 1, tz, 0, 0.5, 0.0, 0.5}, // Bottom of block above
		)
	}
	for _, c := range candidates {
		blk := tb.World.GetBlockName(c.refX, c.refY, c.refZ)
		if world.IsSolid(blk) {
			return c, true
		}
	}
	return placeSupport{}, false
}

func (tb *Toolbox) Place(ctx context.Context, args map[string]any) map[string]any {
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式保护区，无法放置方块；如需建造请离开保护区。"}
	}
	itemKw := strings.ToLower(strArg(args, "item"))
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要放置的物品名称。"}
	}
	slot := tb.World.FindHotbarSlot(func(n string) bool { return n == itemKw || strings.Contains(n, itemKw) })
	if slot < 0 {
		if tb.hasItemInInventory(itemKw) {
			return map[string]any{"ok": false, "reason": "item_not_in_hotbar", "item": itemKw, "hint": fmt.Sprintf("%s 在背包里但不在快捷栏，当前仅支持放置快捷栏物品。", itemKw)}
		}
		return map[string]any{"ok": false, "reason": "no_item", "item": itemKw, "hint": fmt.Sprintf("背包里没有 %s，先 observe 看背包。", itemKw)}
	}
	tb.selectHotbar(slot)
	heldName := tb.World.HeldItem().Name

	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	yawDeg := tb.World.Yaw
	tb.World.Mu.RUnlock()

	isSeed := strings.Contains(heldName, "seed") || heldName == "carrot" || heldName == "potato"
	var tx, ty, tz int
	if isSeed {
		foundSoil := false
		if hasXYZ(args) {
			rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
			if world.IsAir(tb.World.GetBlockName(rx, ry, rz)) && tb.World.GetBlockName(rx, ry-1, rz) == "farmland" {
				tx, ty, tz = rx, ry, rz
				foundSoil = true
			}
		}
		if !foundSoil {
			for _, s := range tb.findBlocksByKeyword("farmland", 6, 24) {
				if world.IsAir(tb.World.GetBlockName(s[0], s[1]+1, s[2])) {
					tx, ty, tz = s[0], s[1]+1, s[2]
					foundSoil = true
					break
				}
			}
		}
		if !foundSoil {
			return map[string]any{"ok": false, "reason": "no_empty_farmland", "hint": "附近 6 格内没有空耕地了。"}
		}
	} else if hasXYZ(args) {
		tx = int(math.Round(numArg(args, "x", px)))
		ty = int(math.Round(numArg(args, "y", py)))
		tz = int(math.Round(numArg(args, "z", pz)))
	} else if heldName == "torch" || strings.HasSuffix(heldName, "_torch") {
		tx, ty, tz = int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	} else {
		rad := float64(yawDeg) * math.Pi / 180.0
		tx = int(math.Floor(px - math.Sin(rad)*1.5))
		ty = int(math.Floor(py))
		tz = int(math.Floor(pz + math.Cos(rad)*1.5))
	}

	if dist3(float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, px, py, pz) > 4.0 {
		tb.Ctrl.Goto(ctx, float64(tx)+0.5, float64(ty), float64(tz)+0.5, 2.5, 8*time.Second)
	}
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式保护区，无法放置方块。"}
	}

	sup, ok := tb.findPlaceSupport(tx, ty, tz, isSeed)
	if !ok {
		return map[string]any{"ok": false, "reason": "no_support", "hint": "目标周围没有实体支撑方块，换个靠地或靠墙的坐标再放。"}
	}

	tb.Ctrl.LookAt(float64(sup.refX)+float64(sup.cx), float64(sup.refY)+float64(sup.cy), float64(sup.refZ)+float64(sup.cz))
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn,
		pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(sup.refX, sup.refY, sup.refZ)),
		pk.VarInt(sup.face),
		pk.Float(sup.cx), pk.Float(sup.cy), pk.Float(sup.cz),
		pk.Boolean(false), pk.Boolean(false),
		pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(150 * time.Millisecond)
	return map[string]any{"ok": true, "placed": heldName, "pos": [3]int{tx, ty, tz}}
}

func (tb *Toolbox) Use(ctx context.Context, args map[string]any) map[string]any {
	act := strArg(args, "action")
	switch act {
	case "eat":
		return tb.useEat(ctx)
	case "attack":
		return tb.useAttack(ctx, args)
	case "sleep":
		return tb.useSleep(ctx, args)
	case "chest":
		return tb.useChest(ctx, args)
	case "craft":
		return tb.useCraft(args)
	case "smelt":
		return tb.useSmelt(ctx, args)
	case "trade":
		return tb.useTrade(ctx, args)
	case "interact":
		return tb.useInteract(ctx, args)
	case "equip":
		return tb.useEquip(args)
	case "drop":
		return tb.useDrop(args)
	case "dismount":
		return tb.useDismount()
	default:
		return map[string]any{"ok": false, "reason": "unknown_use:" + act, "hint": "支持的 action: eat, attack, sleep, chest, craft, smelt, trade, interact, equip, drop, dismount"}
	}
}

func (tb *Toolbox) useEat(ctx context.Context) map[string]any {
	tb.World.Mu.RLock()
	food := tb.World.Food
	tb.World.Mu.RUnlock()
	if food >= 20 {
		return map[string]any{"ok": true, "alreadyFull": true, "food": 20, "hint": "饱食度已满，不用再吃了。"}
	}
	slot := tb.World.FindHotbarSlot(func(n string) bool { return world.FoodNames[n] })
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "no_food", "hint": "快捷栏里没有食物。"}
	}
	tb.Ctrl.Stop()
	tb.selectHotbar(slot)
	ateName := tb.World.HeldItem().Name
	tb.World.Mu.RLock()
	yaw, pitch := tb.World.Yaw, tb.World.Pitch
	tb.World.Mu.RUnlock()

	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
	select {
	case <-ctx.Done():
	case <-time.After(1800 * time.Millisecond):
	}
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionReleaseUseItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
	tb.World.Mu.RLock()
	newFood := tb.World.Food
	tb.World.Mu.RUnlock()
	return map[string]any{"ok": true, "ate": ateName, "food": newFood}
}

func (tb *Toolbox) useAttack(ctx context.Context, args map[string]any) map[string]any {
	wanted := strings.ToLower(strArg(args, "target"))
	target := tb.findNearestHostile(18, wanted)
	if target == nil {
		return map[string]any{"ok": false, "reason": "no_target", "hint": "附近同高度没有敌怪。"}
	}
	// Prefer diamond/netherite sword, then any sword, then axe (not pickaxe)
	if sword := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, "diamond_sword") || strings.Contains(n, "netherite_sword") }); sword >= 0 {
		tb.selectHotbar(sword)
	} else if sword := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, "sword") }); sword >= 0 {
		tb.selectHotbar(sword)
	} else if axe := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, "axe") && !strings.Contains(n, "pickaxe") }); axe >= 0 {
		tb.selectHotbar(axe)
	}

	maxSec := numArg(args, "count", 5)
	if maxSec < 3 {
		maxSec = 3
	} else if maxSec > 10 {
		maxSec = 10
	}
	deadline := time.Now().Add(time.Duration(maxSec*1000) * time.Millisecond)

	hits := 0
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		tb.World.Mu.RLock()
		e, exists := tb.World.Entities[target.ID]
		var ex, ey, ez float64
		if exists {
			ex, ey, ez = e.X, e.Y, e.Z
		}
		px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
		tb.World.Mu.RUnlock()
		if !exists {
			break
		}
		d := dist3(ex, ey, ez, px, py, pz)
		if d > 20 || math.Abs(ey-py) > 5 {
			break
		}
		if d > 3.0 {
			tb.Ctrl.Goto(ctx, ex, ey, ez, 2.5, 2500*time.Millisecond)
		}
		tb.Ctrl.LookAt(ex, ey+1.0, ez)
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(target.ID)))
		hits++
		select {
		case <-ctx.Done():
			break
		case <-time.After(600 * time.Millisecond):
		}
	}

	tb.World.Mu.RLock()
	_, stillAlive := tb.World.Entities[target.ID]
	hp := int(math.Round(float64(tb.World.Health)))
	tb.World.Mu.RUnlock()
	return map[string]any{
		"ok":       true,
		"target":   target.TypeName,
		"hits":     hits,
		"defeated": !stillAlive,
		"hp":       hp,
	}
}

func (tb *Toolbox) useSleep(ctx context.Context, args map[string]any) map[string]any {
	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		tb.Ctrl.Goto(ctx, float64(rx)+0.5, float64(ry), float64(rz)+0.5, 2.0, 9*time.Second)
		if world.IsBed(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		beds := tb.findBlocksByKeyword("_bed", 12, 1)
		if len(beds) > 0 {
			bx, by, bz = beds[0][0], beds[0][1], beds[0][2]
			found = true
			tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 9*time.Second)
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "not_a_bed", "hint": "附近没有可睡的床。"}
	}
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(600 * time.Millisecond)
	return map[string]any{"ok": true, "bed": [3]int{bx, by, bz}}
}

func (tb *Toolbox) useChest(ctx context.Context, args map[string]any) map[string]any {
	op := strArg(args, "op")
	if op == "" {
		op = strArg(args, "chest_op")
	}
	if op == "" {
		op = "inspect"
	}

	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		tb.Ctrl.Goto(ctx, float64(rx)+0.5, float64(ry)+1.0, float64(rz)+0.5, 2.5, 9*time.Second)
		if world.IsContainer(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		cands := tb.findBlocksMatching(world.IsContainer, 12, 1)
		if len(cands) > 0 {
			bx, by, bz = cands[0][0], cands[0][1], cands[0][2]
			found = true
			tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by)+1.0, float64(bz)+0.5, 2.5, 9*time.Second)
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "not_found", "hint": "附近 12 格内没找到箱子或木桶。"}
	}
	px, py, pz := tb.World.Pos()
	if dist3(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, px, py, pz) > 4.5 {
		return map[string]any{"ok": false, "reason": "too_far", "hint": "走不到箱子旁。"}
	}

	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(350 * time.Millisecond)

	tb.World.Mu.RLock()
	winID := tb.World.OpenWindowID
	tb.World.Mu.RUnlock()

	raw := tb.RCON.ExecOne(fmt.Sprintf("data get block %d %d %d Items", bx, by, bz))
	total, items := rcon.ParseChestItems(raw)
	if winID != 0 {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerClose, pk.VarInt(winID)))
	}

	if op == "inspect" {
		return map[string]any{
			"ok":    true,
			"op":    op,
			"pos":   [3]int{bx, by, bz},
			"total": total,
			"items": items,
		}
	}
	return map[string]any{
		"ok":     false,
		"op":     op,
		"reason": "chest_transfer_unsupported",
		"pos":    [3]int{bx, by, bz},
		"total":  total,
		"items":  items,
		"hint":   "已查看箱子内容；当前 Go 客户端暂不支持自动拿取/存入箱子物品。",
	}
}

func (tb *Toolbox) useCraft(args map[string]any) map[string]any {
	item := strArg(args, "item")
	if item == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要合成的物品名称。"}
	}
	return map[string]any{
		"ok":     false,
		"reason": "craft_unsupported",
		"item":   item,
		"hint":   "当前 Go 客户端暂不支持自动合成，可查看附近箱子或改做其他探索与采集。",
	}
}

func parseFurnaceSNBT(raw string) (input, fuel, output any) {
	depth := 0
	start := -1
	inStr := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '"' && (i == 0 || raw[i-1] != '\\') {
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
				obj := raw[start : i+1]
				start = -1
				ms := reFurnSlot.FindStringSubmatch(obj)
				mc := reFurnCount.FindStringSubmatch(obj)
				mi := reFurnID.FindStringSubmatch(obj)
				if len(ms) < 2 || len(mc) < 2 || len(mi) < 2 {
					continue
				}
				slot, _ := strconv.Atoi(ms[1])
				label := fmt.Sprintf("%sx%s", mi[1], mc[1])
				switch slot {
				case 0:
					input = label
				case 1:
					fuel = label
				case 2:
					output = label
				}
			}
		}
	}
	return input, fuel, output
}

func (tb *Toolbox) useSmelt(ctx context.Context, args map[string]any) map[string]any {
	op := strArg(args, "op")
	if op == "" {
		op = "inspect"
	}
	var bx, by, bz int
	found := false
	if hasXYZ(args) {
		rx, ry, rz := int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		if world.IsFurnace(tb.World.GetBlockName(rx, ry, rz)) {
			bx, by, bz = rx, ry, rz
			found = true
		}
	}
	if !found {
		cands := tb.findBlocksMatching(world.IsFurnace, 12, 1)
		if len(cands) > 0 {
			bx, by, bz = cands[0][0], cands[0][1], cands[0][2]
			found = true
		}
	}
	if !found {
		return map[string]any{"ok": false, "reason": "no_furnace", "hint": "附近 12 格内没找到熔炉。"}
	}
	tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 2.5, 9*time.Second)
	tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn, pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(bx, by, bz)),
		pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(350 * time.Millisecond)

	tb.World.Mu.RLock()
	winID := tb.World.OpenWindowID
	tb.World.Mu.RUnlock()

	raw := tb.RCON.ExecOne(fmt.Sprintf("data get block %d %d %d Items", bx, by, bz))
	inSlot, fuelSlot, outSlot := parseFurnaceSNBT(raw)
	if winID != 0 {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerClose, pk.VarInt(winID)))
	}

	if op == "inspect" {
		return map[string]any{
			"ok":     true,
			"op":     op,
			"pos":    [3]int{bx, by, bz},
			"input":  inSlot,
			"fuel":   fuelSlot,
			"output": outSlot,
		}
	}
	return map[string]any{
		"ok":     false,
		"op":     op,
		"reason": "smelt_transfer_unsupported",
		"pos":    [3]int{bx, by, bz},
		"input":  inSlot,
		"fuel":   fuelSlot,
		"output": outSlot,
		"hint":   "已查看熔炉状态；当前 Go 客户端暂不支持自动放入/取出熔炉物品。",
	}
}

func (tb *Toolbox) useTrade(ctx context.Context, args map[string]any) map[string]any {
	v := tb.findEntityByName("villager", 14)
	if v == nil {
		return map[string]any{"ok": false, "reason": "no_villager", "hint": "附近 14 格内没有村民。"}
	}
	tb.Ctrl.Goto(ctx, v.X, v.Y, v.Z, 2.5, 9*time.Second)
	tb.Ctrl.LookAt(v.X, v.Y+1.4, v.Z)
	return map[string]any{
		"ok":          false,
		"reason":      "trade_unsupported",
		"villagerPos": [3]int{int(math.Round(v.X)), int(math.Round(v.Y)), int(math.Round(v.Z))},
		"hint":        "已走到村民旁，但当前 Go 客户端暂不支持自动交易操作。",
	}
}

func (tb *Toolbox) useInteract(ctx context.Context, args map[string]any) map[string]any {
	var equipped string
	if kw := strings.ToLower(strArg(args, "item")); kw != "" {
		slot := tb.World.FindHotbarSlot(func(n string) bool { return n == kw || strings.Contains(n, kw) })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("快捷栏里没有 %s", kw)}
		}
		tb.selectHotbar(slot)
		equipped = tb.World.HeldItem().Name
	}

	if tgt := strArg(args, "target"); tgt != "" {
		e := tb.findEntityByName(tgt, 14)
		if e == nil {
			return map[string]any{"ok": false, "reason": "entity_not_found", "hint": fmt.Sprintf("附近 14 格内没找到 %s", tgt)}
		}
		tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.5, 9*time.Second)
		tb.Ctrl.LookAt(e.X, e.Y+1.0, e.Z)
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayInteract,
			pk.VarInt(e.ID), pk.VarInt(0),
			pk.Float(0), pk.Float(0.5), pk.Float(0),
			pk.Boolean(false),
		))
		time.Sleep(300 * time.Millisecond)
		return map[string]any{
			"ok":      true,
			"action":  "use_on_entity",
			"target":  e.TypeName,
			"item":    equipped,
			"heldNow": tb.World.HeldItem().Name,
		}
	}

	var bx, by, bz int
	hasBlock := false
	if hasXYZ(args) {
		bx, by, bz = int(math.Round(numArg(args, "x", 0))), int(math.Round(numArg(args, "y", 0))), int(math.Round(numArg(args, "z", 0)))
		hasBlock = true
	} else if bkw := strings.ToLower(strArg(args, "block")); bkw != "" {
		found := tb.findBlocksByKeyword(bkw, 12, 1)
		if len(found) == 0 {
			return map[string]any{"ok": false, "reason": "block_not_found", "hint": fmt.Sprintf("附近 12 格内没找到 %s", bkw)}
		}
		bx, by, bz = found[0][0], found[0][1], found[0][2]
		hasBlock = true
	}

	if hasBlock {
		tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 9*time.Second)
		fresh := tb.World.GetBlockName(bx, by, bz)
		held := equipped
		if held == "" {
			held = tb.World.HeldItem().Name
		}
		if tb.isAdventure() && (held == "bucket" || held == "water_bucket" || held == "lava_bucket") {
			return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "冒险模式保护区内不能用桶打水或倒水。"}
		}
		tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
		if fresh == "water" || fresh == "lava" || liquidItems[held] {
			tb.World.Mu.RLock()
			yaw, pitch := tb.World.Yaw, tb.World.Pitch
			tb.World.Mu.RUnlock()
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
			time.Sleep(400 * time.Millisecond)
			return map[string]any{"ok": true, "action": "activate_item_on_block", "block": fresh, "pos": [3]int{bx, by, bz}, "item": equipped, "heldNow": tb.World.HeldItem().Name}
		}
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayUseItemOn, pk.VarInt(0),
			pk.Long(world.EncodeBlockPos(bx, by, bz)),
			pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
			pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
		))
		time.Sleep(250 * time.Millisecond)
		return map[string]any{"ok": true, "action": "activate_block", "block": fresh, "pos": [3]int{bx, by, bz}, "item": equipped}
	}

	held := equipped
	if held == "" {
		held = tb.World.HeldItem().Name
	}
	if held != "" {
		tb.World.Mu.RLock()
		yaw, pitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
		time.Sleep(350 * time.Millisecond)
		return map[string]any{"ok": true, "action": "activate_item", "item": held}
	}
	return map[string]any{"ok": false, "reason": "missing_target", "hint": "请提供 target、block/坐标 或 item。"}
}

func (tb *Toolbox) useEquip(args map[string]any) map[string]any {
	kw := strings.ToLower(strArg(args, "item"))
	if kw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要装备的物品名称。"}
	}
	slot := tb.World.FindHotbarSlot(func(n string) bool { return n == kw || strings.Contains(n, kw) })
	if slot < 0 {
		if tb.hasItemInInventory(kw) {
			return map[string]any{"ok": false, "reason": "item_not_in_hotbar", "hint": fmt.Sprintf("%s 在背包里但不在快捷栏。", kw)}
		}
		return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("背包里没有 %s", kw)}
	}
	tb.selectHotbar(slot)
	return map[string]any{"ok": true, "equipped": tb.World.HeldItem().Name, "slot": "hand"}
}

func (tb *Toolbox) useDrop(args map[string]any) map[string]any {
	if kw := strings.ToLower(strArg(args, "item")); kw != "" {
		slot := tb.World.FindHotbarSlot(func(n string) bool { return n == kw || strings.Contains(n, kw) })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_item", "hint": fmt.Sprintf("快捷栏里没有 %s", kw)}
		}
		tb.selectHotbar(slot)
	}
	held := tb.World.HeldItem()
	if held.Count <= 0 || held.Name == "" {
		return map[string]any{"ok": false, "reason": "empty_hand", "hint": "手里没有可丢弃的物品。"}
	}
	cnt := int(numArg(args, "count", 1))
	if cnt < 1 {
		cnt = 1
	}
	if cnt > int(held.Count) {
		cnt = int(held.Count)
	}
	if cnt >= int(held.Count) {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropAllItems), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
	} else {
		for i := 0; i < cnt; i++ {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(actionDropItem), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		}
	}
	return map[string]any{"ok": true, "dropped": held.Name, "count": cnt}
}

func (tb *Toolbox) useDismount() map[string]any {
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x20))) // sneak bit
	time.Sleep(150 * time.Millisecond)
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x00)))
	return map[string]any{"ok": true, "dismounted": true}
}

func (tb *Toolbox) Mark(args map[string]any) map[string]any {
	act := strArg(args, "action")
	switch act {
	case "list":
		return map[string]any{"ok": true, "marks": tb.Marks.List()}
	case "save":
		name := truncateRunes(strArg(args, "name"), 16)
		if name == "" {
			return map[string]any{"ok": false, "reason": "missing_name"}
		}
		x, y, z := tb.World.Pos()
		note := truncateRunes(strArg(args, "note"), 40)
		return tb.Marks.Save(name, [3]int{int(math.Round(x)), int(math.Round(y)), int(math.Round(z))}, note)
	case "delete":
		name := truncateRunes(strArg(args, "name"), 16)
		return tb.Marks.Remove(name)
	}
	return map[string]any{"ok": false, "reason": "unknown_action"}
}

func (tb *Toolbox) selectHotbar(slot int) {
	if slot < 0 || slot > 8 {
		return
	}
	tb.World.Mu.Lock()
	tb.World.HeldSlot = slot
	tb.World.Mu.Unlock()
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlaySetCarriedItem, pk.Short(slot)))
}

func (tb *Toolbox) hasItemInInventory(kw string) bool {
	for name, cnt := range tb.World.InvSummary() {
		if cnt > 0 && (name == kw || strings.Contains(name, kw)) {
			return true
		}
	}
	return false
}

func (tb *Toolbox) equipBestToolFor(blockName string) {
	var match func(string) bool
	switch {
	case strings.Contains(blockName, "log") || strings.Contains(blockName, "plank") || strings.Contains(blockName, "wood"):
		match = func(n string) bool { return strings.Contains(n, "axe") && !strings.Contains(n, "pickaxe") }
	case strings.Contains(blockName, "ore") || strings.Contains(blockName, "stone") || strings.Contains(blockName, "cobble") ||
		strings.Contains(blockName, "deepslate") || strings.Contains(blockName, "brick"):
		match = func(n string) bool { return strings.Contains(n, "pickaxe") }
	case strings.Contains(blockName, "dirt") || strings.Contains(blockName, "sand") || strings.Contains(blockName, "gravel") ||
		strings.Contains(blockName, "grass") || strings.Contains(blockName, "clay") || strings.Contains(blockName, "snow"):
		match = func(n string) bool { return strings.Contains(n, "shovel") }
	case strings.Contains(blockName, "leaves") || strings.Contains(blockName, "hay") || strings.Contains(blockName, "sculk"):
		match = func(n string) bool { return strings.Contains(n, "hoe") }
	default:
		return
	}
	// Prefer highest tier tool in hotbar
	tiers := []string{"netherite_", "diamond_", "iron_", "stone_", "golden_", "wooden_", ""}
	for _, tier := range tiers {
		slot := tb.World.FindHotbarSlot(func(n string) bool {
			return (tier == "" || strings.HasPrefix(n, tier)) && match(n)
		})
		if slot >= 0 {
			tb.selectHotbar(slot)
			return
		}
	}
}

func (tb *Toolbox) findNearestPlayer(maxDist float64) *world.Entity {
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	var best *world.Entity
	bestDist := maxDist
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID || e.TypeName != "player" {
			continue
		}
		d := dist3(e.X, e.Y, e.Z, px, py, pz)
		if d <= bestDist {
			bestDist = d
			cp := *e
			best = &cp
		}
	}
	return best
}

func (tb *Toolbox) findEntityByName(kw string, maxDist float64) *world.Entity {
	kw = strings.ToLower(strings.TrimSpace(kw))
	if kw == "" {
		return nil
	}
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	var best *world.Entity
	bestDist := maxDist
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID {
			continue
		}
		if strings.Contains(strings.ToLower(e.PlayerName), kw) || strings.Contains(strings.ToLower(e.TypeName), kw) {
			d := dist3(e.X, e.Y, e.Z, px, py, pz)
			if d <= bestDist {
				bestDist = d
				cp := *e
				best = &cp
			}
		}
	}
	return best
}

func (tb *Toolbox) findNearestHostile(maxDist float64, wanted string) *world.Entity {
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	var best *world.Entity
	bestDist := maxDist
	for _, e := range tb.World.Entities {
		if !world.HostileNames[e.TypeName] {
			continue
		}
		if math.Abs(e.Y-py) > 5 {
			continue
		}
		if wanted != "" && !strings.Contains(strings.ToLower(e.TypeName), wanted) {
			continue
		}
		d := dist3(e.X, e.Y, e.Z, px, py, pz)
		if d <= bestDist {
			bestDist = d
			cp := *e
			best = &cp
		}
	}
	return best
}

func (tb *Toolbox) findBlocksMatching(match func(string) bool, radius, limit int) [][3]int {
	px, py, pz := tb.World.Pos()
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	type cand struct {
		pos  [3]int
		dist float64
	}
	var cands []cand
	for dx := -radius; dx <= radius; dx++ {
		for dy := -4; dy <= 5; dy++ {
			for dz := -radius; dz <= radius; dz++ {
				name := tb.World.GetBlockName(bx+dx, by+dy, bz+dz)
				if match(name) {
					d := math.Sqrt(float64(dx*dx + dy*dy + dz*dz))
					if d <= float64(radius) {
						cands = append(cands, cand{pos: [3]int{bx + dx, by + dy, bz + dz}, dist: d})
					}
				}
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].dist < cands[j].dist })
	out := make([][3]int, 0, min(limit, len(cands)))
	for i := 0; i < len(cands) && i < limit; i++ {
		out = append(out, cands[i].pos)
	}
	return out
}

func (tb *Toolbox) findBlocksByKeyword(kw string, radius, limit int) [][3]int {
	kw = strings.ToLower(kw)
	return tb.findBlocksMatching(func(name string) bool {
		return strings.Contains(name, kw)
	}, radius, limit)
}

func (tb *Toolbox) surfaceY(x, refY, z int) int {
	for y := refY + 8; y >= refY-8; y-- {
		if world.IsPassable(tb.World.GetBlockName(x, y, z)) &&
			world.IsPassable(tb.World.GetBlockName(x, y+1, z)) &&
			world.IsSolid(tb.World.GetBlockName(x, y-1, z)) {
			return y
		}
	}
	return refY
}

func dist3(x1, y1, z1, x2, y2, z2 float64) float64 {
	dx, dy, dz := x1-x2, y1-y2, z1-z2
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

func hasXYZ(m map[string]any) bool {
	_, hx := m["x"]
	_, hy := m["y"]
	_, hz := m["z"]
	return hx && hy && hz
}

func strArg(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return strings.TrimSpace(s)
}

func numArg(m map[string]any, k string, def float64) float64 {
	if v, ok := m[k].(float64); ok && !math.IsNaN(v) && !math.IsInf(v, 0) {
		return v
	}
	return def
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// ensureUnstuckAfterTP waits briefly for the destination chunk to stream in after a teleport,
// and if the bot landed inside solid blocks or mid-air, automatically nudges it to the nearest safe standable block.
func (tb *Toolbox) ensureUnstuckAfterTP() {
	if tb.RCON == nil || tb.RCON.Password == "" {
		return
	}
	var ix, iy, iz int
	for i := 0; i < 8; i++ {
		time.Sleep(100 * time.Millisecond)
		nx, ny, nz := tb.World.Pos()
		ix, iy, iz = int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
		if tb.World.HasChunkAt(ix, iz) {
			break
		}
	}
	if !tb.World.HasChunkAt(ix, iz) {
		return
	}
	if tb.isSafeStand(ix, iy, iz) {
		return
	}
	// Search same column first, then nearby ±3 columns for a safe open standable spot
	for r := 0; r <= 3; r++ {
		for dx := -r; dx <= r; dx++ {
			for dz := -r; dz <= r; dz++ {
				if r > 0 && dx != r && dx != -r && dz != r && dz != -r {
					continue
				}
				cx, cz := ix+dx, iz+dz
				if !tb.World.HasChunkAt(cx, cz) {
					continue
				}
				sy := int(tb.safeTeleportY(cx, cz, float64(iy), true))
				if tb.isSafeStand(cx, sy, cz) {
					tb.RCON.ExecOne(fmt.Sprintf("tp %s %.1f %d %.1f", tb.Username, float64(cx)+0.5, sy, float64(cz)+0.5))
					time.Sleep(250 * time.Millisecond)
					return
				}
			}
		}
	}
}
