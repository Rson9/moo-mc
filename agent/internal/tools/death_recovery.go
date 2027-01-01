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

// Dropped items despawn 5 minutes after death; keep the death POI slightly longer so the planner can still see it expire.
const (
	deathDespawnSec = 300
	deathPOIKeepSec = 330
	walkSpeedBPS    = 4.0 // realistic average walking speed incl. jumping/obstacles
	detourFactor    = 1.35
)

// DeathSite is the remembered place where the player died and dropped its inventory.
type DeathSite struct {
	Dim      string
	Pos      [3]int
	AtMs     int64
	Items    map[string]int
	ValueMin float64 // replacement cost of everything dropped, in minutes of re-gathering work
	Ruined   bool    // died in lava/fire/void: the drops are destroyed or unreachable
	Hostile  bool    // hostile mobs were near the death point
	Loop     bool    // died again within 90s (death loop)
}

// SnapshotDeathLoss converts the inventory at the moment of death into the dropped item multiset and its
// replacement cost in minutes (rare/enchanted gear and armor dominate; bulk filler is nearly free).
func SnapshotDeathLoss(inv [46]world.Slot) (items map[string]int, valueMin float64) {
	items = make(map[string]int)
	for i := 5; i <= 45; i++ {
		if s := inv[i]; s.Count > 0 && s.Name != "" {
			items[s.Name] += int(s.Count)
		}
	}
	for i := 5; i <= 8; i++ {
		s := inv[i]
		if s.Count <= 0 || s.Name == "" {
			continue
		}
		m := 0.5
		if ip, ok := proto.ItemProps(s.Name); ok {
			m = 2.0 * float64(ip.Armor)
		}
		if strings.HasPrefix(s.Name, "netherite_") {
			m += 10
		}
		if s.Enchanted {
			m += 4
		}
		valueMin += m
	}
	if off := inv[45]; off.Count > 0 && off.Name != "" {
		switch {
		case off.Name == "totem_of_undying":
			valueMin += 10
		case off.Name == "shield":
			valueMin += 3
		default:
			valueMin += 0.5
		}
	}
	for _, u := range ScoreInventorySlotsWithContext(inv, "overworld", "") {
		var m float64
		switch {
		case u.AssetValue >= 90:
			m = 10
		case u.AssetValue >= 75:
			m = 5
		case u.AssetValue >= 55:
			m = 2
		case u.AssetValue >= 30:
			m = 0.7
		default:
			m = 0.1
		}
		m *= 1 + math.Min(float64(u.Count-1), 63)/32
		valueMin += math.Min(m, 20)
	}
	return items, valueMin
}

// Recovery is a continuous cost/benefit estimate for walking back to a death site. There is deliberately no
// hard go/skip verdict: every obstacle (despawn deadline, other dimension, lava) only lowers the success
// probability, and the brain decides using Net together with its current task and surroundings.
type Recovery struct {
	Net       float64 // expected net gain in minutes of work (positive = worth it, larger = more worth it)
	ValueMin  float64 // replacement cost of everything dropped
	PSuccess  float64 // probability the items are still there and reachable in time
	TravelMin float64 // expected time cost of the trip (there and back toward base)
	RiskPct   float64 // chance of dying again on the way
	DistM     float64
	EtaSec    float64
	RemainSec float64
	Reason    string
}

func sigmoid(x float64) float64 { return 1 / (1 + math.Exp(-x)) }

// AssessDeathRecovery weighs the replacement value of the dropped items against the time, distance and risk of
// going back (current gear, health, night, dimension, mobs at the death point, death loops, despawn deadline).
func AssessDeathRecovery(w *world.World, s DeathSite, now time.Time) Recovery {
	r := Recovery{ValueMin: s.ValueMin}
	r.RemainSec = float64(deathDespawnSec) - float64(now.UnixMilli()-s.AtMs)/1000
	w.Mu.RLock()
	curDim := strings.TrimPrefix(w.Dimension, "minecraft:")
	if curDim == "" {
		curDim = "overworld"
	}
	dx, dy, dz := float64(s.Pos[0])+0.5-w.X, float64(s.Pos[1])-w.Y, float64(s.Pos[2])+0.5-w.Z
	armorPts, hasWeapon := 0, false
	for i := 5; i <= 8; i++ {
		if sl := w.Inv[i]; sl.Count > 0 {
			if ip, ok := proto.ItemProps(sl.Name); ok {
				armorPts += int(ip.Armor)
			}
		}
	}
	for i := 36; i <= 44; i++ {
		if sl := w.Inv[i]; sl.Count > 0 && proto.ItemHasTag(sl.Name, proto.ItemTagSword|proto.ItemTagAxe) {
			hasWeapon = true
		}
	}
	hp, food := w.Health, w.Food
	night := w.DayTime%24000 >= 13000
	w.Mu.RUnlock()

	var why []string
	r.DistM = math.Hypot(dx, dz)*detourFactor + math.Abs(dy)*1.5
	r.EtaSec = r.DistM/walkSpeedBPS + 6
	if s.Dim != curDim {
		r.EtaSec += 240 // portal hops back and forth
		why = append(why, "死亡点在另一个维度")
	}

	// Probability the drops are still there and reachable: smooth in the time margin between ETA and despawn,
	// 1.0 for ordinary drops (not capped at an arbitrary 0.9), heavily discounted only when destroyed.
	pTime := sigmoid((r.RemainSec - r.EtaSec - 15) / 20)
	pItems := 1.0
	if s.Ruined {
		pItems = 0.05
		why = append(why, "死在岩浆/火焰/虚空，掉落物多半已销毁")
	}
	if pTime < 0.5 {
		why = append(why, "走过去时掉落物多半已消失")
	}
	r.PSuccess = pTime * pItems

	risk := 0.0
	add := func(p float64, msg string) {
		risk += p
		why = append(why, msg)
	}
	if s.Hostile {
		add(0.30, "死亡点附近有敌对生物")
	}
	if s.Loop {
		add(0.30, "短时间内连续死亡")
	}
	if armorPts < 5 {
		add(0.12, "现在几乎没有护甲")
	}
	if !hasWeapon {
		add(0.12, "现在没有武器")
	}
	if hp < 14 {
		add(0.10, "血量偏低")
	}
	if food < 8 {
		add(0.06, "饥饿")
	}
	if curDim != "overworld" {
		add(0.15, "在下界/末地，地形危险")
	} else if night {
		add(0.08, "夜晚")
	}
	if r.EtaSec > 30 {
		// Continuous exposure risk that grows with travel time (no abrupt distance cliff).
		add(math.Min(0.30, (r.EtaSec-30)/300*0.30), "路程远，暴露时间长")
	}
	risk = math.Min(risk, 0.85)
	r.RiskPct = risk * 100
	r.TravelMin = r.EtaSec * 1.5 / 60
	const secondDeathPenaltyMin = 5.0
	r.Net = r.ValueMin*r.PSuccess*(1-risk) - r.TravelMin - risk*secondDeathPenaltyMin
	if len(why) == 0 {
		why = append(why, "路上基本安全")
	}
	r.Reason = strings.Join(why, "、")
	return r
}

