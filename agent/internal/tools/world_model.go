package tools

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/minorcell/moo-mc/agent/internal/mapvec"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

// VectorMapOverview provides O(1) persistent vector-map awareness (terrain composition, relief,
// nearest water/forest/flat buildable site across both loaded and unloaded chunks) directly in
// the perception frame so the brain does not need repeated observe(scan) queries.
type VectorMapOverview struct {
	ChunksKnown     int     `json:"chunks_known"`
	SoilPct         int     `json:"soil_pct"`
	WaterPct        int     `json:"water_pct"`
	ForestPct       int     `json:"forest_pct"`
	AvgReliefBlocks float64 `json:"avg_relief_blocks"`
	NearestWater    *[3]int `json:"nearest_water,omitempty"`
	NearestForest   *[3]int `json:"nearest_forest,omitempty"`
	NearestFlatSite *[3]int `json:"nearest_flat_site,omitempty"`
}

// SemanticWorldModel is a compact, general-purpose semantic summary of the agent's current
// survival, base infrastructure, agriculture, food economy, and gear state computed directly
// from live loaded chunks + persistent WorldMemory (zero hardcoded scripts).
type SemanticWorldModel struct {
	Dim            string             `json:"dim"`
	Farm           FarmHealthModel    `json:"farm"`
	Food           FoodEconomyModel   `json:"food"`
	Infrastructure InfrastructureInfo `json:"infrastructure"`
	Gear           GearReadinessModel `json:"gear"`
	Storage        StorageHealthModel `json:"storage"`
	GoalOptions    []GoalOption       `json:"goal_options,omitempty"`
	Structures     []StructureStatus  `json:"structures,omitempty"`
	VectorMap      *VectorMapOverview `json:"vector_map,omitempty"`
}

type FarmHealthModel struct {
	Status           string `json:"status"` // none | empty_farmland | growing | ready_harvest
	Farmland         int    `json:"farmland"`
	MatureCrops      int    `json:"mature_crops"`
	GrowingCrops     int    `json:"growing_crops"`
	HydratedSoilNear int    `json:"hydrated_soil_near"`
	SeedsCarried     int    `json:"seeds_carried"`
}

type FoodEconomyModel struct {
	Status        string `json:"status"` // critical | low | healthy
	CarriedEdible int    `json:"carried_edible"`
	StoredEdible  int    `json:"stored_edible"`
}

type InfrastructureInfo struct {
	Workstations    []string `json:"workstations"`
	ChestCount      int      `json:"chest_count"`
	BedCount        int      `json:"bed_count"`
	AutomationCount int      `json:"automation_blocks"`
}

type GearReadinessModel struct {
	ArmorPieces int    `json:"armor_pieces"`
	PickaxeTier string `json:"pickaxe_tier"`
	WeaponTier  string `json:"weapon_tier"`
	HasShield   bool   `json:"has_shield"`
	HasHoe      bool   `json:"has_hoe"`
}

type StorageHealthModel struct {
	InvUsed int `json:"inv_used"`
	InvFree int `json:"inv_free"`
}

func tierNameFromLevel(lvl int) string {
	switch lvl {
	case 5:
		return "netherite"
	case 4:
		return "diamond"
	case 3:
		return "iron"
	case 2:
		return "stone"
	case 1:
		return "wood_or_gold"
	default:
		return "none"
	}
}

func isEdibleGoodFoodName(name string) bool {
	if _, ok := safeEdibleFoodNutrition(name); ok {
		return true
	}
	return false
}

func safeEdibleFoodNutrition(name string) (int, bool) {
	switch name {
	case "cooked_beef", "cooked_porkchop", "golden_carrot", "cooked_mutton", "cooked_salmon",
		"bread", "baked_potato", "cooked_chicken", "cooked_cod", "cooked_rabbit",
		"golden_apple", "enchanted_golden_apple", "pumpkin_pie", "rabbit_stew", "mushroom_stew",
		"beetroot_soup", "apple", "carrot", "melon_slice", "sweet_berries", "glow_berries", "cookie", "dried_kelp":
		return 1, true
	}
	return 0, false
}

