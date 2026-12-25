package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

type placeSupport struct {
	refX, refY, refZ int
	face             int32
	cx, cy, cz       float32
}

// findPlaceSupport finds an adjacent solid block to place against, preferring the closest visible face to player eyes.
func (tb *Toolbox) findPlaceSupport(tx, ty, tz int, eyeX, eyeY, eyeZ float64, onlyBelow bool) (placeSupport, bool) {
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
	bestIdx := -1
	bestScore := math.MaxFloat64
	for i, c := range candidates {
		blk := tb.World.GetBlockName(c.refX, c.refY, c.refZ)
		if !world.IsSolid(blk) {
			continue
		}
		// Compute hit-point distance from eyes; give floor support a slight preference for stability.
		hx := float64(c.refX) + float64(c.cx)
		hy := float64(c.refY) + float64(c.cy)
		hz := float64(c.refZ) + float64(c.cz)
		score := dist3(hx, hy, hz, eyeX, eyeY, eyeZ)
		if c.face == 1 {
			score -= 0.4
		}
		if score < bestScore {
			bestScore = score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return candidates[bestIdx], true
	}
	return placeSupport{}, false
}

func (tb *Toolbox) Place(ctx context.Context, args map[string]any) map[string]any {
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法放置方块。"}
	}
	itemKw := strings.ToLower(strArg(args, "item"))
	if itemKw == "" {
		return map[string]any{"ok": false, "reason": "missing_item", "hint": "请指定要放置的物品名称。"}
	}
	slot := tb.ensureInHotbar(func(n string) bool { return n == itemKw || strings.Contains(n, itemKw) })
	if slot < 0 {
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

	if dist3(float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, px, py+1.62, pz) > 4.4 {
		tb.Ctrl.Goto(ctx, float64(tx)+0.5, float64(ty), float64(tz)+0.5, 2.5, 8*time.Second)
	}
	if tb.isAdventure() {
		return map[string]any{"ok": false, "reason": "adventure_mode", "hint": "当前处于冒险模式，无法放置方块。"}
	}

	px, py, pz = tb.World.Pos()
	if dist3(float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, px, py+1.62, pz) > 4.6 {
		return map[string]any{"ok": false, "reason": "out_of_reach", "pos": [3]int{tx, ty, tz}, "hint": "目标坐标超过 4.5 格够不到，请先走近再放置。"}
	}

	prevBlk := tb.World.GetBlockName(tx, ty, tz)
	if !world.IsReplaceable(prevBlk) && !world.IsPassable(prevBlk) {
		return map[string]any{"ok": false, "reason": "occupied", "pos": [3]int{tx, ty, tz}, "hint": fmt.Sprintf("目标位置已有 %s，无法覆盖放置。", prevBlk)}
	}
	// If placing a solid block right inside our own feet cell (pillar-up), jump first so it places beneath our feet!
	isNonSolidItem := isSeed || strings.Contains(heldName, "torch") || strings.Contains(heldName, "carpet") ||
		strings.Contains(heldName, "sapling") || strings.Contains(heldName, "rail") || strings.Contains(heldName, "sign")
	inSelfAABB := !isNonSolidItem &&
		float64(tx) < px+0.3 && float64(tx+1) > px-0.3 &&
		float64(ty) < py+1.8 && float64(ty+1) > py &&
		float64(tz) < pz+0.3 && float64(tz+1) > pz-0.3
	if inSelfAABB {
		atFeet := tx == int(math.Floor(px)) && tz == int(math.Floor(pz)) && ty == int(math.Floor(py))
		headClear := world.IsPassable(tb.World.GetBlockName(tx, ty+2, tz))
		if atFeet && headClear && world.IsSolid(tb.World.GetBlockName(tx, ty-1, tz)) {
			tb.Ctrl.LookAt(float64(tx)+0.5, float64(ty), float64(tz)+0.5)
			tb.Ctrl.Jump(260 * time.Millisecond)
			// Wait until player's feet rise above ty+1.02 (near jump apex, ~180ms)
			jumpDeadline := time.Now().Add(360 * time.Millisecond)
			for time.Now().Before(jumpDeadline) {
				_, curY, _ := tb.World.Pos()
				if curY >= float64(ty)+1.02 {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		} else {
			return map[string]any{"ok": false, "reason": "self_overlap", "pos": [3]int{tx, ty, tz}, "hint": "目标坐标与你自己的身体重叠，请退后一格再放置（或头顶留空后在正脚下垫脚跳）。"}
		}
	}

	sup, ok := tb.findPlaceSupport(tx, ty, tz, px, py+1.62, pz, isSeed)
	if !ok {
		return map[string]any{"ok": false, "reason": "no_support", "hint": "目标周围没有实体支撑方块，换个靠地或靠墙的坐标再放。"}
	}

	supName := tb.World.GetBlockName(sup.refX, sup.refY, sup.refZ)
	needSneak := world.IsContainer(supName) || world.IsFurnace(supName) || world.IsDoor(supName) ||
		world.IsBed(supName) || supName == "crafting_table" || supName == "anvil" || supName == "enchanting_table" || supName == "lectern"
	if needSneak {
		_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x20)))
		time.Sleep(60 * time.Millisecond)
		defer func() {
			_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPlayerInput, pk.UnsignedByte(0x00)))
		}()
	}

	tb.Ctrl.LookAt(float64(sup.refX)+float64(sup.cx), float64(sup.refY)+float64(sup.cy), float64(sup.refZ)+float64(sup.cz))
	time.Sleep(60 * time.Millisecond)
	_ = tb.Client.WritePacket(pk.Marshal(
		proto.C2SPlayUseItemOn,
		pk.VarInt(0),
		pk.Long(world.EncodeBlockPos(sup.refX, sup.refY, sup.refZ)),
		pk.VarInt(sup.face),
		pk.Float(sup.cx), pk.Float(sup.cy), pk.Float(sup.cz),
		pk.Boolean(false), pk.Boolean(false),
		pk.VarInt(tb.Ctrl.NextSeq()),
	))
	_ = tb.Client.WritePacket(pk.Marshal(proto.C2SPlayPunch))
	tb.World.RecordSwing()
	for i := 0; i < 6; i++ {
		time.Sleep(50 * time.Millisecond)
		if cur := tb.World.GetBlockName(tx, ty, tz); cur != prevBlk {
			return map[string]any{"ok": true, "placed": cur, "pos": [3]int{tx, ty, tz}}
		}
	}
	return map[string]any{"ok": false, "reason": "not_placed", "pos": [3]int{tx, ty, tz}, "hint": "服务端未确认方块放置成功（可能被挡住、距离不够或物品不可放置）。"}
}
