package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent-go/internal/proto"
	"github.com/minorcell/moo-mc/agent-go/internal/world"
)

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