// ComputeSemanticWorldModel aggregates objective functional metrics of the local area and
// remembered base facilities so both Slow Brain and Fast Brain perceive structural gaps
// (e.g., destroyed farm, low food reserve, missing workstations/automation) naturally.
func (tb *Toolbox) ComputeSemanticWorldModel() SemanticWorldModel {
	var m SemanticWorldModel
	if tb == nil || tb.World == nil {
		return m
	}

	dim := tb.World.DimName()
	m.Dim = dim
	px, py, pz := tb.World.Pos()
	cx, cy, cz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))

	// 1. Section-skipping local 20-block radius scan around current position (skips empty/stone sections in O(1)).
	const scanR = 20
	wsSet := make(map[string]bool)
	var chests, beds, autoBlocks int
	var farmland, mature, growing, hydratedSoil int

	minX, maxX := cx-scanR, cx+scanR
	minY, maxY := cy-6, cy+8
	minZ, maxZ := cz-scanR, cz+scanR
	minCX, maxCX := int32(minX>>4), int32(maxX>>4)
	minCZ, maxCZ := int32(minZ>>4), int32(maxZ>>4)

	isBoringBulk := func(blk string) bool {
		return blk == "" || blk == "air" || blk == "cave_air" || blk == "void_air" ||
			blk == "stone" || blk == "deepslate" || blk == "netherrack" || blk == "bedrock" ||
			blk == "end_stone" || blk == "water"
	}

	tb.World.Mu.RLock()
	for chunkZ := minCZ; chunkZ <= maxCZ; chunkZ++ {
		cBaseZ := int(chunkZ) << 4
		lz0 := max(0, minZ-cBaseZ)
		lz1 := min(15, maxZ-cBaseZ)
		for chunkX := minCX; chunkX <= maxCX; chunkX++ {
			ch := tb.World.Chunks[world.ChunkKey{X: chunkX, Z: chunkZ}]
			if ch == nil {
				continue
			}
			cBaseX := int(chunkX) << 4
			lx0 := max(0, minX-cBaseX)
			lx1 := min(15, maxX-cBaseX)
			s0 := max(0, (minY-ch.MinY)>>4)
			s1 := min(len(ch.Sections)-1, (maxY-ch.MinY)>>4)
			for si := s0; si <= s1; si++ {
				sec := ch.Sections[si]
				if sec == nil {
					continue
				}
				if sec.Blocks == nil && isBoringBulk(proto.BlockNameByState(int32(sec.SingleState))) {
					continue
				}
				sBaseY := ch.MinY + (si << 4)
				ly0 := max(0, minY-sBaseY)
				ly1 := min(15, maxY-sBaseY)
				for ly := ly0; ly <= ly1; ly++ {
					by := sBaseY + ly
					for lz := lz0; lz <= lz1; lz++ {
						bz := cBaseZ + lz
						dz := bz - cz
						for lx := lx0; lx <= lx1; lx++ {
							st := sec.Get(lx, ly, lz)
							if st == 0 {
								continue
							}
							blk := proto.BlockNameByState(st)
							if isBoringBulk(blk) {
								continue
							}
							bx := cBaseX + lx
							dx := bx - cx
							switch blk {
							case "farmland":
								farmland++
							case "wheat", "carrots", "potatoes", "beetroots":
								if _, isMature, ok := proto.LookupCropAge(st); ok && isMature {
									mature++
								} else {
									growing++
								}
							case "crafting_table", "furnace", "blast_furnace", "smoker", "anvil", "chipped_anvil", "damaged_anvil",
								"enchanting_table", "brewing_stand", "grindstone", "smithing_table", "stonecutter", "loom":
								wsSet[blk] = true
							case "chest", "trapped_chest", "barrel", "shulker_box":
								chests++
							case "hopper", "piston", "sticky_piston", "observer", "dispenser", "dropper", "crafter", "comparator", "repeater":
								autoBlocks++
							case "dirt", "grass_block":
								if hydratedSoil < 32 && dx >= -14 && dx <= 14 && dz >= -14 && dz <= 14 &&
									world.IsAir(tb.World.GetBlockNameLocked(bx, by+1, bz)) &&
									tb.hasHydratedWaterNearbyLocked(bx, by, bz) {
									hydratedSoil++
								}
							default:
								if strings.HasSuffix(blk, "_bed") {
									beds++
								}
							}
						}
					}
				}
			}
		}
	}

	// 2. Inventory & gear readiness
	invCopy := tb.World.Inv
	tb.World.Mu.RUnlock()

	invSummary := tb.World.InvSummary()
	used := tb.InventoryUsedSlots()
	m.Storage = StorageHealthModel{InvUsed: used, InvFree: 36 - used}

	carriedFood := 0
	seedsCarried := 0
	hasHoe := false
	for name, cnt := range invSummary {
		if cnt <= 0 {
			continue
		}
		if isEdibleGoodFoodName(name) {
			carriedFood += cnt
		}
		if name == "wheat_seeds" || name == "beetroot_seeds" || name == "carrot" || name == "potato" {
			seedsCarried += cnt
		}
		if strings.HasSuffix(name, "_hoe") {
			hasHoe = true
		}
	}

	// Check remembered chests in WorldMemory for stored food & wider facility count.
	storedFood := 0
	if tb.WorldMem != nil {
		tb.WorldMem.mu.RLock()
		for _, poi := range tb.WorldMem.pois {
			if poi.Dim != normalizeDimName(dim) {
				continue
			}
			for itemName, cnt := range poi.Items {
				if cnt > 0 && isEdibleGoodFoodName(itemName) {
					storedFood += cnt
				}
			}
		}
		tb.WorldMem.mu.RUnlock()
	}

	// Armor & tools
	armorCount := 0
	for _, idx := range []int{5, 6, 7, 8} {
		if invCopy[idx].Count > 0 && invCopy[idx].Name != "" {
			armorCount++
		}
	}
	hasShield := invCopy[45].Name == "shield" || invSummary["shield"] > 0
	_, pickLvl := bestCarriedToolForSpec(invSummary, world.ToolPickaxe)
	_, swordLvl := bestCarriedToolForSpec(invSummary, world.ToolSword)
	m.Gear = GearReadinessModel{
		ArmorPieces: armorCount,
		PickaxeTier: tierNameFromLevel(int(pickLvl)),
		WeaponTier:  tierNameFromLevel(int(swordLvl)),
		HasShield:   hasShield,
		HasHoe:      hasHoe,
	}

	farmStatus := "none"
	switch {
	case mature > 0:
		farmStatus = "ready_harvest"
	case growing > 0:
		farmStatus = "growing"
	case farmland > 0:
		farmStatus = "empty_farmland"
	}
	m.Farm = FarmHealthModel{
		Status:           farmStatus,
		Farmland:         farmland,
		MatureCrops:      mature,
		GrowingCrops:     growing,
		HydratedSoilNear: hydratedSoil,
		SeedsCarried:     seedsCarried,
	}

	totalFood := carriedFood + storedFood
	foodStatus := "healthy"
	if totalFood < 4 {
		foodStatus = "critical"
	} else if totalFood < 16 {
		foodStatus = "low"
	}
	m.Food = FoodEconomyModel{
		Status:        foodStatus,
		CarriedEdible: carriedFood,
		StoredEdible:  storedFood,
	}

	wsList := make([]string, 0, len(wsSet))
	for k := range wsSet {
		wsList = append(wsList, k)
	}
	sort.Strings(wsList)
	m.Infrastructure = InfrastructureInfo{
		Workstations:    wsList,
		ChestCount:      chests,
		BedCount:        beds,
		AutomationCount: autoBlocks,
	}
	m.Structures = tb.structureStatuses(normalizeDimName(dim), px, py, pz, 64)
	if tb.MapVec != nil {
		nd := normalizeDimName(dim)
		reg := tb.MapVec.SummarizeRegion(nd, cx, cz, 4)
		if reg.ChunksKnown > 0 {
			vm := &VectorMapOverview{
				ChunksKnown:     reg.ChunksKnown,
				SoilPct:         reg.SoilPct,
				WaterPct:        reg.WaterPct,
				ForestPct:       reg.ForestPct,
				AvgReliefBlocks: reg.AvgRelief,
			}
			if wx, wz, wh, ok := tb.MapVec.NearestClass(nd, cx, cz, mapvec.ClassWater, 160); ok {
				vm.NearestWater = &[3]int{wx, wh, wz}
			}
			if fx, fz, fh, ok := tb.MapVec.NearestClass(nd, cx, cz, mapvec.ClassPlant, 160); ok {
				vm.NearestForest = &[3]int{fx, fh, fz}
			}
			if sx, sy, sz, ok := tb.MapVec.NearestFlatSite(nd, cx, cz, 16, 192); ok {
				vm.NearestFlatSite = &[3]int{sx, sy, sz}
			}
			m.VectorMap = vm
		}
	}
	m.GoalOptions = tb.EvaluateGoalOptions(m)
	return m
}

