package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/motion"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/rcon"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

var HomePos = [3]int{304, 66, -468}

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
	return []ToolDef{
		{
			Type: "function",
			Function: ToolFunction{
				Name:        "observe",
				Description: "感知四周地形、生物、玩家、可交互方块、背包与已存地标",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string", "description": "20字以内第一人称动作描述"},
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
				Description: "移动、寻路、跟随、闲逛、转身或直接传送",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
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
				Description: "破坏或采集方块（生存模式区域有效）",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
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
				Description: "放置背包中方块或物品（生存模式区域有效）",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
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
				Description: "全能交互：吃食物、攻击、睡觉、开关/存取箱子、烧炼、右键方块或生物、切换装备、丢弃物品",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
						"action":      map[string]any{"type": "string", "enum": []string{"eat", "attack", "sleep", "chest", "smelt", "interact", "equip", "drop", "dismount"}},
						"op":          map[string]any{"type": "string", "description": "inspect / take / put"},
						"item":        map[string]any{"type": "string"},
						"target":      map[string]any{"type": "string"},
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
				Description: "保存、查看或删除自定义地点书签（最多12个）",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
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
				Name:        "chat",
				Description: "在游戏聊天框发言（仅在有玩家在场或回应玩家时使用）",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"description": map[string]any{"type": "string"},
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
	x, y, z := int(math.Round(tb.World.X)), int(math.Round(tb.World.Y)), int(math.Round(tb.World.Z))
	hp, food := int(math.Round(float64(tb.World.Health))), tb.World.Food
	gm := tb.World.GameMode
	dt := tb.World.DayTime
	held := tb.World.Inv[36+tb.World.HeldSlot].Name
	tb.World.Mu.RUnlock()

	distHome := int(math.Round(math.Hypot(float64(x-HomePos[0]), float64(z-HomePos[2]))))
	timeStr := "day"
	if dt >= 12500 && dt <= 23500 {
		timeStr = "night"
	}
	return map[string]any{
		"pos":          [3]int{x, y, z},
		"distFromHome": distHome,
		"gameMode":     gm,
		"hp":           hp,
		"food":         food,
		"held":         held,
		"time":         timeStr,
	}
}

func (tb *Toolbox) Execute(ctx context.Context, name string, rawArgs string) string {
	var args map[string]any
	_ = json.Unmarshal([]byte(rawArgs), &args)
	if args == nil {
		args = map[string]any{}
	}
	if desc, _ := args["description"].(string); desc != "" && tb.OnAction != nil {
		tb.OnAction(desc)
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
	case "chat":
		msg := strArg(args, "message")
		if msg == "" {
			res = map[string]any{"ok": false, "reason": "empty_message"}
		} else if err := tb.Client.SendChat(msg); err != nil {
			res = map[string]any{"ok": false, "error": err.Error()}
		} else {
			res = map[string]any{"ok": true, "sent": msg}
		}
	default:
		res = map[string]any{"ok": false, "reason": "unknown_tool"}
	}

	b, _ := json.Marshal(res)
	return string(b)
}

func (tb *Toolbox) Observe(radius int) map[string]any {
	if radius < 4 || radius > 24 {
		radius = 16
	}
	tb.World.Mu.RLock()
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	hp, food := int(math.Round(float64(tb.World.Health))), tb.World.Food
	gm := tb.World.GameMode
	dt := tb.World.DayTime
	held := tb.World.Inv[36+tb.World.HeldSlot].Name
	chunks := tb.World.ChunksLoaded

	// Entities within radius
	type entView struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Pos  [3]int `json:"pos"`
		Dist int    `json:"dist"`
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
			Pos:  [3]int{int(math.Round(e.X)), int(math.Round(e.Y)), int(math.Round(e.Z))},
			Dist: int(math.Round(d)),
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

	sort.Slice(hostiles, func(i, j int) bool { return hostiles[i].Dist < hostiles[j].Dist })
	if len(hostiles) > 8 {
		hostiles = hostiles[:8]
	}
	sort.Slice(others, func(i, j int) bool { return others[i].Dist < others[j].Dist })
	if len(others) > 8 {
		others = others[:8]
	}

	// Notable nearby blocks (beds, chests, furnaces, crafting_table, ores, logs)
	notable := map[string][3]int{}
	for dx := -10; dx <= 10; dx++ {
		for dy := -4; dy <= 5; dy++ {
			for dz := -10; dz <= 10; dz++ {
				name := tb.World.GetBlockName(bx+dx, by+dy, bz+dz)
				if _, seen := notable[name]; seen {
					continue
				}
				if world.IsBed(name) || world.IsContainer(name) || world.IsFurnace(name) ||
					name == "crafting_table" || strings.HasSuffix(name, "_ore") || strings.HasSuffix(name, "_log") {
					notable[name] = [3]int{bx + dx, by + dy, bz + dz}
				}
			}
		}
	}

	// Sample 4 cardinal ways
	ways := [][3]int{}
	for _, d := range [][2]int{{4, 0}, {-4, 0}, {0, 4}, {0, -4}} {
		tx, tz := bx+d[0], bz+d[1]
		for ty := by + 2; ty >= by-3; ty-- {
			if world.IsPassable(tb.World.GetBlockName(tx, ty, tz)) &&
				world.IsPassable(tb.World.GetBlockName(tx, ty+1, tz)) &&
				world.IsSolid(tb.World.GetBlockName(tx, ty-1, tz)) {
				ways = append(ways, [3]int{tx, ty, tz})
				break
			}
		}
	}

	timeStr := "day"
	if dt >= 12500 && dt <= 23500 {
		timeStr = "night"
	}
	return map[string]any{
		"ok": true,
		"self": map[string]any{
			"pos":          [3]int{bx, by, bz},
			"distFromHome": int(math.Round(math.Hypot(float64(bx-HomePos[0]), float64(bz-HomePos[2])))),
			"gameMode":     gm,
			"hp":           hp,
			"food":         food,
			"held":         held,
			"time":         timeStr,
			"chunks":       chunks,
			"ways":         ways,
		},
		"players":  players,
		"hostiles": hostiles,
		"mobs":     others,
		"blocks":   notable,
		"inv":      tb.World.InvSummary(),
		"marks":    tb.Marks.List(),
	}
}

func (tb *Toolbox) Go(ctx context.Context, args map[string]any) map[string]any {
	mode := strArg(args, "mode")
	px, py, pz := tb.World.Pos()

	switch mode {
	case "turn":
		if _, hasX := args["x"]; hasX {
			tb.Ctrl.LookAt(numArg(args, "x", px), numArg(args, "y", py+1.5), numArg(args, "z", pz))
		} else {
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
		}
		return map[string]any{"ok": true, "mode": "turn"}

	case "tp":
		var tx, ty, tz float64
		found := false
		if mk := strArg(args, "mark"); mk != "" {
			if m, ok := tb.Marks.Find(mk); ok {
				tx, ty, tz = float64(m.Pos[0]), float64(m.Pos[1]), float64(m.Pos[2])
				found = true
			}
		}
		if !found && strArg(args, "target") != "" {
			if e := tb.findEntityByName(strArg(args, "target")); e != nil {
				tx, ty, tz = e.X, e.Y, e.Z
				found = true
			}
		}
		if !found {
			if _, hasX := args["x"]; hasX {
				tx = numArg(args, "x", float64(HomePos[0]))
				ty = numArg(args, "y", py)
				tz = numArg(args, "z", float64(HomePos[2]))
				found = true
			}
		}
		if !found {
			tx, ty, tz = float64(HomePos[0]), float64(HomePos[1]), float64(HomePos[2])
		}
		resp := tb.RCON.ExecOne(fmt.Sprintf("tp %s %.1f %.1f %.1f", tb.Username, math.Floor(tx)+0.5, ty, math.Floor(tz)+0.5))
		time.Sleep(400 * time.Millisecond)
		nx, ny, nz := tb.World.Pos()
		return map[string]any{
			"ok":   true,
			"mode": "tp",
			"pos":  [3]int{int(math.Round(nx)), int(math.Round(ny)), int(math.Round(nz))},
			"rcon": strings.TrimSpace(resp),
		}

	case "target":
		e := tb.findEntityByName(strArg(args, "target"))
		if e == nil {
			return map[string]any{"ok": false, "reason": "target_not_found"}
		}
		res := tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.5, 14*time.Second)
		tb.Ctrl.LookAt(e.X, e.Y+1.2, e.Z)
		return map[string]any{"ok": res.OK, "arrived": res.Arrived, "moved": res.Moved, "pos": res.Pos, "reason": res.Reason}

	case "wander":
		rad := numArg(args, "radius", 12)
		if rad < 5 || rad > 24 {
			rad = 12
		}
		ang := rand.Float64() * 2 * math.Pi
		tx := px + math.Cos(ang)*rad
		tz := pz + math.Sin(ang)*rad
		ty := tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz)))
		res := tb.Ctrl.Goto(ctx, tx, float64(ty), tz, 2.0, 14*time.Second)
		return map[string]any{"ok": res.OK, "arrived": res.Arrived, "moved": res.Moved, "pos": res.Pos, "reason": res.Reason}

	default: // point
		tx := numArg(args, "x", px)
		tz := numArg(args, "z", pz)
		ty := numArg(args, "y", float64(tb.surfaceY(int(math.Floor(tx)), int(math.Floor(py)), int(math.Floor(tz)))))
		res := tb.Ctrl.Goto(ctx, tx, ty, tz, 1.8, 15*time.Second)
		return map[string]any{"ok": res.OK, "arrived": res.Arrived, "moved": res.Moved, "pos": res.Pos, "reason": res.Reason}
	}
}

