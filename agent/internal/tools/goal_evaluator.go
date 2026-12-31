package tools

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// GoalOption represents one candidate physical path to satisfy a survival/progression deficit,
// scored uniformly via risk-adjusted ROI: yield / (time_cost * (1 + risk * hp_risk_scale)).
type GoalOption struct {
	Goal     string  `json:"goal"`    // food | farm_sustain | gear | storage
	Method   string  `json:"method"`  // craft_bread | chest_food | smelt_food | harvest_crops | hunt_nearby | fish_nearby | distant_village | rebuild_farm | ...
	Label    string  `json:"label"`   // concise actionable summary with concrete items/distances
	Score    float64 `json:"score"`   // 0..100 normalized ROI score
	EstSec   float64 `json:"est_sec"` // estimated completion time in seconds
	Risk     float64 `json:"risk"`    // 0..2+ risk estimate
	Yield    float64 `json:"yield"`   // expected nutrition / utility gain
	Horizon  string  `json:"horizon"` // immediate | sustainable
	Feasible bool    `json:"feasible"`
}

// scoreOptionROI maps expected yield, time cost (sec), and HP-adjusted risk to a smooth 0..100 score.
// Higher yield, shorter time, and lower risk always rank higher; low HP amplifies travel/combat risk.
func scoreOptionROI(yield, estSec, baseRisk, hp float64) float64 {
	if yield <= 0 {
		return 0
	}
	if estSec < 2.0 {
		estSec = 2.0
	}
	// Low HP amplifies risk cost smoothly (HP=20 -> 1.0x, HP=10 -> 1.6x, HP=4 -> 2.8x).
	hpRiskScale := 1.0
	if hp > 0 && hp < 18 {
		hpRiskScale = 1.0 + math.Pow((18.0-hp)/10.0, 1.35)
	}
	effectiveCost := estSec * (1.0 + baseRisk*hpRiskScale)
	roi := yield / effectiveCost // typical range: 0.02 (terrible) .. 4.0 (instant bread)
	// Saturating concave curve: roi=0.1 -> ~15, roi=0.35 -> ~45, roi=0.8 -> ~72, roi=2.0 -> ~91, roi=4.0 -> ~97.
	score := 100.0 * (1.0 - math.Exp(-1.45*roi))
	if score < 1 {
		score = 1
	} else if score > 99.5 {
		score = 99.5
	}
	return math.Round(score*10) / 10
}

