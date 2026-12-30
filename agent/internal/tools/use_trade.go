package tools

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

type villagerTrade struct {
	Index        int    `json:"index"`
	BuyItem      string `json:"buy"`
	BuyCount     int    `json:"buyCount"`
	BuyBItem     string `json:"buyB,omitempty"`
	BuyBCnt      int    `json:"buyBCount,omitempty"`
	SellItem     string `json:"sell"`
	SellCnt      int    `json:"sellCount"`
	SellCompsRaw string `json:"sellComponents,omitempty"`
	Uses         int    `json:"uses"`
	MaxUses      int    `json:"maxUses"`
}

var (
	reTradeUses         = regexp.MustCompile(`\buses:\s*(\d+)`)
	reTradeMaxUses      = regexp.MustCompile(`\bmaxUses:\s*(\d+)`)
	reTradeSpecialPrice = regexp.MustCompile(`\bspecialPrice:\s*(-?\d+)`)
	reSubObjID          = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
	reSubObjCount       = regexp.MustCompile(`count:\s*(\d+)`)
)

func extractNamedSubCompound(obj, key string) string {
	marker := key + ":"
	idx := strings.Index(obj, marker)
	if idx < 0 {
		return ""
	}
	braceStart := strings.IndexByte(obj[idx+len(marker):], '{')
	if braceStart < 0 {
		return ""
	}
	start := idx + len(marker) + braceStart
	depth := 0
	inStr := false
	for i := start; i < len(obj); i++ {
		c := obj[i]
		if c == '"' && (i == 0 || obj[i-1] != '\\') {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				return obj[start : i+1]
			}
		}
	}
	return ""
}

func parseItemPair(sub string) (string, int, string) {
	if sub == "" {
		return "", 0, ""
	}
	top := stripNestedFields(sub)
	mi := reSubObjID.FindStringSubmatch(top)
	if len(mi) < 2 {
		return "", 0, ""
	}
	cnt := 1
	if mc := reSubObjCount.FindStringSubmatch(top); len(mc) >= 2 {
		if n, err := strconv.Atoi(mc[1]); err == nil && n > 0 {
			cnt = n
		}
	}
	comps := extractNamedSubCompound(sub, "components")
	return mi[1], cnt, comps
}

// parseVillagerTrades parses SNBT `data get entity ... Offers.Recipes` into structured trades,
// preserving specialPrice discounts and sell item components (e.g. enchantments).
func parseVillagerTrades(raw string) []villagerTrade {
	var out []villagerTrade
	if lb := strings.IndexByte(raw, '['); lb >= 0 {
		raw = raw[lb+1:]
	}
	depth := 0
	start := -1
	inStr := false
	idx := 0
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
				buyItem, buyCnt, _ := parseItemPair(extractNamedSubCompound(obj, "buy"))
				buyBItem, buyBCnt, _ := parseItemPair(extractNamedSubCompound(obj, "buyB"))
				sellItem, sellCnt, sellComps := parseItemPair(extractNamedSubCompound(obj, "sell"))
				if buyItem == "" || sellItem == "" {
					continue
				}
				top := stripNestedFields(obj)
				if msp := reTradeSpecialPrice.FindStringSubmatch(top); len(msp) >= 2 {
					if sp, err := strconv.Atoi(msp[1]); err == nil {
						buyCnt += sp
						if buyCnt < 1 {
							buyCnt = 1
						} else if buyCnt > 64 {
							buyCnt = 64
						}
					}
				}
				uses, maxUses := 0, 12
				if mu := reTradeUses.FindStringSubmatch(top); len(mu) >= 2 {
					uses, _ = strconv.Atoi(mu[1])
				}
				if mm := reTradeMaxUses.FindStringSubmatch(top); len(mm) >= 2 {
					maxUses, _ = strconv.Atoi(mm[1])
				}
				out = append(out, villagerTrade{
					Index:        idx,
					BuyItem:      buyItem,
					BuyCount:     buyCnt,
					BuyBItem:     buyBItem,
					BuyBCnt:      buyBCnt,
					SellItem:     sellItem,
					SellCnt:      sellCnt,
					SellCompsRaw: sellComps,
					Uses:         uses,
					MaxUses:      maxUses,
				})
				idx++
			}
		}
	}
	return out
}