func (tb *Toolbox) Dig(ctx context.Context, args map[string]any) map[string]any {
	tb.World.Mu.RLock()
	gm := tb.World.GameMode
	tb.World.Mu.RUnlock()
	if gm == "adventure" {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前在 Moo 镇保护区（冒险模式），无法破坏方块，请到城墙外生存模式区域采集。"}
	}

	count := int(numArg(args, "count", 1))
	if count < 1 {
		count = 1
	} else if count > 6 {
		count = 6
	}

	var targets [][3]int
	if _, hasX := args["x"]; hasX {
		targets = append(targets, [3]int{int(numArg(args, "x", 0)), int(numArg(args, "y", 0)), int(numArg(args, "z", 0))})
	} else if kw := strings.ToLower(strArg(args, "block")); kw != "" {
		targets = tb.findBlocksByKeyword(kw, 14, count)
	}
	if len(targets) == 0 {
		return map[string]any{"ok": false, "reason": "block_not_found"}
	}

	dug := 0
	for _, pos := range targets {
		blk := tb.World.GetBlockName(pos[0], pos[1], pos[2])
		if world.IsAir(blk) || world.IsLiquid(blk) {
			continue
		}
		px, py, pz := tb.World.Pos()
		if math.Sqrt(math.Pow(float64(pos[0])+0.5-px, 2)+math.Pow(float64(pos[1])+0.5-py, 2)+math.Pow(float64(pos[2])+0.5-pz, 2)) > 4.2 {
			tb.Ctrl.Goto(ctx, float64(pos[0])+0.5, float64(pos[1]), float64(pos[2])+0.5, 3.6, 8*time.Second)
		}
		tb.equipBestToolFor(blk)
		dur := world.DigDurationMs(blk, tb.World.HeldItem().Name)
		if dur < 0 {
			continue
		}
		tb.Ctrl.LookAt(float64(pos[0])+0.5, float64(pos[1])+0.5, float64(pos[2])+0.5)
		packedPos := pk.Long(world.EncodeBlockPos(pos[0], pos[1], pos[2]))
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(0), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
		select {
		case <-ctx.Done():
			return map[string]any{"ok": dug > 0, "dug": dug}
		case <-time.After(time.Duration(dur+120) * time.Millisecond):
		}
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(2), packedPos, pk.Byte(1), pk.VarInt(tb.Ctrl.NextSeq())))
		dug++
		time.Sleep(150 * time.Millisecond)
	}
	return map[string]any{"ok": dug > 0, "dug": dug}
}