// EvaluateGoalOptions computes and ranks all feasible paths to resolve active survival and
// base-economy deficits (food, sustainable farming, gear, storage) from live world state.
func (tb *Toolbox) EvaluateGoalOptions(wm SemanticWorldModel) []GoalOption {
	if tb == nil || tb.World == nil {
		return nil
	}
	px, py, pz := tb.World.Pos()
	tb.World.Mu.RLock()
	hp := float64(tb.World.Health)
	food := int(tb.World.Food)
	tMod := (tb.World.DayTime%24000 + 24000) % 24000
	isNight := tMod >= 12500 && tMod <= 23000
	tb.World.Mu.RUnlock()
	if hp <= 0 {
		hp = 20
	}
	inv := tb.World.InvSummary()
	dim := normalizeDimName(wm.Dim)
	nightRisk := 0.0
	if isNight && dim == "overworld" {
		nightRisk = 0.35
	}

	var all []GoalOption

	// --- 1. FOOD DEFICIT MULTI-PATH EVALUATOR ---
	if wm.Food.Status != "healthy" || food < 14 {
		foodOpts := tb.evalFoodOptions(wm, dim, px, py, pz, hp, nightRisk, inv)
		if wm.Food.Status == "growing" && food >= 14 {
			// Crops are already planted & growing in background (or teammate holds food) and we are not hungry:
			// keep only quick, low-friction ration options (<=45s) so barren hunting/distant village treks don't drown out progression!
			var light []GoalOption
			for _, o := range foodOpts {
				if o.EstSec <= 48 {
					light = append(light, o)
				}
			}
			sort.Slice(light, func(i, j int) bool { return light[i].Score > light[j].Score })
			if len(light) > 2 {
				light = light[:2]
			}
			all = append(all, light...)
		} else {
			all = append(all, foodOpts...)
		}
	}

	// --- 2. SUSTAINABLE FARMING EVALUATOR ---
	if dim == "overworld" && (wm.Farm.Status == "none" || wm.Farm.Status == "empty_farmland") && wm.Farm.HydratedSoilNear > 0 {
		estSec := 45.0
		if wm.Farm.Status == "empty_farmland" {
			estSec = 18.0
		}
		if !wm.Gear.HasHoe {
			estSec += 8.0
		}
		if wm.Farm.SeedsCarried == 0 {
			estSec += 15.0
		}
		// Sustainable score is boosted once immediate starvation/critical HP isn't blocking us.
		yield := 28.0
		if wm.Food.Status == "critical" && hp < 8 {
			yield = 10.0 // stabilize immediate food first, then rebuild farm
		}
		risk := 0.15 + nightRisk*0.8
		all = append(all, GoalOption{
			Goal:     "farm_sustain",
			Method:   "rebuild_farm",
			Label:    fmt.Sprintf("水边开垦/补种农田(可用湿润土%d格, 随身种子%d, 锄:%v)", wm.Farm.HydratedSoilNear, wm.Farm.SeedsCarried, wm.Gear.HasHoe),
			Score:    scoreOptionROI(yield, estSec, risk, hp),
			EstSec:   math.Round(estSec),
			Risk:     math.Round(risk*100) / 100,
			Yield:    yield,
			Horizon:  "sustainable",
			Feasible: true,
		})
	}

	// --- 3. STORAGE PRESSURE MULTI-PATH EVALUATOR ---
	if wm.Storage.InvUsed >= 26 {
		hasBundle := false
		for name, cnt := range inv {
			if cnt > 0 && isBundleItem(name) {
				hasBundle = true
				break
			}
		}
		if hasBundle {
			all = append(all, GoalOption{
				Goal:     "storage",
				Method:   "pack_bundle",
				Label:    "用随身收纳袋 use(action=bundle, op=pack) 归拢零散杂物腾格",
				Score:    scoreOptionROI(16.0, 3.0, 0.0, hp),
				EstSec:   3,
				Risk:     0,
				Yield:    16,
				Horizon:  "immediate",
				Feasible: true,
			})
		} else if inv["string"] >= 1 && inv["leather"] >= 1 {
			all = append(all, GoalOption{
				Goal:     "storage",
				Method:   "craft_bundle",
				Label:    "用 1 线 + 1 皮革直接手搓收纳袋 (bundle) 根治碎片爆仓",
				Score:    scoreOptionROI(19.0, 4.0, 0.0, hp),
				EstSec:   4,
				Risk:     0,
				Yield:    19,
				Horizon:  "sustainable",
				Feasible: true,
			})
		}
	}
	if wm.Storage.InvUsed >= 28 {
		hasTable := inv["crafting_table"] > 0
		for _, ws := range wm.Infrastructure.Workstations {
			if ws == "crafting_table" {
				hasTable = true
				break
			}
		}
		if hasTable {
			if rawItem, blkItem, crafts := FindBestCompressibleItem(inv); crafts > 0 {
				all = append(all, GoalOption{
					Goal:     "storage",
					Method:   "compress_blocks",
					Label:    fmt.Sprintf("9合1无损压缩 %s->%s×%d", rawItem, blkItem, crafts),
					Score:    scoreOptionROI(18.0, 4.0, 0.0, hp),
					EstSec:   4,
					Risk:     0,
					Yield:    18,
					Horizon:  "immediate",
					Feasible: true,
				})
			}
		}
		if wm.Infrastructure.ChestCount > 0 {
			all = append(all, GoalOption{
				Goal:     "storage",
				Method:   "stash_chest",
				Label:    fmt.Sprintf("存入附近箱子(%d个箱子)", wm.Infrastructure.ChestCount),
				Score:    scoreOptionROI(20.0, 12.0, 0.05, hp),
				EstSec:   12,
				Risk:     0.05,
				Yield:    20,
				Horizon:  "immediate",
				Feasible: true,
			})
		} else if CountPlankEquivalents(inv) >= 8 || inv["chest"] > 0 {
			all = append(all, GoalOption{
				Goal:     "storage",
				Method:   "expand_chest",
				Label:    "现场合成并放置新箱子扩容",
				Score:    scoreOptionROI(18.0, 15.0, 0.05, hp),
				EstSec:   15,
				Risk:     0.05,
				Yield:    18,
				Horizon:  "sustainable",
				Feasible: true,
			})
		}
	}

	// --- 4. GEAR / ARMOR DEFICIT EVALUATOR (including 1.21.9+ Copper transition tier!) ---
	if wm.Gear.ArmorPieces < 3 || wm.Gear.PickaxeTier == "none" || wm.Gear.PickaxeTier == "wood_or_gold" {
		ironReady := inv["iron_ingot"]
		rawIron := inv["raw_iron"]
		copperReady := inv["copper_ingot"]
		rawCopper := inv["raw_copper"]
		if ironReady >= 3 {
			all = append(all, GoalOption{
				Goal:     "gear",
				Method:   "craft_iron_gear",
				Label:    fmt.Sprintf("直接用随身铁锭×%d 合成装备/工具", ironReady),
				Score:    scoreOptionROI(22.0, 6.0, 0.0, hp),
				EstSec:   6,
				Risk:     0,
				Yield:    22,
				Horizon:  "immediate",
				Feasible: true,
			})
		} else if rawIron >= 3 {
			all = append(all, GoalOption{
				Goal:     "gear",
				Method:   "smelt_raw_iron",
				Label:    fmt.Sprintf("熔炼随身原铁×%d 升级铁装/铁镐", rawIron),
				Score:    scoreOptionROI(20.0, 35.0, 0.05, hp),
				EstSec:   35,
				Risk:     0.05,
				Yield:    20,
				Horizon:  "immediate",
				Feasible: true,
			})
		} else if copperReady >= 4 && wm.Gear.ArmorPieces < 3 {
			all = append(all, GoalOption{
				Goal:     "gear",
				Method:   "craft_copper_gear",
				Label:    fmt.Sprintf("缺铁过渡：用随身铜锭×%d 合成铜甲/铜工具(护甲与耐久优于皮/金)", copperReady),
				Score:    scoreOptionROI(16.0, 6.0, 0.0, hp),
				EstSec:   6,
				Risk:     0,
				Yield:    16,
				Horizon:  "immediate",
				Feasible: true,
			})
		} else if rawCopper >= 5 && wm.Gear.ArmorPieces < 2 {
			all = append(all, GoalOption{
				Goal:     "gear",
				Method:   "smelt_raw_copper",
				Label:    fmt.Sprintf("缺铁过渡：熔炼随身粗铜×%d 打造铜甲护身", rawCopper),
				Score:    scoreOptionROI(14.0, 30.0, 0.05, hp),
				EstSec:   30,
				Risk:     0.05,
				Yield:    14,
				Horizon:  "immediate",
				Feasible: true,
			})
		}
	}

	// --- 5. PROGRESSION, ARCHITECTURE & STRUCTURE MAINTENANCE EVALUATOR ---
	if wm.Food.Status != "critical" || food >= 16 {
		all = append(all, tb.evalProgressionAndSandboxOptions(wm, dim, px, py, pz, hp, nightRisk, inv)...)
	}

	sort.Slice(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		return all[i].EstSec < all[j].EstSec
	})
	if len(all) > 5 {
		all = all[:5]
	}
	return all
}

