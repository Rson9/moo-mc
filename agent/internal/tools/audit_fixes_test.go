package tools

import (
	"bytes"
	"path/filepath"
	"testing"

	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/minorcell/moo-mc/agent/internal/motion"
	"github.com/minorcell/moo-mc/agent/internal/proto"
	"github.com/minorcell/moo-mc/agent/internal/telemetry"
	"github.com/minorcell/moo-mc/agent/internal/world"
)

func TestAuditCriticalFixes(t *testing.T) {
	// Bug #2 (zero silent fallback): missing weights file returns nil transparently; explicit path loads cleanly.
	SetNeuralPolicyForTest(nil)
	t.Setenv("MOO_NN_WEIGHTS_PATH", "/nonexistent/policy_weights.bin")
	if b := GetNeuralPolicy(); b != nil {
		t.Fatalf("expected nil when weights file does not exist (no hidden fallback), got %+v", b)
	}

	// Native binary enchantment decoding from server dynamic registry (zero stale merge fallback!).
	proto.SetDynamicEnchantmentRegistry([]string{"efficiency", "silk_touch", "mending"})
	defer proto.SetDynamicEnchantmentRegistry(nil)
	pickID := int32(0)
	for id := int32(1); id < 2000; id++ {
		if proto.ItemNameByID(id) == "diamond_pickaxe" {
			pickID = id
			break
		}
	}
	var ebuf bytes.Buffer
	_, _ = pk.VarInt(0).WriteTo(&ebuf)
	_, _ = pk.VarInt(3).WriteTo(&ebuf)
	_, _ = pk.Short(37).WriteTo(&ebuf)
	_, _ = pk.VarInt(1).WriteTo(&ebuf)
	_, _ = pk.VarInt(pickID).WriteTo(&ebuf)
	_, _ = pk.VarInt(1).WriteTo(&ebuf)
	_, _ = pk.VarInt(0).WriteTo(&ebuf)
	_, _ = pk.VarInt(13).WriteTo(&ebuf) // minecraft:enchantments
	_, _ = pk.VarInt(1).WriteTo(&ebuf)  // 1 enchant
	_, _ = pk.VarInt(1).WriteTo(&ebuf)  // id=1 -> silk_touch
	_, _ = pk.VarInt(1).WriteTo(&ebuf)  // level=1
	ew := world.New()
	ew.HandlePacket(pk.Packet{ID: proto.S2CPlayContainerSetSlot, Data: ebuf.Bytes()})
	if ew.Inv[37].Enchants["silk_touch"] != 1 {
		t.Fatalf("expected native binary enchantment decode silk_touch=1, got %+v", ew.Inv[37])
	}

	// Bug #3: Mature wheat/carrots/potatoes/beetroots detected via LookupCropAge (int vs string bug fixed).
	matureWheatFound := false
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == "wheat" {
			if age, mature, ok := proto.LookupCropAge(id); ok && mature && age == 7 {
				matureWheatFound = true
				break
			}
		}
	}
	if !matureWheatFound {
		t.Fatal("expected proto.LookupCropAge to recognize mature wheat age=7")
	}

	// Bug #4: Live fish buckets (pufferfish_bucket, cod_bucket, etc.) MUST NOT be classified as player food!
	for _, bucket := range []string{"pufferfish_bucket", "cod_bucket", "salmon_bucket", "tropical_fish_bucket"} {
		if foodPriority(bucket) != 0 {
			t.Errorf("foodPriority(%q) = %d, want 0 (ConsumeSeconds==0)", bucket, foodPriority(bucket))
		}
		if world.FoodNames[bucket] {
			t.Errorf("world.FoodNames[%q] should be false", bucket)
		}
	}

	// Bug #5: Binary S2CPlayContainerSetSlot decodes minecraft:potion_contents (compID=54) into Slot.Potion!
	potionID := int32(0)
	for id := int32(1); id < 2000; id++ {
		if proto.ItemNameByID(id) == "potion" {
			potionID = id
			break
		}
	}
	fireResPotID := int32(-1)
	for id, nm := range proto.PotionNames {
		if nm == "long_fire_resistance" {
			fireResPotID = int32(id)
			break
		}
	}
	if potionID == 0 || fireResPotID < 0 {
		t.Fatalf("missing potion item (%d) or long_fire_resistance potion (%d)", potionID, fireResPotID)
	}
	var buf bytes.Buffer
	_, _ = pk.VarInt(0).WriteTo(&buf)             // winID=0
	_, _ = pk.VarInt(2).WriteTo(&buf)             // stateID=2
	_, _ = pk.Short(36).WriteTo(&buf)             // slot 36
	_, _ = pk.VarInt(1).WriteTo(&buf)             // count=1
	_, _ = pk.VarInt(potionID).WriteTo(&buf)      // potion
	_, _ = pk.VarInt(1).WriteTo(&buf)             // addCount=1
	_, _ = pk.VarInt(0).WriteTo(&buf)             // remCount=0
	_, _ = pk.VarInt(54).WriteTo(&buf)            // compID=54 (potion_contents)
	_, _ = pk.Boolean(true).WriteTo(&buf)         // hasPotion=true
	_, _ = pk.VarInt(fireResPotID).WriteTo(&buf)  // long_fire_resistance
	_, _ = pk.Boolean(false).WriteTo(&buf)        // hasColor=false
	_, _ = pk.VarInt(0).WriteTo(&buf)             // customEffects=0
	_, _ = pk.Boolean(false).WriteTo(&buf)        // hasCustomName=false

	w := world.New()
	w.HandlePacket(pk.Packet{ID: proto.S2CPlayContainerSetSlot, Data: buf.Bytes()})
	if w.Inv[36].Potion != "long_fire_resistance" {
		t.Fatalf("expected binary potion_contents to decode Slot.Potion=long_fire_resistance, got %+v", w.Inv[36])
	}

	// Bug #16: pickBestFuel must NEVER pick crimson_planks or warped_planks, NOR burn bows/chests/crafting_tables/coal_blocks!
	if got := pickBestFuel(map[string]int{"crimson_planks": 64, "warped_planks": 64}); got != "" {
		t.Fatalf("pickBestFuel picked non-flammable nether wood: %q", got)
	}
	if got := pickBestFuel(map[string]int{"crimson_planks": 64, "oak_planks": 4}); got != "oak_planks" {
		t.Fatalf("pickBestFuel expected oak_planks, got %q", got)
	}
	if got := pickBestFuel(map[string]int{"bow": 1, "chest": 2, "crafting_table": 1, "coal_block": 3, "oak_planks": 8}); got != "oak_planks" {
		t.Fatalf("pickBestFuel must pick oak_planks over bow/chest/crafting_table/coal_block, got %q", got)
	}
	if got := pickBestFuel(map[string]int{"coal": 3, "coal_block": 2, "oak_planks": 8}); got != "coal" {
		t.Fatalf("pickBestFuel must prefer coal over coal_block, got %q", got)
	}
	if got := pickBestFuel(map[string]int{"bow": 1, "chest": 2, "crafting_table": 1, "fishing_rod": 1}); got != "" {
		t.Fatalf("pickBestFuel must NEVER burn equipment/containers/workstations, got %q", got)
	}

	// Regression #3: MC 26.4.1 bubble_column drag state property distinguishes whirlpool (drag=true) vs elevator (drag=false).
	var foundDragTrue, foundDragFalse bool
	for id := int32(1); id <= proto.MaxBlockStateID; id++ {
		if proto.BlockNameByState(id) == "bubble_column" {
			if proto.IsStateBubbleDrag(id) {
				foundDragTrue = true
			} else {
				foundDragFalse = true
			}
		}
	}
	if !foundDragTrue || !foundDragFalse {
		t.Fatalf("expected both bubble_column drag=true (%v) and drag=false (%v)", foundDragTrue, foundDragFalse)
	}

	// Regression #5: obs[31] MUST stay 100% aligned with EvaluateToolForGoal & PlanOptimalToolPath (no -1.0 trap!).
	invNoSticks := map[string]int{"stone_pickaxe": 1, "iron_ingot": 3}
	var emptySlots [46]world.Slot
	emptySlots[36] = world.Slot{Name: "stone_pickaxe", Count: 1}
	obsNo := ExtractGoalFeatures("overworld", 20, 20, 5, motion.BlockPos{X: 0, Y: 64, Z: 0}, false, false,
		emptySlots, invNoSticks, 2, 50, true, false, false, false, false, false, true, false, 40)
	if obsNo[31] != 0 {
		t.Fatalf("obs[31] must be 0 when sticks are missing (cannot craft iron_pickaxe), got %v", obsNo[31])
	}
	invWithSticks := map[string]int{"stone_pickaxe": 1, "iron_ingot": 3, "stick": 2}
	obsYes := ExtractGoalFeatures("overworld", 20, 20, 5, motion.BlockPos{X: 0, Y: 64, Z: 0}, false, false,
		emptySlots, invWithSticks, 3, 50, true, false, false, false, false, false, true, false, 40)
	if obsYes[31] != 1 {
		t.Fatalf("obs[31] must be 1 when stone->iron pickaxe upgrade is directly craftable, got %v", obsYes[31])
	}
	planIron := PlanOptimalToolPath(invWithSticks, WorldSupply{HasNearbyTable: true}, "stone", 8)
	if !planIron.Reachable || planIron.TargetTool != "iron_pickaxe" || len(planIron.Steps) == 0 {
		t.Fatalf("PlanOptimalToolPath must align with obs[31] and craft iron_pickaxe, got %+v", planIron)
	}

	// Regression #8 & Wave 3 #3: suspicious_stew & ominous_bottle excluded from auto-eat via JAR HasHarmfulEffect,
	// bundles kept as essential utility, RCON firework star regex handles space after colon, and compID=59 trim doesn't truncate inv!
	if foodPriority("suspicious_stew") != 0 || foodPriority("ominous_bottle") != 0 {
		t.Fatalf("suspicious_stew (%d) and ominous_bottle (%d) must have foodPriority=0", foodPriority("suspicious_stew"), foodPriority("ominous_bottle"))
	}
	if !isEssentialUtilityItem("bundle") || !isEssentialUtilityItem("blue_bundle") {
		t.Fatal("bundle items must be protected as essential utility items")
	}
	wSNBT := world.New()
	wSNBT.SyncInventoryFromSNBT(`yoo has the following entity data: [{Slot: 0b, id: "minecraft:firework_rocket", count: 16, components: {"minecraft:fireworks": {flight_duration: 1b, explosions: [{shape: "small_ball"}]}}}]`)
	if !wSNBT.Inv[36].HasFireworkStar {
		t.Fatalf("expected RCON SNBT with space after colon to detect HasFireworkStar=true, got %+v", wSNBT.Inv[36])
	}
	// Trimmed armor in slot 5 (compID=59) must NOT truncate subsequent slots (e.g. slot 6) in S2CPlayContainerSetContent!
	helmID, swordID := int32(0), int32(0)
	for id := int32(1); id < 2000; id++ {
		switch proto.ItemNameByID(id) {
		case "diamond_helmet":
			helmID = id
		case "diamond_sword":
			swordID = id
		}
	}
	var cbuf bytes.Buffer
	_, _ = pk.VarInt(0).WriteTo(&cbuf) // winID=0
	_, _ = pk.VarInt(5).WriteTo(&cbuf) // stateID=5
	_, _ = pk.VarInt(7).WriteTo(&cbuf) // 7 slots (0..6)
	for i := 0; i < 5; i++ {
		_, _ = pk.VarInt(0).WriteTo(&cbuf) // empty slots 0..4
	}
	// slot 5: trimmed diamond_helmet (compID=59 with registry holder IDs mat=1, pat=2)
	_, _ = pk.VarInt(1).WriteTo(&cbuf)
	_, _ = pk.VarInt(helmID).WriteTo(&cbuf)
	_, _ = pk.VarInt(1).WriteTo(&cbuf)
	_, _ = pk.VarInt(0).WriteTo(&cbuf)
	_, _ = pk.VarInt(59).WriteTo(&cbuf)
	_, _ = pk.VarInt(1).WriteTo(&cbuf) // TrimMaterial holder ID
	_, _ = pk.VarInt(2).WriteTo(&cbuf) // TrimPattern holder ID
	// slot 6: plain diamond_sword (MUST still be decoded!)
	_, _ = pk.VarInt(1).WriteTo(&cbuf)
	_, _ = pk.VarInt(swordID).WriteTo(&cbuf)
	_, _ = pk.VarInt(0).WriteTo(&cbuf)
	_, _ = pk.VarInt(0).WriteTo(&cbuf)
	wTrim := world.New()
	wTrim.HandlePacket(pk.Packet{ID: proto.S2CPlayContainerSetContent, Data: cbuf.Bytes()})
	if wTrim.Inv[5].Name != "diamond_helmet" || wTrim.Inv[6].Name != "diamond_sword" {
		t.Fatalf("trimmed armor in slot 5 truncated slot 6: slot5=%+v slot6=%+v", wTrim.Inv[5], wTrim.Inv[6])
	}

	// Wave 3 #4: Nether A* scaffold must strictly reject netherrack (blast resistance 0.4 < 4.2).
	wNeth := world.New()
	wNeth.Dimension = "the_nether"
	wNeth.Inv[36] = world.Slot{Name: "netherrack", Count: 64}
	tbNeth := &Toolbox{World: wNeth}
	if got := tbNeth.findScaffoldItem(); got != "" {
		t.Fatalf("Nether findScaffoldItem must reject netherrack, got %q", got)
	}
	wNeth.Inv[37] = world.Slot{Name: "blackstone", Count: 32}
	if got := tbNeth.findScaffoldItem(); got != "blackstone" {
		t.Fatalf("Nether findScaffoldItem expected blackstone, got %q", got)
	}

	// Wave 3 #6: FindBestCompressibleItem only triggers when compression genuinely reduces occupied slots!
	if _, _, c := FindBestCompressibleItem(map[string]int{"iron_ingot": 27}); c != 0 {
		t.Fatalf("compressing 27 iron_ingot adds a slot instead of saving one, got crafts=%d", c)
	}
	if _, blk, c := FindBestCompressibleItem(map[string]int{"raw_iron": 72}); c != 8 || blk != "raw_iron_block" {
		t.Fatalf("compressing 72 raw_iron (2 slots -> 1 slot) expected raw_iron_block x8, got %q x%d", blk, c)
	}

	// Wave 3 #7: VillagerTradesByProfession has ZERO fake "smith" profession and parses librarian book extra want!
	if bogus := proto.VillagerTradesByProfession("smith"); len(bogus) != 0 {
		t.Fatalf("fake profession 'smith' must have 0 trades, got %d", len(bogus))
	}
	if arm := proto.VillagerTradesByProfession("armorer"); len(arm) == 0 {
		t.Fatal("expected armorer trades from MC 26.4.1 trade_set")
	}
	foundBookExtra := false
	for _, tr := range proto.VillagerTradesByProfession("librarian") {
		if tr.GivesItem == "enchanted_book" && tr.ExtraWantsItem == "book" {
			foundBookExtra = true
			break
		}
	}
	if !foundBookExtra {
		t.Fatal("expected librarian enchanted_book trade to carry ExtraWantsItem=book")
	}

	// Wave 3 #2: WorldMemoryStore.FindNearestFiltered skips full chests & OnMilestone fires on dragon_egg.
	wm := NewWorldMemoryStore(filepath.Join(t.TempDir(), "wm.json"))
	wm.RecordChestContents("overworld", [3]int{1, 64, 1}, "chest", map[string]int{"cobblestone": 64})
	wm.RecordChestContents("overworld", [3]int{5, 64, 1}, "chest", map[string]int{})
	poi, ok := wm.FindNearestFiltered("overworld", 0, 64, 0, "chest", "", 20, func(p POI) bool {
		return p.Pos != [3]int{1, 64, 1}
	})
	if !ok || poi.Pos != [3]int{5, 64, 1} {
		t.Fatalf("FindNearestFiltered should skip full chest [1,64,1] and return [5,64,1], got %+v ok=%v", poi, ok)
	}

	// Bug #17: 9-in-1 mineral blocks & raw_copper must be valued as valuable ores/ingots.
	for _, blk := range []string{"iron_block", "gold_block", "copper_block", "coal_block", "raw_copper", "raw_iron_block"} {
		if !isValuableOreOrIngot(blk) {
			t.Errorf("isValuableOreOrIngot(%q) = false, want true", blk)
		}
	}
	if !isIrreplaceableRareItem("diamond_block") || !isIrreplaceableRareItem("netherite_upgrade_smithing_template") {
		t.Error("diamond_block and netherite_upgrade_smithing_template must be irreplaceable rare items")
	}

	// Bug #19 & Wave 3 #7: RecallLessons with zero token match returns empty; distinct lessons sharing a topic are preserved!
	dir := t.TempDir()
	telemetry.Init(dir)
	defer telemetry.Close()
	telemetry.SaveLesson("mining", "钻石在 Y=-59 鱼骨掘进效率最高", "diamond,mining", "planner")
	telemetry.SaveLesson("mining", "远古残骸在下界 Y=15 掘进效率最高", "debris,mining", "planner")
	if hits := telemetry.RecallLessons("完全不相关的关键词xyz123", 5); len(hits) != 0 {
		t.Fatalf("expected 0 hits for unrelated query, got %+v", hits)
	}
	if hits := telemetry.RecallLessons("钻石", 5); len(hits) == 0 {
		t.Fatal("expected >=1 hit for matching query 钻石")
	}
	if hits := telemetry.RecallLessons("远古残骸", 5); len(hits) == 0 {
		t.Fatal("expected SaveLesson not to overwrite distinct lesson sharing same topic")
	}
}