func (tb *Toolbox) Place(ctx context.Context, args map[string]any) map[string]any {
	tb.World.Mu.RLock()
	gm := tb.World.GameMode
	tb.World.Mu.RUnlock()
	if gm == "adventure" {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前在 Moo 镇保护区（冒险模式），无法放置方块。"}
	}
	itemKw := strings.ToLower(strArg(args, "item"))
	slot := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, itemKw) })
	if slot < 0 {
		return map[string]any{"ok": false, "reason": "item_not_in_hotbar", "item": itemKw}
	}
	tb.selectHotbar(slot)

	px, py, pz := tb.World.Pos()
	tx := int(math.Floor(numArg(args, "x", px+1)))
	ty := int(math.Floor(numArg(args, "y", py)))
	tz := int(math.Floor(numArg(args, "z", pz)))

	// Place against the block below (ty-1), face = top (1)
	refX, refY, refZ := tx, ty-1, tz
	if math.Sqrt(math.Pow(float64(refX)+0.5-px, 2)+math.Pow(float64(refY)+0.5-py, 2)+math.Pow(float64(refZ)+0.5-pz, 2)) > 4.2 {
		tb.Ctrl.Goto(ctx, float64(tx)+0.5, float64(ty), float64(tz)+0.5, 3.2, 8*time.Second)
	}
	tb.Ctrl.LookAt(float64(refX)+0.5, float64(refY)+1.0, float64(refZ)+0.5)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn,
		pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(refX, refY, refZ)),
		pk.VarInt(1), // top face
		pk.Float(0.5), pk.Float(1.0), pk.Float(0.5),
		pk.Boolean(false), pk.Boolean(false),
		pk.VarInt(tb.Ctrl.NextSeq()),
	))
	time.Sleep(150 * time.Millisecond)
	return map[string]any{"ok": true, "placed": itemKw, "pos": [3]int{tx, ty, tz}}
}