func (tb *Toolbox) evalFoodOptions(wm SemanticWorldModel, dim string, px, py, pz, hp, nightRisk float64, inv map[string]int) []GoalOption {
	var opts []GoalOption

	// Option A: Instant craft bread / mushroom_stew from carried wheat/hay_block/mushrooms!
	wheatEq := inv["wheat"] + inv["hay_block"]*9
	if wheatEq >= 3 {
		breads := wheatEq / 3
		if breads > 8 {
			breads = 8
		}
		yield := float64(breads) * 5.0
		estSec := 4.0
		if inv["hay_block"] > 0 && inv["wheat"] < 3 {
			estSec = 6.0
		}
		opts = append(opts, GoalOption{
			Goal:     "food",
			Method:   "craft_bread",
			Label:    fmt.Sprintf("立刻合成面包×%d (随身小麦/干草块折合%d麦)", breads, wheatEq),
			Score:    scoreOptionROI(yield, estSec, 0.0, hp),
			EstSec:   estSec,
			Risk:     0,
			Yield:    yield,
			Horizon:  "immediate",
			Feasible: true,
		})
	}
	if inv["bowl"] > 0 && inv["red_mushroom"] > 0 && inv["brown_mushroom"] > 0 {
		opts = append(opts, GoalOption{
			Goal:     "food",
			Method:   "craft_stew",
			Label:    "立刻合成蘑菇煲(碗+红棕蘑菇)",
			Score:    scoreOptionROI(12.0, 3.0, 0.0, hp),
			EstSec:   3,
			Risk:     0,
			Yield:    12,
			Horizon:  "immediate",
			Feasible: true,
		})
	}

	// Option B: Smelt carried raw meat / fish / potato / kelp in furnace (derived from vanilla smoker recipes)!
	rawFoodCnt := 0
	for itemName, cnt := range inv {
		if cnt <= 0 {
			continue
		}
		if rec, ok := proto.SmeltRecipeFor("smoker", itemName); ok {
			if outP, ok := proto.ItemProps(rec.Output); ok && outP.FoodNutrition > 0 {
				rawFoodCnt += cnt
			}
		}
	}
	if rawFoodCnt > 0 {
		batch := rawFoodCnt
		if batch > 6 {
			batch = 6
		}
		yield := float64(batch) * 6.0
		estSec := 12.0 + float64(batch)*4.0 // furnace takes 10s/item, overlaps with doing other things
		hasFurnace := false
		for _, ws := range wm.Infrastructure.Workstations {
			if strings.Contains(ws, "furnace") || ws == "smoker" {
				hasFurnace = true
				break
			}
		}
		if !hasFurnace {
			estSec += 15.0
		}
		opts = append(opts, GoalOption{
			Goal:     "food",
			Method:   "smelt_raw_food",
			Label:    fmt.Sprintf("熔炉烤熟随身生食×%d", rawFoodCnt),
			Score:    scoreOptionROI(yield, estSec, 0.05, hp),
			EstSec:   math.Round(estSec),
			Risk:     0.05,
			Yield:    yield,
			Horizon:  "immediate",
			Feasible: true,
		})
	}

	// Option C: Take stored edible food or wheat/hay from nearest remembered chest in WorldMemory!
	if tb.WorldMem != nil {
		bestDist := math.MaxFloat64
		bestQty := 0
		bestPos := [3]int{}
		bestKind := ""
		tb.WorldMem.mu.RLock()
		for _, poi := range tb.WorldMem.pois {
			if poi.Dim != dim || len(poi.Items) == 0 {
				continue
			}
			foodInChest := 0
			wheatInChest := 0
			for itemName, cnt := range poi.Items {
				if cnt <= 0 {
					continue
				}
				if isEdibleGoodFoodName(itemName) {
					foodInChest += cnt
				} else if itemName == "wheat" {
					wheatInChest += cnt
				} else if itemName == "hay_block" {
					wheatInChest += cnt * 9
				}
			}
			totalEquiv := foodInChest + wheatInChest/3
			if totalEquiv <= 0 {
				continue
			}
			d := dist3(px, py, pz, float64(poi.Pos[0])+0.5, float64(poi.Pos[1])+0.5, float64(poi.Pos[2])+0.5)
			if d < bestDist {
				bestDist = d
				bestQty = totalEquiv
				bestPos = poi.Pos
				if foodInChest > 0 {
					bestKind = "熟食"
				} else {
					bestKind = "小麦/干草块"
				}
			}
		}
		tb.WorldMem.mu.RUnlock()
		if bestQty > 0 {
			estSec := bestDist/4.3 + 4.0
			risk := math.Min(1.2, bestDist/250.0) + nightRisk*math.Min(1.0, bestDist/40.0)
			yield := math.Min(40.0, float64(bestQty)*6.0)
			opts = append(opts, GoalOption{
				Goal:     "food",
				Method:   "chest_food",
				Label:    fmt.Sprintf("去箱子[%d,%d,%d](%.0fm)取%s×%d", bestPos[0], bestPos[1], bestPos[2], bestDist, bestKind, bestQty),
				Score:    scoreOptionROI(yield, estSec, risk, hp),
				EstSec:   math.Round(estSec),
				Risk:     math.Round(risk*100) / 100,
				Yield:    yield,
				Horizon:  "immediate",
				Feasible: true,
			})
		}
	}

	// Option D: Harvest nearby mature crops or hay_block right in loaded chunks!
	hayBlocks := tb.findBlocksByKeyword("hay_block", 24, 3)
	if wm.Farm.MatureCrops > 0 || len(hayBlocks) > 0 {
		yield := float64(wm.Farm.MatureCrops)*2.5 + float64(len(hayBlocks))*15.0
		if yield > 45 {
			yield = 45
		}
		estSec := 14.0
		lbl := fmt.Sprintf("收割附近成熟作物(%d格)合面包", wm.Farm.MatureCrops)
		if len(hayBlocks) > 0 {
			lbl = fmt.Sprintf("挖取附近干草块(%d块@%v)拆小麦合大量面包", len(hayBlocks), hayBlocks[0])
			estSec = 10.0
		}
		risk := 0.08 + nightRisk*0.5
		opts = append(opts, GoalOption{
			Goal:     "food",
			Method:   "harvest_crops_or_hay",
			Label:    lbl,
			Score:    scoreOptionROI(yield, estSec, risk, hp),
			EstSec:   estSec,
			Risk:     math.Round(risk*100) / 100,
			Yield:    yield,
			Horizon:  "immediate",
			Feasible: true,
		})
	}

	// Option E: Fishing at nearby water (if holding fishing_rod or string+sticks to craft one)!
	hasRod := inv["fishing_rod"] > 0
	canCraftRod := inv["string"] >= 2 && (inv["stick"] >= 3 || CountPlankEquivalents(inv) >= 2)
	if dim == "overworld" && (hasRod || canCraftRod) && wm.Farm.HydratedSoilNear > 0 {
		estSec := 38.0
		lbl := "附近水边钓鱼并烤鱼(低风险稳产)"
		if !hasRod {
			estSec += 8.0
			lbl = "合成钓鱼竿后在附近水边钓鱼烤鱼"
		}
		risk := 0.12 + nightRisk*0.7
		opts = append(opts, GoalOption{
			Goal:     "food",
			Method:   "fish_nearby",
			Label:    lbl,
			Score:    scoreOptionROI(18.0, estSec, risk, hp),
			EstSec:   estSec,
			Risk:     math.Round(risk*100) / 100,
			Yield:    18,
			Horizon:  "immediate",
			Feasible: true,
		})
	}

	// Option F: Hunt nearby passive food animals (distinguishes LIVE visible animals vs barren area!).
	if dim == "overworld" {
		if animalName, pos, ok := tb.findNearestFoodAnimal(32); ok {
			d := dist3(px, py, pz, pos[0], pos[1], pos[2])
			estSec := d/4.3 + 22.0 // chase + kill + smelt
			risk := 0.18 + nightRisk*0.9
			opts = append(opts, GoalOption{
				Goal:     "food",
				Method:   "hunt_nearby",
				Label:    fmt.Sprintf("狩猎附近 %s(%.0fm)并烤肉", animalName, d),
				Score:    scoreOptionROI(22.0, estSec, risk, hp),
				EstSec:   math.Round(estSec),
				Risk:     math.Round(risk*100) / 100,
				Yield:    22,
				Horizon:  "immediate",
				Feasible: true,
			})
		} else {
			// Area is barren of visible animals -> high search time & outdoor travel risk!
			estSec := 115.0
			risk := 0.55 + nightRisk*1.2
			opts = append(opts, GoalOption{
				Goal:     "food",
				Method:   "hunt_explore",
				Label:    "32格内无食用动物，需外拓探索打猎(耗时高)",
				Score:    scoreOptionROI(20.0, estSec, risk, hp),
				EstSec:   estSec,
				Risk:     math.Round(risk*100) / 100,
				Yield:    20,
				Horizon:  "immediate",
				Feasible: true,
			})
		}
	}

	// Option G: Travel to nearest remembered village (explicitly distance- & risk-penalized!).
	if dim == "overworld" && tb.WorldMem != nil {
		bestDist := math.MaxFloat64
		var bestPos [3]int
		tb.WorldMem.mu.RLock()
		for _, poi := range tb.WorldMem.pois {
			if poi.Dim != dim || poi.Kind != "village" || poi.Block != "bell" {
				continue
			}
			d := dist3(px, py, pz, float64(poi.Pos[0])+0.5, float64(poi.Pos[1])+0.5, float64(poi.Pos[2])+0.5)
			if d < bestDist {
				bestDist = d
				bestPos = poi.Pos
			}
		}
		tb.WorldMem.mu.RUnlock()
		if bestDist < math.MaxFloat64 && bestDist > 24 {
			estSec := bestDist/4.3 + 25.0
			risk := math.Min(2.0, bestDist/180.0) + nightRisk*1.0
			opts = append(opts, GoalOption{
				Goal:     "food",
				Method:   "travel_village",
				Label:    fmt.Sprintf("前往已知村庄[%d,%d,%d](距离%.0fm)", bestPos[0], bestPos[1], bestPos[2], bestDist),
				Score:    scoreOptionROI(28.0, estSec, risk, hp),
				EstSec:   math.Round(estSec),
				Risk:     math.Round(risk*100) / 100,
				Yield:    28,
				Horizon:  "immediate",
				Feasible: true,
			})
		}
	}

	// Option H: Emergency bonemeal crop rush if holding bone/bone_meal + seeds + farmland.
	if dim == "overworld" && (inv["bone_meal"] > 0 || inv["bone"] > 0) && wm.Farm.SeedsCarried > 0 && (wm.Farm.Farmland > 0 || wm.Farm.GrowingCrops > 0) {
		opts = append(opts, GoalOption{
			Goal:     "food",
			Method:   "bonemeal_rush",
			Label:    "用骨粉催熟耕地作物快速收割合面包",
			Score:    scoreOptionROI(16.0, 18.0, 0.08+nightRisk*0.4, hp),
			EstSec:   18,
			Risk:     math.Round((0.08+nightRisk*0.4)*100) / 100,
			Yield:    16,
			Horizon:  "immediate",
			Feasible: true,
		})
	}

	return opts
}