// RenderForPrompt returns a compact single-paragraph Chinese summary for Slow Brain snapshots.
func (m SemanticWorldModel) RenderForPrompt() string {
	ws := "无"
	if len(m.Infrastructure.Workstations) > 0 {
		ws = strings.Join(m.Infrastructure.Workstations, ",")
	}
	base := fmt.Sprintf(
		"农田=%s(耕地:%d, 成熟:%d, 生长中:%d, 附近水边可垦地:%d, 随身种子:%d) | 食物经济=%s(随身熟食:%d, 已知箱存:%d) | 基础设施=[工作站:%s, 附近箱子:%d, 床:%d, 自动化方块:%d] | 装备=[护甲:%d/4, 镐:%s, 武器:%s, 盾:%v, 锄:%v] | 背包=%d/36",
		m.Farm.Status, m.Farm.Farmland, m.Farm.MatureCrops, m.Farm.GrowingCrops, m.Farm.HydratedSoilNear, m.Farm.SeedsCarried,
		m.Food.Status, m.Food.CarriedEdible, m.Food.StoredEdible,
		ws, m.Infrastructure.ChestCount, m.Infrastructure.BedCount, m.Infrastructure.AutomationCount,
		m.Gear.ArmorPieces, m.Gear.PickaxeTier, m.Gear.WeaponTier, m.Gear.HasShield, m.Gear.HasHoe,
		m.Storage.InvUsed,
	)
	if len(m.GoalOptions) > 0 {
		var parts []string
		for i, o := range m.GoalOptions {
			parts = append(parts, fmt.Sprintf("%d.[%s/%s] %s (ROI分:%.0f, ~%.0fs, 险:%.2f)", i+1, o.Goal, o.Horizon, o.Label, o.Score, o.EstSec, o.Risk))
		}
		base += "\n目标达成ROI评估（高分优先）：" + strings.Join(parts, " ; ")
	}
	return base
}