func (tb *Toolbox) Use(ctx context.Context, args map[string]any) map[string]any {
	act := strArg(args, "action")
	switch act {
	case "eat":
		tb.World.Mu.RLock()
		food := tb.World.Food
		tb.World.Mu.RUnlock()
		if food >= 20 {
			return map[string]any{"ok": true, "food": food, "note": "已经满饱食度，无需进食。"}
		}
		slot := tb.World.FindHotbarSlot(func(n string) bool { return world.FoodNames[n] })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "no_food_in_hotbar"}
		}
		tb.Ctrl.Stop()
		tb.selectHotbar(slot)
		tb.World.Mu.RLock()
		yaw, pitch := tb.World.Yaw, tb.World.Pitch
		tb.World.Mu.RUnlock()
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayUseItem, pk.VarInt(0), pk.VarInt(tb.Ctrl.NextSeq()), pk.Float(yaw), pk.Float(pitch)))
		time.Sleep(1800 * time.Millisecond)
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(5), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		tb.World.Mu.RLock()
		newFood := tb.World.Food
		tb.World.Mu.RUnlock()
		return map[string]any{"ok": true, "food": newFood}

	case "attack":
		target := tb.findNearestHostile(16)
		if target == nil {
			return map[string]any{"ok": false, "reason": "no_hostile_nearby"}
		}
		if sword := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, "sword") || strings.Contains(n, "axe") }); sword >= 0 {
			tb.selectHotbar(sword)
		}
		tb.Ctrl.Goto(ctx, target.X, target.Y, target.Z, 2.8, 6*time.Second)
		tb.Ctrl.LookAt(target.X, target.Y+1.0, target.Z)
		hits := 0
		for i := 0; i < 4; i++ {
			tb.World.Mu.RLock()
			e, exists := tb.World.Entities[target.ID]
			tb.World.Mu.RUnlock()
			if !exists {
				break
			}
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayAttack, pk.VarInt(e.ID)))
			hits++
			time.Sleep(650 * time.Millisecond)
		}
		return map[string]any{"ok": true, "target": target.TypeName, "hits": hits}

	case "sleep":
		beds := tb.findBlocksByKeyword("_bed", 16, 1)
		if len(beds) == 0 {
			return map[string]any{"ok": false, "reason": "no_bed_nearby"}
		}
		b := beds[0]
		tb.Ctrl.Goto(ctx, float64(b[0])+0.5, float64(b[1]), float64(b[2])+0.5, 2.5, 10*time.Second)
		tb.Ctrl.LookAt(float64(b[0])+0.5, float64(b[1])+0.5, float64(b[2])+0.5)
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayUseItemOn, pk.VarInt(0),
			pk.Long(world.EncodeBlockPos(b[0], b[1], b[2])),
			pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
			pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
		))
		time.Sleep(600 * time.Millisecond)
		return map[string]any{"ok": true, "bed": b}

	case "equip":
		kw := strings.ToLower(strArg(args, "item"))
		slot := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, kw) })
		if slot < 0 {
			return map[string]any{"ok": false, "reason": "item_not_in_hotbar"}
		}
		tb.selectHotbar(slot)
		return map[string]any{"ok": true, "equipped": tb.World.HeldItem().Name}

	case "drop":
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerAction, pk.VarInt(4), pk.Long(0), pk.Byte(0), pk.VarInt(tb.Ctrl.NextSeq())))
		return map[string]any{"ok": true}

	case "dismount":
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x20))) // sneak bit
		time.Sleep(150 * time.Millisecond)
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x00)))
		return map[string]any{"ok": true}

	case "interact", "chest", "smelt":
		if kw := strings.ToLower(strArg(args, "item")); kw != "" {
			if slot := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, kw) }); slot >= 0 {
				tb.selectHotbar(slot)
			}
		}
		if tgt := strArg(args, "target"); tgt != "" {
			if e := tb.findEntityByName(tgt); e != nil {
				tb.Ctrl.Goto(ctx, e.X, e.Y, e.Z, 2.8, 8*time.Second)
				tb.Ctrl.LookAt(e.X, e.Y+1.0, e.Z)
				_ = tb.Client.WritePacket(pk.Marshal(
					proto.C2SPlayInteract,
					pk.VarInt(e.ID), pk.VarInt(0),
					pk.Float(0), pk.Float(0.5), pk.Float(0),
					pk.Boolean(false),
				))
				return map[string]any{"ok": true, "interacted_entity": e.TypeName}
			}
		}
		var bx, by, bz int
		if _, hasX := args["x"]; hasX {
			bx, by, bz = int(numArg(args, "x", 0)), int(numArg(args, "y", 0)), int(numArg(args, "z", 0))
		} else {
			kw := "chest"
			if act == "smelt" {
				kw = "furnace"
			} else if tgt := strArg(args, "target"); tgt != "" {
				kw = tgt
			}
			found := tb.findBlocksByKeyword(kw, 12, 1)
			if len(found) == 0 {
				return map[string]any{"ok": false, "reason": "target_block_not_found"}
			}
			bx, by, bz = found[0][0], found[0][1], found[0][2]
		}
		tb.Ctrl.Goto(ctx, float64(bx)+0.5, float64(by), float64(bz)+0.5, 3.0, 8*time.Second)
		tb.Ctrl.LookAt(float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5)
		_ = tb.Client.WritePacket(pk.Marshal(
			proto.C2SPlayUseItemOn, pk.VarInt(0),
			pk.Long(world.EncodeBlockPos(bx, by, bz)),
			pk.VarInt(1), pk.Float(0.5), pk.Float(0.5), pk.Float(0.5),
			pk.Boolean(false), pk.Boolean(false), pk.VarInt(tb.Ctrl.NextSeq()),
		))
		time.Sleep(350 * time.Millisecond)
		if act == "chest" || act == "smelt" {
			tb.World.Mu.RLock()
			winID := tb.World.OpenWindowID
			tb.World.Mu.RUnlock()
			// Inspect chest contents via RCON data get block for 100% accuracy in 26.4.1
			raw := tb.RCON.ExecOne(fmt.Sprintf("data get block %d %d %d Items", bx, by, bz))
			if winID != 0 {
				_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayContainerClose, pk.VarInt(winID)))
			}
			return map[string]any{"ok": true, "pos": [3]int{bx, by, bz}, "contents": truncate(raw, 260)}
		}
		return map[string]any{"ok": true, "pos": [3]int{bx, by, bz}}
	}
	return map[string]any{"ok": false, "reason": "unsupported_action"}
}