// BestCombatWeaponDPS estimates effective combat DPS directly from MC 26.4.1 ItemRuntimeProps
// (covering swords, axes, copper weapons, spears, tridents, maces, and bow+arrows with zero hardcoding).
func BestCombatWeaponDPS(inv map[string]int) (dps float64, hasMelee bool, hasBow bool) {
	bestMelee := 0.0
	hasArrows := false
	for name, cnt := range inv {
		if cnt <= 0 {
			continue
		}
		isMelee := proto.ItemHasTag(name, proto.ItemTagSword|proto.ItemTagAxe|proto.ItemTagSpear) ||
			name == "trident" || name == "mace"
		if isMelee {
			if p, ok := proto.ItemProps(name); ok && p.AttackDamage > 0 {
				dmg := 1.0 + float64(p.AttackDamage)
				spd := 4.0 + float64(p.AttackSpeed)
				if spd < 0.4 {
					spd = 0.4
				}
				d := dmg * spd
				if d > bestMelee {
					bestMelee = d
				}
			}
		}
		if proto.ItemHasTag(name, proto.ItemTagArrow) || strings.HasSuffix(name, "_arrow") || name == "arrow" {
			hasArrows = true
		}
	}
	hasMelee = bestMelee > 0
	hasBow = inv["bow"] > 0 && hasArrows
	dps = bestMelee
	if hasBow && 7.5 > dps {
		dps = 7.5
	}
	return dps, hasMelee, hasBow
}

