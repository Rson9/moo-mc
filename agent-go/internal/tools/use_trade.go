package tools

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type villagerTrade struct {
	Index    int    `json:"index"`
	BuyItem  string `json:"buy"`
	BuyCount int    `json:"buyCount"`
	BuyBItem string `json:"buyB,omitempty"`
	BuyBCnt  int    `json:"buyBCount,omitempty"`
	SellItem string `json:"sell"`
	SellCnt  int    `json:"sellCount"`
	Uses     int    `json:"uses"`
	MaxUses  int    `json:"maxUses"`
}

var (
	reTradeUses    = regexp.MustCompile(`\buses:\s*(\d+)`)
	reTradeMaxUses = regexp.MustCompile(`\bmaxUses:\s*(\d+)`)
	reSubObjID     = regexp.MustCompile(`id:\s*"minecraft:([^"]+)"`)
	reSubObjCount  = regexp.MustCompile(`count:\s*(\d+)`)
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

func parseItemPair(sub string) (string, int) {
	if sub == "" {
		return "", 0
	}
	mi := reSubObjID.FindStringSubmatch(sub)
	if len(mi) < 2 {
		return "", 0
	}
	cnt := 1
	if mc := reSubObjCount.FindStringSubmatch(sub); len(mc) >= 2 {
		if n, err := strconv.Atoi(mc[1]); err == nil && n > 0 {
			cnt = n
		}
	}
	return mi[1], cnt
}

// parseVillagerTrades parses SNBT `data get entity ... Offers.Recipes` into structured trades.
func parseVillagerTrades(raw string) []villagerTrade {
	var out []villagerTrade
	// Locate the opening '[' of Recipes list if present.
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
				buyItem, buyCnt := parseItemPair(extractNamedSubCompound(obj, "buy"))
				buyBItem, buyBCnt := parseItemPair(extractNamedSubCompound(obj, "buyB"))
				sellItem, sellCnt := parseItemPair(extractNamedSubCompound(obj, "sell"))
				if buyItem == "" || sellItem == "" {
					continue
				}
				uses, maxUses := 0, 12
				if mu := reTradeUses.FindStringSubmatch(obj); len(mu) >= 2 {
					uses, _ = strconv.Atoi(mu[1])
				}
				if mm := reTradeMaxUses.FindStringSubmatch(obj); len(mm) >= 2 {
					maxUses, _ = strconv.Atoi(mm[1])
				}
				out = append(out, villagerTrade{
					Index:    idx,
					BuyItem:  buyItem,
					BuyCount: buyCnt,
					BuyBItem: buyBItem,
					BuyBCnt:  buyBCnt,
					SellItem: sellItem,
					SellCnt:  sellCnt,
					Uses:     uses,
					MaxUses:  maxUses,
				})
				idx++
			}
		}
	}
	return out
}

func (tb *Toolbox) useTrade(ctx context.Context, args map[string]any) map[string]any {
	op := strings.ToLower(strArg(args, "op"))
	if op == "" {
		op = "list"
	}
	if tb.RCON == nil || tb.RCON.Password == "" {
		return map[string]any{"ok": false, "reason": "rcon_unavailable", "hint": "RCON 未配置，无法查询或执行村民交易。"}
	}

	v := tb.findEntityByName("villager", 14)
	if v == nil {
		return map[string]any{"ok": false, "reason": "no_villager", "hint": "附近 14 格内没有村民。"}
	}
	tb.Ctrl.Goto(ctx, v.X, v.Y, v.Z, 2.5, 9*time.Second)
	tb.Ctrl.LookAt(v.X, v.Y+1.4, v.Z)

	sel := fmt.Sprintf("@e[type=minecraft:villager,x=%.1f,y=%.1f,z=%.1f,sort=nearest,limit=1,distance=..6]", v.X, v.Y, v.Z)
	raw := tb.RCON.ExecOne("data get entity " + sel + " Offers.Recipes")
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

	var batch []string
	batch = append(batch, fmt.Sprintf("clear %s minecraft:%s %d", tb.Username, tr.BuyItem, needA))
	if tr.BuyBItem != "" && needB > 0 {
		batch = append(batch, fmt.Sprintf("clear %s minecraft:%s %d", tb.Username, tr.BuyBItem, needB))
	}
	gotCnt := tr.SellCnt * times
	batch = append(batch, fmt.Sprintf("give %s minecraft:%s %d", tb.Username, tr.SellItem, gotCnt))
	batch = append(batch, fmt.Sprintf("data modify entity %s Offers.Recipes[%d].uses set value %d", sel, tIdx, tr.Uses+times))
	tb.RCON.ExecBatch(batch)
	tb.syncInventoryNow()

	return map[string]any{
		"ok":     true,
		"op":     "buy",
		"bought": tr.SellItem,
		"count":  gotCnt,
		"paid":   fmt.Sprintf("%sx%d", tr.BuyItem, needA),
	}
}