func (tb *Toolbox) Mark(args map[string]any) map[string]any {
	act := strArg(args, "action")
	switch act {
	case "list":
		return map[string]any{"ok": true, "marks": tb.Marks.List()}
	case "save":
		name := strArg(args, "name")
		if name == "" {
			return map[string]any{"ok": false, "reason": "missing_name"}
		}
		x, y, z := tb.World.Pos()
		return tb.Marks.Save(name, [3]int{int(math.Round(x)), int(math.Round(y)), int(math.Round(z))}, strArg(args, "note"))
	case "delete":
		return tb.Marks.Remove(strArg(args, "name"))
	}
	return map[string]any{"ok": false, "reason": "invalid_action"}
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

func (tb *Toolbox) equipBestToolFor(blockName string) {
	want := "pickaxe"
	if strings.Contains(blockName, "log") || strings.Contains(blockName, "planks") || strings.Contains(blockName, "wood") {
		want = "axe"
	} else if strings.Contains(blockName, "dirt") || strings.Contains(blockName, "grass") || strings.Contains(blockName, "sand") || strings.Contains(blockName, "gravel") {
		want = "shovel"
	}
	if slot := tb.World.FindHotbarSlot(func(n string) bool { return strings.Contains(n, want) }); slot >= 0 {
		tb.selectHotbar(slot)
	}
}

func (tb *Toolbox) findEntityByName(kw string) *world.Entity {
	kw = strings.ToLower(kw)
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	var best *world.Entity
	bestDist := 999.0
	for _, e := range tb.World.Entities {
		if e.ID == tb.World.EntityID {
			continue
		}
		if strings.Contains(strings.ToLower(e.PlayerName), kw) || strings.Contains(strings.ToLower(e.TypeName), kw) {
			d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
			if d < bestDist {
				bestDist = d
				cp := *e
				best = &cp
			}
		}
	}
	return best
}

func (tb *Toolbox) findNearestHostile(maxDist float64) *world.Entity {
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
		d := math.Sqrt((e.X-px)*(e.X-px) + (e.Y-py)*(e.Y-py) + (e.Z-pz)*(e.Z-pz))
		if d < bestDist {
			bestDist = d
			cp := *e
			best = &cp
		}
	}
	return best
}

func (tb *Toolbox) findBlocksByKeyword(kw string, radius, limit int) [][3]int {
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
				if strings.Contains(name, kw) {
					d := math.Sqrt(float64(dx*dx + dy*dy + dz*dz))
					cands = append(cands, cand{pos: [3]int{bx + dx, by + dy, bz + dz}, dist: d})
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

func strArg(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return strings.TrimSpace(s)
}

func numArg(m map[string]any, k string, def float64) float64 {
	if v, ok := m[k].(float64); ok {
		return v
	}
	return def
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