// ArmorDamageReduction computes vanilla Java Edition damage reduction fraction (0..0.90)
// directly from MC 26.4.1 ItemRuntimeProps (Armor + ArmorToughness) and Protection EPF
// evaluated against a representative 8-HP hostile hit (automatically supporting Copper/Iron/Diamond/Netherite).
func ArmorDamageReduction(inv [46]world.Slot) float64 {
	var armor, toughness, epf float64
	for _, idx := range []int{5, 6, 7, 8} {
		sl := inv[idx]
		if sl.Count <= 0 || sl.Name == "" {
			continue
		}
		if p, ok := proto.ItemProps(sl.Name); ok {
			armor += float64(p.Armor)
			toughness += float64(p.ArmorToughness)
		}
		if lvl := sl.Enchants["protection"]; lvl > 0 {
			epf += float64(lvl)
		}
	}
	if armor <= 0 && epf <= 0 {
		return 0
	}
	// Vanilla armor formula: min(20, max(A/5, A - 4*D/(T+8))) / 25
	const refDamage = 8.0
	effArmor := math.Max(armor/5.0, armor-4.0*refDamage/(toughness+8.0))
	if effArmor > 20.0 {
		effArmor = 20.0
	}
	afterArmor := 1.0 - effArmor/25.0
	// Protection EPF cap is 20 -> up to 80% additional reduction on remaining damage.
	if epf > 20.0 {
		epf = 20.0
	}
	afterEPF := afterArmor * (1.0 - epf*0.04)
	red := 1.0 - afterEPF
	if red < 0 {
		red = 0
	} else if red > 0.90 {
		red = 0.90
	}
	return math.Round(red*1000) / 1000
}

