package tools

import (
	"bytes"
	"testing"

	pk "github.com/Tnze/go-mc/net/packet"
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

	// Bug #16: pickBestFuel must NEVER pick crimson_planks or warped_planks!
	if got := pickBestFuel(map[string]int{"crimson_planks": 64, "warped_planks": 64}); got != "" {
		t.Fatalf("pickBestFuel picked non-flammable nether wood: %q", got)
	}
	if got := pickBestFuel(map[string]int{"crimson_planks": 64, "oak_planks": 4}); got != "oak_planks" {
		t.Fatalf("pickBestFuel expected oak_planks, got %q", got)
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

	// Bug #19: RecallLessons with zero token match must return empty slice (no noise pollution!).
	dir := t.TempDir()
	telemetry.Init(dir)
	defer telemetry.Close()
	telemetry.SaveLesson("mining", "钻石在 Y=-59 鱼骨掘进效率最高", "diamond,mining", "planner")
	if hits := telemetry.RecallLessons("完全不相关的关键词xyz123", 5); len(hits) != 0 {
		t.Fatalf("expected 0 hits for unrelated query, got %+v", hits)
	}
	if hits := telemetry.RecallLessons("钻石", 5); len(hits) == 0 {
		t.Fatal("expected >=1 hit for matching query 钻石")
	}
}