// snbtComponentsToGiveSpec converts a top-level SNBT `{ "minecraft:a": val1, "minecraft:b": val2 }`
// compound into Minecraft 1.20.5+/26.4.1 `/give` bracket syntax `[minecraft:a=val1,minecraft:b=val2]`.
func snbtComponentsToGiveSpec(comps string) string {
	comps = strings.TrimSpace(comps)
	if len(comps) < 2 || comps[0] != '{' || comps[len(comps)-1] != '}' {
		return ""
	}
	inner := comps[1 : len(comps)-1]
	var parts []string
	depth := 0
	inStr := false
	segStart := 0
	for i := 0; i <= len(inner); i++ {
		if i < len(inner) {
			c := inner[i]
			if c == '"' && (i == 0 || inner[i-1] != '\\') {
				inStr = !inStr
				continue
			}
			if inStr {
				continue
			}
			if c == '{' || c == '[' {
				depth++
				continue
			}
			if c == '}' || c == ']' {
				depth--
				continue
			}
			if c != ',' || depth != 0 {
				continue
			}
		}
		seg := strings.TrimSpace(inner[segStart:i])
		segStart = i + 1
		if seg == "" {
			continue
		}
		// Split first ':' outside quotes
		colonIdx := -1
		q := false
		for j := 0; j < len(seg); j++ {
			if seg[j] == '"' && (j == 0 || seg[j-1] != '\\') {
				q = !q
			} else if !q && seg[j] == ':' {
				colonIdx = j
				break
			}
		}
		if colonIdx < 0 {
			continue
		}
		k := strings.Trim(strings.TrimSpace(seg[:colonIdx]), `"`)
		v := strings.TrimSpace(seg[colonIdx+1:])
		if k != "" && v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func (tb *Toolbox) findNearestTrader(maxDist float64) *world.Entity {
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	defer tb.World.Mu.RUnlock()
	var best *world.Entity
	bestDist := maxDist
	for _, e := range tb.World.Entities {
		if e.TypeName != "villager" && e.TypeName != "wandering_trader" {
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

func (tb *Toolbox) useTrade(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = "list"
	}
	if op == "catalog" {
		prof := strings.ToLower(strings.TrimSpace(strArg(args, "profession")))
		if prof == "" {
			prof = strings.ToLower(strings.TrimSpace(strArg(args, "item")))
		}
		entries := proto.VillagerTradesByProfession(prof)
		if len(entries) == 0 {
			return map[string]any{
				"ok":     false,
				"op":     "catalog",
				"reason": "unknown_profession",
				"hint":   "请提供有效村民职业名 profession（如 librarian / armorer / toolsmith / weaponsmith / farmer / cleric / fletcher / cartographer / mason / butcher / shepherd / fisherman / leatherworker / wandering_trader）。",
			}
		}
		return map[string]any{
			"ok":         true,
			"op":         "catalog",
			"profession": prof,
			"count":      len(entries),
			"trades":     entries,
		}
	}
	hasRCON := tb.RCON != nil && tb.RCON.Password != ""
	if !hasRCON && tb.Client == nil {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法查询或执行村民交易。"}
	}

	v := tb.findNearestTrader(14)
	if v == nil {
		return map[string]any{"ok": false, "reason": "no_villager", "hint": "附近 14 格内没有村民或流浪商人。"}
	}
	if mv := tb.Ctrl.Goto(ctx, v.X, v.Y, v.Z, 2.5, 0); mv.Reason == "interrupted_by_damage" {
		return map[string]any{"ok": false, "reason": "interrupted_by_damage", "hint": "走近村民途中受到攻击，已中止。"}
	}

	// Re-read live trader coordinates after Goto!
	tb.World.Mu.RLock()
	if cur, ok := tb.World.Entities[v.ID]; ok {
		cp := *cur
		v = &cp
	}
	px, py, pz := tb.World.X, tb.World.Y, tb.World.Z
	tb.World.Mu.RUnlock()
	if dist3(v.X, v.Y+0.8, v.Z, px, py+1.62, pz) > 5.0 {
		return map[string]any{"ok": false, "reason": "too_far", "hint": "走不到村民身旁。"}
	}
	tb.Ctrl.LookAt(v.X, v.Y+1.4, v.Z)

	if !hasRCON {
		return tb.useTradeProto(ctx, v, op, args)
	}

	sel := fmt.Sprintf("@e[type=minecraft:%s,x=%.1f,y=%.1f,z=%.1f,sort=nearest,limit=1,distance=..6]", v.TypeName, v.X, v.Y, v.Z)
	raw, err := tb.RCON.ExecOne(tb.dimCmd("data get entity " + sel + " Offers.Recipes"))
	if err != nil {
		if tb.Client != nil {
			return tb.useTradeProto(ctx, v, op, args)
		}
		return map[string]any{"ok": false, "op": op, "reason": "rcon_error", "error": err.Error()}
	}
	trades := parseVillagerTrades(raw)
	if len(trades) == 0 {
		return map[string]any{
			"ok":          false,
			"reason":      "no_trades",
			"villagerPos": [3]int{int(math.Round(v.X)), int(math.Round(v.Y)), int(math.Round(v.Z))},
			"hint":        "这个村民目前没有可交易的配方（可能是无业村民或幼年村民）。",
		}
	}

	if op == "list" {
		return map[string]any{
			"ok":          true,
			"op":          "list",
			"villagerPos": [3]int{int(math.Round(v.X)), int(math.Round(v.Y)), int(math.Round(v.Z))},
			"trades":      trades,
		}
	}

	if op != "buy" {
		return map[string]any{"ok": false, "reason": "unknown_op:" + op, "hint": "trade 的 op 支持 list / buy"}
	}

	tIdx := int(numArg(args, "trade_index", 0))
	if tIdx < 0 || tIdx >= len(trades) {
		return map[string]any{"ok": false, "reason": "invalid_trade_index", "trades": trades, "hint": "trade_index 越界，请先 trade(op=list) 查看索引。"}
	}
	tr := trades[tIdx]
	times := int(numArg(args, "count", 1))
	if times < 1 {
		times = 1
	}
	remUses := tr.MaxUses - tr.Uses
	if remUses <= 0 {
		return map[string]any{"ok": false, "reason": "trade_exhausted", "hint": "该交易项已补货前售罄。"}
	}
	if times > remUses {
		times = remUses
	}

	tb.syncInventoryNow()
	inv := tb.World.InvSummary()
	needA := tr.BuyCount * times
	if inv[tr.BuyItem] < needA {
		return map[string]any{"ok": false, "reason": "missing_payment", "hint": fmt.Sprintf("缺少 %s（需要 %d，当前 %d）。", tr.BuyItem, needA, inv[tr.BuyItem])}
	}
	needB := tr.BuyBCnt * times
	if tr.BuyBItem != "" && inv[tr.BuyBItem] < needB {
		return map[string]any{"ok": false, "reason": "missing_payment", "hint": fmt.Sprintf("缺少 %s（需要 %d，当前 %d）。", tr.BuyBItem, needB, inv[tr.BuyBItem])}
	}

	// Execute clear first and verify payment was actually deducted before granting item.
	clearCmds := []string{fmt.Sprintf("clear %s minecraft:%s %d", tb.Username, tr.BuyItem, needA)}
	if tr.BuyBItem != "" && needB > 0 {
		clearCmds = append(clearCmds, fmt.Sprintf("clear %s minecraft:%s %d", tb.Username, tr.BuyBItem, needB))
	}
	clearRes, err := tb.RCON.ExecBatch(clearCmds)
	if err != nil {
		return map[string]any{"ok": false, "op": "buy", "reason": "rcon_error", "error": err.Error()}
	}
	if !verifyClearedCount(clearRes[0], needA) || (len(clearCmds) > 1 && !verifyClearedCount(clearRes[1], needB)) {
		tb.syncInventoryNow()
		return map[string]any{"ok": false, "op": "buy", "reason": "payment_clear_mismatch", "hint": "扣除交易货币失败（背包可能已变化）。"}
	}

	gotCnt := tr.SellCnt * times
	compSpec := snbtComponentsToGiveSpec(tr.SellCompsRaw)
	giveCmd := fmt.Sprintf("give %s minecraft:%s%s %d", tb.Username, tr.SellItem, compSpec, gotCnt)
	updateUsesCmd := tb.dimCmd(fmt.Sprintf("data modify entity %s Offers.Recipes[%d].uses set value %d", sel, tIdx, tr.Uses+times))
	if _, err := tb.RCON.ExecBatch([]string{giveCmd, updateUsesCmd}); err != nil {
		return map[string]any{"ok": false, "op": "buy", "reason": "rcon_error", "error": err.Error()}
	}
	tb.syncInventoryNow()

	return map[string]any{
		"ok":     true,
		"op":     "buy",
		"bought": tr.SellItem,
		"count":  gotCnt,
		"paid":   fmt.Sprintf("%sx%d", tr.BuyItem, needA),
	}
}