func (tb *Toolbox) evalProgressionAndSandboxOptions(wm SemanticWorldModel, dim string, px, py, pz, hp, nightRisk float64, inv map[string]int) []GoalOption {
	var opts []GoalOption

	// 1. Structure maintenance: repair damaged registered house/farm blueprints.
	for _, s := range wm.Structures {
		if s.Missing >= 3 {
			estSec := float64(s.DistM)/4.3 + float64(s.Missing)*1.8 + 8.0
			opts = append(opts, GoalOption{
				Goal:     "maintenance",
				Method:   "repair_structures",
				Label:    fmt.Sprintf("维护修复受损蓝图 %s (缺损%d/%d格, %dm) -> build(shape=repair)", s.ID, s.Missing, s.Total, s.DistM),
				Score:    scoreOptionROI(24.0, estSec, 0.08+nightRisk*0.4, hp),
				EstSec:   math.Round(estSec),
				Risk:     math.Round((0.08+nightRisk*0.4)*100) / 100,
				Yield:    24,
				Horizon:  "sustainable",
				Feasible: true,
			})
			break
		}
	}

	// 2. Post-Dragon End City & Elytra expedition (boosted when teammate is already ready/waiting!).
	hasElytra := inv["elytra"] > 0
	tb.World.Mu.RLock()
	if tb.World.Inv[6].Name == "elytra" && tb.World.Inv[6].Count > 0 {
		hasElytra = true
	}
	expLvl := int(tb.World.ExpLevel)
	tb.World.Mu.RUnlock()
	if !hasElytra && tb.WorldMem != nil {
		if _, cnt, ok := tb.WorldMem.FindChestWithItem(dim, px, py, pz, "elytra"); ok && cnt > 0 {
			hasElytra = true
		}
	}
	if !hasElytra && wm.Gear.ArmorPieces >= 3 && tb.WorldMem != nil {
		dragonSlain, ok1 := tb.WorldMem.GetFact("ender_dragon_slain")
		portalActive, ok2 := tb.WorldMem.GetFact("end_portal_active")
		if (ok1 && dragonSlain.Value == "true") || (ok2 && portalActive.Value == "true" && dim == "the_end") {
			yield := 95.0
			estSec := 75.0
			lbl := "龙已讨伐：前往末地外岛探索末地城获取鞘翅(elytra)与潜影壳"
			for _, peer := range wm.Peers {
				if peer.Ready && (strings.Contains(peer.Intent, "末地") || strings.Contains(peer.Intent, "鞘翅") || peer.Dim == "the_end") {
					yield = 120.0
					estSec = 55.0
					lbl = fmt.Sprintf("队友 %s 已备粮就绪等待：立即汇合前往末地城获取鞘翅(elytra)", peer.Name)
					break
				}
			}
			opts = append(opts, GoalOption{
				Goal:     "progression",
				Method:   "end_city_elytra",
				Label:    lbl,
				Score:    scoreOptionROI(yield, estSec, 0.25, hp),
				EstSec:   estSec,
				Risk:     0.25,
				Yield:    yield,
				Horizon:  "sustainable",
				Feasible: true,
			})
		}
	}

	// 3. Base architectural shelter design if chests/workstations exist in overworld without a registered house.
	if dim == "overworld" && wm.Infrastructure.ChestCount >= 2 {
		hasHouse := false
		for _, r := range tb.structureRecords("overworld") {
			if r.Kind == "house" {
				hasHouse = true
				break
			}
		}
		if !hasHouse && (CountPlankEquivalents(inv) >= 32 || inv["cobblestone"]+inv["stone_bricks"] >= 48) {
			siteHint := "附近平坦空地"
			if wm.VectorMap != nil && wm.VectorMap.NearestFlatSite != nil {
				fs := wm.VectorMap.NearestFlatSite
				siteHint = fmt.Sprintf("平坦选址[%d,%d,%d]", fs[0], fs[1], fs[2])
			}
			opts = append(opts, GoalOption{
				Goal:     "architecture",
				Method:   "design_base_house",
				Label:    fmt.Sprintf("在%s用 build(shape=house) 设计建造完整基地房屋(含墙顶门窗照明内饰)", siteHint),
				Score:    scoreOptionROI(32.0, 55.0, 0.1+nightRisk*0.5, hp),
				EstSec:   55,
				Risk:     math.Round((0.1+nightRisk*0.5)*100) / 100,
				Yield:    32,
				Horizon:  "sustainable",
				Feasible: true,
			})
		}
	}

	// 4. High-XP enchanting / anvil gear upgrade when carrying >= 15 levels.
	if expLvl >= 15 && wm.Gear.ArmorPieces >= 3 {
		hasEnchant := false
		for _, ws := range wm.Infrastructure.Workstations {
			if ws == "enchanting_table" || ws == "anvil" {
				hasEnchant = true
				break
			}
		}
		if hasEnchant || (inv["diamond"] >= 2 && inv["obsidian"] >= 4) {
			opts = append(opts, GoalOption{
				Goal:     "progression",
				Method:   "enchant_gear",
				Label:    fmt.Sprintf("当前经验等级 %d 级：利用附魔台/铁砧强化核心装备", expLvl),
				Score:    scoreOptionROI(26.0, 35.0, 0.05, hp),
				EstSec:   35,
				Risk:     0.05,
				Yield:    26,
				Horizon:  "sustainable",
				Feasible: true,
			})
		}
	}

	return opts
}