// Brief renders the estimate as a hint for the brain: the facts and the expected net gain, leaving the decision to it.
func (r Recovery) Brief(s DeathSite) string {
	type kv struct {
		k string
		v int
	}
	var top []kv
	for k, v := range s.Items {
		top = append(top, kv{k, v})
	}
	sort.Slice(top, func(i, j int) bool {
		si, sj := itemSalienceScore(top[i].k, top[i].v), itemSalienceScore(top[j].k, top[j].v)
		if si != sj {
			return si > sj
		}
		return top[i].k < top[j].k
	})
	parts := make([]string, 0, 4)
	for i := 0; i < len(top) && i < 4; i++ {
		parts = append(parts, fmt.Sprintf("%s×%d", top[i].k, top[i].v))
	}
	return fmt.Sprintf("死亡掉落点 %s(%d,%d,%d)，主要掉落：%s，价值≈%.0f分钟工作量。距你约%.0f格(步行≈%.0f秒)，掉落物约%.0f秒后消失；取回成功率≈%.0f%%，路上再死的风险≈%.0f%%(%s)；预计净收益≈%+.0f分钟（正值越大越值得，接近0或为负就不值得）。是否回去由你结合当前任务和处境自己决定；要去就一次调用 task(action=\"start\", kind=\"recover\", to=[%d,%d,%d], radius=16)，本地引擎会自己走到该点、批量扫回全部掉落物并自动穿回最好的护甲/盾牌，无需逐步 go/pickup/equip；途中血量<10或遇强敌可随时放弃。",
		s.Dim, s.Pos[0], s.Pos[1], s.Pos[2], strings.Join(parts, "、"), r.ValueMin, r.DistM, r.EtaSec, math.Max(r.RemainSec, 0), r.PSuccess*100, r.RiskPct, r.Reason, r.Net, s.Pos[0], s.Pos[1], s.Pos[2])
}

func deathPOIStale(p POI, nowUnix int64) bool {
	return p.Kind == "death" && nowUnix-p.UpdatedAt > deathPOIKeepSec
}

// LatestDeathPOI returns the most recent non-expired death drop site in the given dimension.
func (wm *WorldMemoryStore) LatestDeathPOI(dim string) (POI, bool) {
	if wm == nil {
		return POI{}, false
	}
	dim = normalizeDimName(dim)
	now := time.Now().Unix()
	wm.mu.RLock()
	defer wm.mu.RUnlock()
	var best POI
	found := false
	for _, p := range wm.pois {
		if p.Kind != "death" || normalizeDimName(p.Dim) != dim || deathPOIStale(p, now) {
			continue
		}
		if !found || p.UpdatedAt > best.UpdatedAt {
			best = p
			found = true
		}
	}
	return best, found
}

// RecordDeath remembers the death site (queryable by the lost items' names for 5 minutes, then forgotten).
func (wm *WorldMemoryStore) RecordDeath(s DeathSite) {
	if wm == nil {
		return
	}
	wm.mu.Lock()
	defer wm.mu.Unlock()
	var deleted []POI
	for k, p := range wm.pois {
		if p.Kind == "death" {
			if old, ok := wm.delMemLocked(k); ok {
				deleted = append(deleted, old)
			}
		}
	}
	p := POI{Dim: s.Dim, Kind: "death", Block: "death_drop", Pos: s.Pos, Inspected: true, Items: s.Items, UpdatedAt: s.AtMs / 1000}
	p.Dim = normalizeDimName(p.Dim)
	p.Key = poiKey(p.Dim, p.Pos)
	wm.putMemLocked(p)
	wm.dbUpsertPOIsLocked([]POI{p}, deleted, true)
}
