package world

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tnze/go-mc/nbt"
	pk "github.com/Tnze/go-mc/net/packet"
	"github.com/google/uuid"
	"github.com/minorcell/moo-mc/agent/internal/proto"
)

func findItemID(t *testing.T, want string) int32 {
	t.Helper()
	for id := int32(0); id < 5000; id++ {
		if proto.ItemNameByID(id) == want {
			return id
		}
	}
	t.Fatalf("item %q not found in ItemNameByID", want)
	return 0
}

func findEntityTypeID(t *testing.T, want string) int32 {
	t.Helper()
	for id := int32(0); id < 1000; id++ {
		if proto.EntityTypeNameByID(id) == want {
			return id
		}
	}
	t.Fatalf("entity %q not found in EntityTypeNameByID", want)
	return 0
}

func encodeNBT(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := nbt.NewEncoder(&buf)
	enc.NetworkFormat(true)
	if err := enc.Encode(v, ""); err != nil {
		t.Fatalf("nbt encode failed: %v", err)
	}
	return buf.Bytes()
}

func TestBlockPredicatesAndToolDigging(t *testing.T) {
	// Air, Liquid, Climbable, Doors, Hazards, Traps, Containers, Furnaces, Fences, Beds
	if !IsAir("") || !IsAir("air") || !IsAir("cave_air") || !IsAir("void_air") || IsAir("stone") {
		t.Errorf("IsAir mismatch")
	}
	if !IsLiquid("water") || !IsLiquid("lava") || !IsLiquid("bubble_column") || IsLiquid("stone") {
		t.Errorf("IsLiquid mismatch")
	}
	if !IsClimbable("ladder") || !IsClimbable("vine") || IsClimbable("stone") {
		t.Errorf("IsClimbable mismatch")
	}
	if !IsAnyDoor("oak_door") || !IsAnyDoor("iron_door") || IsAnyDoor("stone") {
		t.Errorf("IsAnyDoor mismatch")
	}
	if !IsDoor("oak_door") || IsDoor("iron_door") {
		t.Errorf("IsDoor should allow oak_door and reject iron_door")
	}
	if !IsDamageHazard("lava") || !IsDamageHazard("fire") || !IsDamageHazard("magma_block") || !IsDamageHazard("cactus") || IsDamageHazard("stone") {
		t.Errorf("IsDamageHazard mismatch")
	}
	if !IsMovementTrap("powder_snow") || !IsMovementTrap("cobweb") || !IsMovementTrap("sculk_shrieker") || IsMovementTrap("stone") {
		t.Errorf("IsMovementTrap mismatch")
	}
	if !IsFenceGate("oak_fence_gate") || IsFenceGate("oak_fence") {
		t.Errorf("IsFenceGate mismatch")
	}
	if !IsBed("red_bed") || IsBed("oak_planks") {
		t.Errorf("IsBed mismatch")
	}
	if !IsContainer("chest") || !IsContainer("barrel") || !IsContainer("shulker_box") || !IsContainer("hopper") || IsContainer("stone") {
		t.Errorf("IsContainer mismatch")
	}
	if !IsFurnace("furnace") || !IsFurnace("blast_furnace") || !IsFurnace("smoker") || IsFurnace("chest") {
		t.Errorf("IsFurnace mismatch")
	}
	if !IsFenceOrWall("oak_fence") || !IsFenceOrWall("cobblestone_wall") || IsFenceOrWall("stone") {
		t.Errorf("IsFenceOrWall mismatch")
	}
	if !IsPassable("") || !IsPassable("water") || !IsPassable("ladder") || !IsPassable("white_carpet") || IsPassable("stone") || !IsSolid("stone") || IsSolid("air") {
		t.Errorf("IsPassable/IsSolid mismatch")
	}
	if IsPassable("nonexistent_custom_block") {
		t.Errorf("unknown block should not be passable")
	}

	// Hostile/Food/Fuel init maps
	if !HostileNames["zombie"] || !HostileNames["skeleton"] || HostileNames["piglin"] || HostileNames["zombified_piglin"] || HostileNames["cow"] {
		t.Errorf("HostileNames mismatch")
	}
	if !FoodNames["cooked_beef"] || FoodNames["stone"] {
		t.Errorf("FoodNames mismatch")
	}
	if !FuelNames["coal"] || FuelNames["stone"] {
		t.Errorf("FuelNames mismatch")
	}

	// ParseToolInfo across all materials & categories
	toolCases := []struct {
		item     string
		wantKind uint8
		wantTier uint8
		wantMult float64
	}{
		{"", ToolNone, TierAny, 1.0},
		{"stick", ToolNone, TierAny, 1.0},
		{"shears", ToolShears, TierIron, 1.0},
		{"minecraft:NETHERITE_PICKAXE", ToolPickaxe, TierDiamond, 9.0},
		{"diamond_axe", ToolAxe, TierDiamond, 8.0},
		{"iron_shovel", ToolShovel, TierIron, 6.0},
		{"copper_pickaxe", ToolPickaxe, TierStone, 5.0},
		{"stone_hoe", ToolHoe, TierStone, 4.0},
		{"wooden_sword", ToolSword, TierWood, 1.5},
		{"golden_pickaxe", ToolPickaxe, TierWood, 12.0},
		{"golden_helmet", ToolNone, TierAny, 1.0},
	}
	for _, tc := range toolCases {
		k, tier, mult := ParseToolInfo(tc.item)
		if k != tc.wantKind || tier != tc.wantTier || mult != tc.wantMult {
			t.Errorf("ParseToolInfo(%q) = (%d,%d,%v), want (%d,%d,%v)",
				tc.item, k, tier, mult, tc.wantKind, tc.wantTier, tc.wantMult)
		}
	}

	// DigTimeMs special cases
	if got := DigDurationMs("air", "diamond_pickaxe"); got != 0 {
		t.Errorf("air dig = %d, want 0", got)
	}
	if got := DigDurationMs("water", "diamond_pickaxe"); got != 0 {
		t.Errorf("water dig = %d, want 0", got)
	}
	if got := DigDurationMs("nonexistent_block_xyz", "diamond_pickaxe"); got != 800 {
		t.Errorf("unknown block dig = %d, want 800", got)
	}
	// Shears on cobweb (4*30/15 = 8 ticks = 400ms), wool (0.8*30/5 -> 5 ticks = 250ms), vine (float32(0.2)*30/2 -> 4 ticks = 200ms), leaves (instant 0ms)
	if got := DigDurationMs("cobweb", "shears"); got != 400 {
		t.Errorf("cobweb shears = %d, want 400", got)
	}
	if got := DigDurationMs("white_wool", "shears"); got != 250 {
		t.Errorf("white_wool shears = %d, want 250", got)
	}
	if got := DigDurationMs("vine", "shears"); got != 200 {
		t.Errorf("vine shears = %d, want 200", got)
	}
	if got := DigDurationMs("oak_leaves", "shears"); got != 0 {
		t.Errorf("oak_leaves shears = %d, want 0", got)
	}
	// Sword on cobweb (400ms) and bamboo (0ms instant) and melon (1*30/1.5 = 20 ticks = 1000ms)
	if got := DigDurationMs("cobweb", "diamond_sword"); got != 400 {
		t.Errorf("cobweb diamond_sword = %d, want 400", got)
	}
	if got := DigDurationMs("bamboo", "wooden_sword"); got != 0 {
		t.Errorf("bamboo wooden_sword = %d, want 0", got)
	}
	if got := DigDurationMs("melon", "diamond_sword"); got != 1000 {
		t.Errorf("melon diamond_sword = %d, want 1000", got)
	}
	// Efficiency V on stone with diamond_pickaxe -> speed = 8 + 26 = 34 -> 34/1.5/30 = 0.755 -> ceil(1/0.755)=2 ticks = 100ms
	if got := DigTimeMs("stone", "diamond_pickaxe", 5, 0, 0, true, false); got != 100 {
		t.Errorf("stone eff5 = %d, want 100", got)
	}
	// Efficiency V on netherrack with diamond_pickaxe -> instant (0ms)
	if got := DigTimeMs("netherrack", "diamond_pickaxe", 5, 0, 0, true, false); got != 0 {
		t.Errorf("netherrack eff5 = %d, want 0", got)
	}
	// Golden pickaxe cannot harvest diamond_ore (MinTier=Iron), copper_pickaxe CAN harvest iron_ore (MinTier=Stone)
	if got := DigDurationMs("diamond_ore", "golden_pickaxe"); got <= DigDurationMs("diamond_ore", "iron_pickaxe") {
		t.Errorf("golden_pickaxe should not harvest diamond_ore faster than iron_pickaxe: gold=%d iron=%d",
			got, DigDurationMs("diamond_ore", "iron_pickaxe"))
	}
	if got := DigDurationMs("iron_ore", "copper_pickaxe"); got != 900 {
		// iron_ore hardness 3, speed 5, divisor 30 -> ceil(90/5)=18 ticks = 900ms
		t.Errorf("iron_ore copper_pickaxe = %d, want 900", got)
	}
	// Mining fatigue levels 1..4
	f1 := DigTimeMs("stone", "diamond_pickaxe", 0, 0, 1, true, false)
	f2 := DigTimeMs("stone", "diamond_pickaxe", 0, 0, 2, true, false)
	f3 := DigTimeMs("stone", "diamond_pickaxe", 0, 0, 3, true, false)
	f4 := DigTimeMs("stone", "diamond_pickaxe", 0, 0, 4, true, false)
	if !(f1 < f2 && f2 < f3 && f3 < f4) {
		t.Errorf("mining fatigue scaling invalid: %d, %d, %d, %d", f1, f2, f3, f4)
	}
}

func TestChunkSectionAndBlockPosEdgeCases(t *testing.T) {
	// Nil section safety
	var nilSec *Section
	if got := nilSec.Get(0, 0, 0); got != 0 {
		t.Fatalf("nil Section.Get = %d, want 0", got)
	}

	// SingleState expansion preserves old SingleState and tracks Rev properly
	s := &Section{SingleState: 7}
	s.Set(1, 2, 3, 7) // no-op
	if s.Blocks != nil || s.Rev != 0 {
		t.Fatalf("no-op Set mutated SingleState section")
	}
	s.Set(1, 2, 3, 9)
	if s.Rev != 1 || s.Get(0, 0, 0) != 7 || s.Get(1, 2, 3) != 9 {
		t.Fatalf("expanded section mismatch: rev=%d (0,0,0)=%d (1,2,3)=%d", s.Rev, s.Get(0, 0, 0), s.Get(1, 2, 3))
	}
	s.Set(1, 2, 3, 9) // no-op on expanded
	if s.Rev != 1 {
		t.Fatalf("no-op Set on expanded section incremented Rev to %d", s.Rev)
	}

	// Chunk out-of-range Y safety
	ch := &Chunk{MinY: -64, Sections: make([]*Section, 24)}
	ch.SetBlockState(0, -65, 0, 1)
	ch.SetBlockState(0, 320, 0, 1)
	if ch.GetBlockState(0, -65, 0) != 0 || ch.GetBlockState(0, 320, 0) != 0 {
		t.Fatalf("out-of-range GetBlockState should return 0")
	}
	ch.SetBlockState(5, -64, 7, 42)
	if got := ch.GetBlockState(5, -64, 7); got != 42 || ch.Rev != 1 {
		t.Fatalf("GetBlockState(-64) = %d rev=%d, want 42 rev=1", got, ch.Rev)
	}

	// EncodeBlockPos / DecodeBlockPos round-trips including negative & boundary coords
	coords := [][3]int{
		{0, 0, 0},
		{-1, -64, -1},
		{-33554432, -2048, -33554432},
		{33554431, 2047, 33554431},
		{-123456, 319, 654321},
	}
	for _, c := range coords {
		x, y, z := DecodeBlockPos(EncodeBlockPos(c[0], c[1], c[2]))
		if x != c[0] || y != c[1] || z != c[2] {
			t.Errorf("BlockPos round-trip(%v) = (%d,%d,%d)", c, x, y, z)
		}
	}
}

func TestParseLevelChunkWithLightEdgeCases(t *testing.T) {
	t.Run("heightmaps + bpe=1 clamped to 4 + bpe=5 + direct biome bpe=10 + out-of-range palette idx", func(t *testing.T) {
		var secBuf bytes.Buffer
		// Section 0: bpe=1 (clamped to 4 bits), palette=[10, 20], with out-of-range index 2 -> falls back to 0
		_ = binary.Write(&secBuf, binary.BigEndian, int16(10))
		_ = binary.Write(&secBuf, binary.BigEndian, int16(0))
		// Write bpe=1 manually with 4-bit storage
		secBuf.WriteByte(1)
		_, _ = pk.VarInt(2).WriteTo(&secBuf)
		_, _ = pk.VarInt(10).WriteTo(&secBuf)
		_, _ = pk.VarInt(20).WriteTo(&secBuf)
		vals := make([]int32, BlocksPerSection)
		vals[0] = 1 // -> 20
		vals[1] = 2 // out-of-range -> 0
		numLongs := (BlocksPerSection + 15) / 16
		for l := 0; l < numLongs; l++ {
			var w uint64
			for e := 0; e < 16 && l*16+e < BlocksPerSection; e++ {
				w |= uint64(vals[l*16+e]) << (e * 4)
			}
			_ = binary.Write(&secBuf, binary.BigEndian, w)
		}
		// Direct biome palette (bpe=10 > 8 -> no palette list)
		encodePaletted(&secBuf, 10, nil, BiomesPerSection, make([]int32, BiomesPerSection))

		// Section 1: bpe=5 indirect block, bpe=0 single biome
		_ = binary.Write(&secBuf, binary.BigEndian, int16(1))
		_ = binary.Write(&secBuf, binary.BigEndian, int16(0))
		pal := make([]int32, 20)
		for i := range pal {
			pal[i] = int32(100 + i)
		}
		bvals := make([]int32, BlocksPerSection)
		bvals[(2<<8)|(4<<4)|6] = 19 // -> 119
		encodePaletted(&secBuf, 5, pal, BlocksPerSection, bvals)
		encodePaletted(&secBuf, 0, []int32{3}, BiomesPerSection, nil)

		var pkt bytes.Buffer
		_, _ = pk.Int(-2).WriteTo(&pkt)
		_, _ = pk.Int(-5).WriteTo(&pkt)
		// 1 heightmap with 3 longs
		_, _ = pk.VarInt(1).WriteTo(&pkt)
		_, _ = pk.VarInt(1).WriteTo(&pkt)
		_, _ = pk.VarInt(3).WriteTo(&pkt)
		pkt.Write(make([]byte, 24))
		_, _ = pk.VarInt(secBuf.Len()).WriteTo(&pkt)
		pkt.Write(secBuf.Bytes())

		ch, err := ParseLevelChunkWithLight(pkt.Bytes(), 2, -64)
		if err != nil {
			t.Fatalf("ParseLevelChunkWithLight failed: %v", err)
		}
		if ch.GetBlockState(0, -64, 0) != 20 || ch.GetBlockState(1, -64, 0) != 0 {
			t.Fatalf("sec0 states = (%d, %d), want (20, 0)", ch.GetBlockState(0, -64, 0), ch.GetBlockState(1, -64, 0))
		}
		if got := ch.GetBlockState(6, -64+16+2, 4); got != 119 {
			t.Fatalf("sec1 state = %d, want 119", got)
		}
	})

	t.Run("error cases", func(t *testing.T) {
		// Truncated
		if _, err := ParseLevelChunkWithLight([]byte{1, 2}, 1, 0); err == nil {
			t.Errorf("expected error on truncated chunk")
		}
		// Invalid heightmap len
		var badHM bytes.Buffer
		_, _ = pk.Int(0).WriteTo(&badHM)
		_, _ = pk.Int(0).WriteTo(&badHM)
		_, _ = pk.VarInt(1).WriteTo(&badHM)
		_, _ = pk.VarInt(0).WriteTo(&badHM)
		_, _ = pk.VarInt(100).WriteTo(&badHM)
		if _, err := ParseLevelChunkWithLight(badHM.Bytes(), 1, 0); err == nil {
			t.Errorf("expected error on invalid heightmap len")
		}
		// Invalid section data len
		var badSec bytes.Buffer
		_, _ = pk.Int(0).WriteTo(&badSec)
		_, _ = pk.Int(0).WriteTo(&badSec)
		_, _ = pk.VarInt(0).WriteTo(&badSec)
		_, _ = pk.VarInt(9999).WriteTo(&badSec)
		if _, err := ParseLevelChunkWithLight(badSec.Bytes(), 1, 0); err == nil {
			t.Errorf("expected error on invalid section data len")
		}
	})
}

func TestWorldHelpersStateAndPersistence(t *testing.T) {
	w := New()
	w.EntityID = 10

	// Weather
	if w.Weather() != "clear" {
		t.Errorf("Weather = %q, want clear", w.Weather())
	}
	w.RainLevel = 0.5
	if w.Weather() != "rain" {
		t.Errorf("Weather = %q, want rain", w.Weather())
	}
	w.ThunderLvl = 0.5
	if w.Weather() != "thunder" {
		t.Errorf("Weather = %q, want thunder", w.Weather())
	}

	// Pos, SetPos, Negative coordinate block lookups
	w.SetPos(-1.5, 64, -16.2, 45, -10, true) // floor = (-2, 64, -17) -> chunk (-1, -2), local (14, 64, 15)
	x, y, z := w.Pos()
	if x != -1.5 || y != 64 || z != -16.2 {
		t.Fatalf("Pos = (%v,%v,%v)", x, y, z)
	}
	if w.HasChunkAt(-2, -17) {
		t.Fatalf("HasChunkAt should be false before loading chunk")
	}
	if w.GetBlockName(-2, 64, -17) != "air" || w.GetBlockState(-2, 64, -17) != 0 {
		t.Fatalf("unloaded chunk should return air/0")
	}
	ch := &Chunk{X: -1, Z: -2, MinY: -64, Sections: make([]*Section, 24)}
	ch.SetBlockState(14, 68, 15, 1) // (-2, 68, -17) -> stone (state 1)
	w.Chunks[ChunkKey{X: -1, Z: -2}] = ch
	if !w.HasChunkAt(-2, -17) || w.GetBlockName(-2, 68, -17) != "stone" {
		t.Fatalf("negative coord lookup failed: has=%v name=%q", w.HasChunkAt(-2, -17), w.GetBlockName(-2, 68, -17))
	}
	if w.GetBlockFlags(-2, 68, -17) == 0 && proto.BlockFlagsByState(1) != 0 {
		t.Fatalf("GetBlockFlags mismatch")
	}
	if !w.UnderRoof() {
		t.Fatalf("expected UnderRoof=true with stone 4 blocks above (-1.5, 64, -16.2)")
	}

	// DimName & VisitedChunks Load/Save
	w.Dimension = "minecraft:the_nether"
	if w.DimName() != "the_nether" {
		t.Errorf("DimName = %q, want the_nether", w.DimName())
	}
	w.Dimension = ""
	if w.DimName() != "overworld" {
		t.Errorf("DimName('') = %q, want overworld", w.DimName())
	}

	vPath := filepath.Join(t.TempDir(), "nested", "visited.json")
	w.LoadVisitedChunks(vPath)
	if w.IsChunkVisited(3, -4) || w.VisitedChunkCount() != 0 {
		t.Fatalf("expected 0 visited chunks initially")
	}
	w.Mu.Lock()
	if w.VisitedChunks["overworld"] == nil {
		w.VisitedChunks["overworld"] = make(map[ChunkKey]bool)
	}
	w.VisitedChunks["overworld"][ChunkKey{X: 3, Z: -4}] = true
	w.visitedDirty = true
	w.Mu.Unlock()
	w.SaveVisitedChunks()

	w2 := New()
	w2.LoadVisitedChunks(vPath)
	if !w2.IsChunkVisited(3, -4) || w2.VisitedChunkCount() != 1 {
		t.Fatalf("persisted visited chunk not loaded: visited=%v count=%d", w2.IsChunkVisited(3, -4), w2.VisitedChunkCount())
	}

	// SlotQualityScore, RemainingDurability, IsNearlyBroken
	if got := SlotQualityScore(Slot{}); got != -1 {
		t.Errorf("empty slot score = %d, want -1", got)
	}
	if got := RemainingDurability(Slot{Name: "stone", Count: 1}); got != -1 {
		t.Errorf("non-damageable RemainingDurability = %d, want -1", got)
	}
	unench := Slot{Name: "diamond_pickaxe", Count: 1, Damage: 1500}
	unenchFresh := Slot{Name: "diamond_pickaxe", Count: 1, Damage: 100}
	ench := Slot{Name: "diamond_pickaxe", Count: 1, Damage: 1500, Enchanted: true, Enchants: map[string]int{"efficiency": 3}}
	glintOnly := Slot{Name: "diamond_pickaxe", Count: 1, Damage: 1500, Enchanted: true}
	if SlotQualityScore(ench) <= SlotQualityScore(glintOnly) || SlotQualityScore(glintOnly) <= SlotQualityScore(unench) || SlotQualityScore(unenchFresh) <= SlotQualityScore(unench) {
		t.Errorf("SlotQualityScore ordering wrong: ench=%d glint=%d unench=%d fresh=%d",
			SlotQualityScore(ench), SlotQualityScore(glintOnly), SlotQualityScore(unench), SlotQualityScore(unenchFresh))
	}
	// IsNearlyBroken protects enchanted & diamond/netherite at <= 5 remaining, not plain iron
	maxDiam := ToolMaxDurability("diamond_pickaxe")
	if !IsNearlyBroken(Slot{Name: "diamond_pickaxe", Count: 1, Damage: maxDiam - 5}) {
		t.Errorf("diamond_pickaxe with 5 uses left should be IsNearlyBroken")
	}
	if IsNearlyBroken(Slot{Name: "diamond_pickaxe", Count: 1, Damage: maxDiam - 6}) {
		t.Errorf("diamond_pickaxe with 6 uses left should NOT be IsNearlyBroken")
	}
	maxIron := ToolMaxDurability("iron_pickaxe")
	if IsNearlyBroken(Slot{Name: "iron_pickaxe", Count: 1, Damage: maxIron - 2}) {
		t.Errorf("unenchanted iron_pickaxe should NOT be IsNearlyBroken")
	}
	if !IsNearlyBroken(Slot{Name: "iron_pickaxe", Count: 1, Damage: maxIron - 2, Enchanted: true}) {
		t.Errorf("enchanted iron_pickaxe with 2 uses left should be IsNearlyBroken")
	}

	// BootEnchantLevel, LeggingEnchantLevel, HeldItem, InvSummary, FindHotbarSlot
	w.Inv[8] = Slot{Name: "diamond_boots", Count: 1, Enchants: map[string]int{"depth_strider": 3}}
	w.Inv[7] = Slot{Name: "diamond_leggings", Count: 1, Enchants: map[string]int{"swift_sneak": 2}}
	w.Inv[36] = Slot{Name: "diamond_sword", Count: 1}
	w.Inv[37] = Slot{Name: "cooked_beef", Count: 16}
	w.Inv[10] = Slot{Name: "cooked_beef", Count: 8}
	w.HeldSlot = 0
	if w.BootEnchantLevel("depth_strider") != 3 || w.LeggingEnchantLevel("swift_sneak") != 2 {
		t.Errorf("armor enchant level mismatch")
	}
	if w.HeldItem().Name != "diamond_sword" {
		t.Errorf("HeldItem = %q, want diamond_sword", w.HeldItem().Name)
	}
	if sum := w.InvSummary(); sum["cooked_beef"] != 24 || sum["diamond_sword"] != 1 {
		t.Errorf("InvSummary = %+v", sum)
	}
	if idx := w.FindHotbarSlot(func(n string) bool { return n == "cooked_beef" }); idx != 1 {
		t.Errorf("FindHotbarSlot = %d, want 1", idx)
	}
	if idx := w.FindHotbarSlot(func(n string) bool { return n == "missing" }); idx != -1 {
		t.Errorf("FindHotbarSlot(missing) = %d, want -1", idx)
	}

	// Cooldown, Border, HostileEntity, RecentDPS, Telemetry
	now := time.Now()
	w.ItemCooldowns = map[string]time.Time{"ender_pearl": now.Add(5 * time.Second)}
	if !w.IsItemOnCooldownLocked("minecraft:ender_pearl", now) || !w.IsItemOnCooldown("ender_pearl") {
		t.Errorf("expected ender_pearl on cooldown")
	}
	if w.IsItemOnCooldownLocked("ender_pearl", now.Add(6*time.Second)) {
		t.Errorf("expired cooldown should return false")
	}

	if !w.InWorldBorder(10000, 10000) {
		t.Errorf("unset border (r=0) should allow any coord")
	}
	w.BorderCenterX, w.BorderCenterZ, w.BorderRadius = 100, -50, 50
	if !w.InWorldBorder(148, -98) || w.InWorldBorder(149, -50) {
		t.Errorf("InWorldBorder 2-block margin mismatch")
	}
	w.BorderRadius = 2.5 // lim < 1 fallback to r
	if !w.InWorldBorder(102.5, -50) || w.InWorldBorder(102.6, -50) {
		t.Errorf("InWorldBorder small radius fallback mismatch")
	}

	w.AggroUntil = map[int32]time.Time{
		55: now.Add(30 * time.Second),
		56: now.Add(-1 * time.Second),
		77: now.Add(30 * time.Second), // player should never be hostile
	}
	if w.IsHostileEntityLocked(nil, now) ||
		w.IsHostileEntityLocked(&Entity{ID: 10, TypeName: "zombie"}, now) ||
		w.IsHostileEntityLocked(&Entity{ID: 77, TypeName: "player"}, now) ||
		w.IsHostileEntityLocked(&Entity{ID: 78, TypeName: "item"}, now) ||
		w.IsHostileEntityLocked(&Entity{ID: 79, TypeName: "experience_orb"}, now) {
		t.Errorf("non-hostile entity flagged hostile")
	}
	if !w.IsHostileEntityLocked(&Entity{ID: 50, TypeName: "zombie"}, now) ||
		!w.IsHostileEntityLocked(&Entity{ID: 51, TypeName: "ender_dragon"}, now) ||
		!w.IsHostileEntityLocked(&Entity{ID: 55, TypeName: "iron_golem"}, now) {
		t.Errorf("hostile/aggro entity not flagged hostile")
	}
	if w.IsHostileEntityLocked(&Entity{ID: 56, TypeName: "piglin"}, now) {
		t.Errorf("expired aggro piglin should not be hostile")
	}

	// RecentDPS with explicit timestamps
	w.Mu.Lock()
	w.damageHistory = []damageSample{
		{at: now.Add(-5 * time.Second), amount: 100}, // older than 4s -> ignored
		{at: now.Add(-2 * time.Second), amount: 6},
		{at: now.Add(-500 * time.Millisecond), amount: 4},
	}
	w.Mu.Unlock()
	dps, burst := w.RecentDPS()
	// sum4 = 10 over ~2s span -> ~5.0 dps, burst (last 1.5s) = 4
	if dps < 4.5 || dps > 5.5 || math.Abs(burst-4.0) > 1e-6 {
		t.Errorf("RecentDPS = (%v, %v), want (~5.0, 4.0)", dps, burst)
	}
	w.Mu.Lock()
	w.RecordDamageSampleLocked(3.0)
	w.Mu.Unlock()

	w.RecordSwing()
	w.SetDigging(1, 2, 3, 500)
	if !w.DigActive || w.SwingSeq != 1 {
		t.Errorf("telemetry mismatch")
	}
	w.ClearDigging()
	w.SetEating(1000)
	if w.DigActive || w.EatingUntilMs == 0 {
		t.Errorf("ClearDigging/SetEating mismatch")
	}
	w.ClearEating()
	if w.EatingUntilMs != 0 {
		t.Errorf("ClearEating mismatch")
	}
	if EffectNameByID(EffectSpeed) != "speed" || EffectNameByID(999) != "" {
		t.Errorf("EffectNameByID mismatch")
	}
}

func TestWorldPacketHandlers(t *testing.T) {
	w := New()
	w.EntityID = 42

	// 1. Chunks, BlockUpdate, SectionBlocksUpdate, ForgetLevelChunk
	ch := &Chunk{X: -1, Z: 0, MinY: -64, Sections: make([]*Section, 24)}
	w.Chunks[ChunkKey{X: -1, Z: 0}] = ch
	w.HandlePacket(pk.Marshal(proto.S2CPlayBlockUpdate, pk.Long(EncodeBlockPos(-2, 10, 3)), pk.VarInt(1)))
	if got := w.GetBlockState(-2, 10, 3); got != 1 {
		t.Errorf("BlockUpdate state = %d, want 1", got)
	}
	// SectionBlocksUpdate at section (-1, 0, 0) -> local (1, 2, 3) -> world (-15, 2, 3)
	sxVar, syVar, szVar := int64(-1), int64(0), int64(0)
	secPos := int64((uint64(sxVar&0x3FFFFF) << 42) | (uint64(szVar&0x3FFFFF) << 20) | uint64(syVar&0xFFFFF))
	var sbu bytes.Buffer
	_ = binary.Write(&sbu, binary.BigEndian, secPos)
	_, _ = pk.VarInt(1).WriteTo(&sbu)
	packedEntry := (int64(5) << 12) | (1 << 8) | (3 << 4) | 2
	_, _ = pk.VarLong(packedEntry).WriteTo(&sbu)
	w.HandlePacket(pk.Packet{ID: proto.S2CPlaySectionBlocksUpdate, Data: sbu.Bytes()})
	if got := w.GetBlockState(-15, 2, 3); got != 5 {
		t.Errorf("SectionBlocksUpdate state = %d, want 5", got)
	}
	// Forget chunk (-1, 0) -> packed (cz << 32) | uint32(cx)
	cxForget := int32(-1)
	forgetPacked := (int64(0) << 32) | int64(uint32(cxForget))
	w.HandlePacket(pk.Marshal(proto.S2CPlayForgetLevelChunk, pk.Long(forgetPacked)))
	if w.HasChunkAt(-1, 0) {
		t.Errorf("chunk (-1,0) should be removed after ForgetLevelChunk")
	}

	// 2. AddEntity (item_frame wall yaw inference), TeleportEntity (relative), MoveEntityRot, RemoveEntities
	frameType := findEntityTypeID(t, "item_frame")
	frameUUID := uuid.New()
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayAddEntity,
		pk.VarInt(101), pk.UUID(frameUUID), pk.VarInt(frameType),
		pk.Double(10.5), pk.Double(64.5), pk.Double(20.03), // fz < 0.1 -> Yaw 0
	))
	if e := w.Entities[101]; e == nil || e.TypeName != "item_frame" || e.Yaw != 0 {
		t.Fatalf("item_frame AddEntity = %+v", e)
	}
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayTeleportEntity,
		pk.VarInt(101),
		pk.Double(1), pk.Double(2), pk.Double(3),
		pk.Double(0), pk.Double(0), pk.Double(0),
		pk.Float(90), pk.Float(15),
		pk.Int(0x1F),
	))
	if math.Abs(w.Entities[101].X-11.5) > 1e-6 || math.Abs(float64(w.Entities[101].Yaw-90)) > 1e-3 {
		t.Errorf("TeleportEntity failed: %+v", w.Entities[101])
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayMoveEntityRot, pk.VarInt(101), pk.Boolean(true), pk.Byte(64), pk.Byte(0)))
	if math.Abs(float64(w.Entities[101].Yaw-90)) > 1e-3 {
		t.Errorf("MoveEntityRot failed: yaw=%v", w.Entities[101].Yaw)
	}
	// Stepped EntityPositionSync
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayEntityPositionSync,
		pk.VarInt(101), pk.VarInt(1), pk.VarInt(1),
		pk.Double(50), pk.Double(70), pk.Double(-10), pk.VarInt(0),
		pk.Boolean(true),
		pk.Float(180), pk.Float(0), pk.Float(180), pk.Boolean(true),
	))
	if w.Entities[101].X != 50 || w.Entities[101].Yaw != 180 {
		t.Errorf("stepped EntityPositionSync failed: %+v", w.Entities[101])
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayRemoveEntities, pk.VarInt(1), pk.VarInt(101)))
	if w.Entities[101] != nil {
		t.Errorf("entity 101 should be removed")
	}

	// 3. Container & Inventory packets
	swordID := findItemID(t, "diamond_sword")
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetHeldSlot, pk.VarInt(2)))
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetPlayerInventory, pk.VarInt(2), pk.VarInt(1), pk.VarInt(swordID)))
	if w.HeldItem().Name != "diamond_sword" {
		t.Errorf("HeldItem after SetPlayerInventory = %q, want diamond_sword", w.HeldItem().Name)
	}
	// Regression: player inventory (winID=0) stateID must NEVER be overwritten by opening/updating a container (winID>0).
	w.HandlePacket(pk.Marshal(proto.S2CPlayContainerSetSlot, pk.VarInt(0), pk.VarInt(77), pk.Short(36), pk.VarInt(1), pk.VarInt(swordID)))
	if w.PlayerWindowStateID != 77 {
		t.Fatalf("expected PlayerWindowStateID=77, got %d", w.PlayerWindowStateID)
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayOpenScreen, pk.VarInt(3), pk.VarInt(2)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayContainerSetSlot, pk.VarInt(3), pk.VarInt(11), pk.Short(0), pk.VarInt(4), pk.VarInt(swordID)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayContainerSetData, pk.VarInt(3), pk.Short(0), pk.Short(200)))
	if w.WindowStateID != 11 || w.PlayerWindowStateID != 77 || w.OpenSlots[0].Count != 4 || w.OpenWindowProps[0] != 200 {
		t.Errorf("open container state mismatch: state=%d playerState=%d slot0=%+v props=%v", w.WindowStateID, w.PlayerWindowStateID, w.OpenSlots[0], w.OpenWindowProps)
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayContainerClose, pk.VarInt(3)))
	if w.OpenWindowID != 0 || w.OpenSlots != nil {
		t.Errorf("ContainerClose did not clear open window")
	}

	// Verify S2CPlayContainerSetContent decodes plain slots into OpenSlots & OpenSlotCount
	w.HandlePacket(pk.Marshal(proto.S2CPlayOpenScreen, pk.VarInt(5), pk.VarInt(2)))
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayContainerSetContent,
		pk.VarInt(5),  // winID
		pk.VarInt(42), // stateID
		pk.VarInt(2),  // slotCount
		pk.VarInt(8),  // slot 0: count=8
		pk.VarInt(swordID),
		pk.VarInt(0), // addCount=0
		pk.VarInt(0), // remCount=0
		pk.VarInt(0), // slot 1: empty
	))
	if w.WindowStateID != 42 || w.OpenSlotCount != 2 || w.OpenSlots[0].Count != 8 || w.OpenSlots[0].Name != "diamond_sword" {
		t.Fatalf("ContainerSetContent decode mismatch: state=%d count=%d slot0=%+v", w.WindowStateID, w.OpenSlotCount, w.OpenSlots[0])
	}

	// Verify S2CPlayContainerSetContent (winID=0) decodes slots past damaged/enchanted gear (e.g. armor in slot 5)
	helmetID := findItemID(t, "iron_helmet")
	pickID := findItemID(t, "iron_pickaxe")
	logID := findItemID(t, "oak_log")
	var invBuf bytes.Buffer
	_, _ = pk.VarInt(0).WriteTo(&invBuf)  // winID=0 (player inventory)
	_, _ = pk.VarInt(99).WriteTo(&invBuf) // stateID
	_, _ = pk.VarInt(46).WriteTo(&invBuf) // 46 slots
	for s := 0; s < 46; s++ {
		switch s {
		case 5: // head armor: damaged iron_helmet (comp 3: damage=17)
			_, _ = pk.VarInt(1).WriteTo(&invBuf)
			_, _ = pk.VarInt(helmetID).WriteTo(&invBuf)
			_, _ = pk.VarInt(1).WriteTo(&invBuf) // addCount=1
			_, _ = pk.VarInt(0).WriteTo(&invBuf) // remCount=0
			_, _ = pk.VarInt(3).WriteTo(&invBuf) // minecraft:damage
			_, _ = pk.VarInt(17).WriteTo(&invBuf)
		case 9: // main inv: damaged + enchanted iron_pickaxe (comp 3 + comp 13)
			_, _ = pk.VarInt(1).WriteTo(&invBuf)
			_, _ = pk.VarInt(pickID).WriteTo(&invBuf)
			_, _ = pk.VarInt(2).WriteTo(&invBuf) // addCount=2
			_, _ = pk.VarInt(0).WriteTo(&invBuf) // remCount=0
			_, _ = pk.VarInt(3).WriteTo(&invBuf) // minecraft:damage
			_, _ = pk.VarInt(42).WriteTo(&invBuf)
			_, _ = pk.VarInt(13).WriteTo(&invBuf) // minecraft:enchantments
			_, _ = pk.VarInt(1).WriteTo(&invBuf)  // 1 enchantment
			_, _ = pk.VarInt(15).WriteTo(&invBuf) // enchant id
			_, _ = pk.VarInt(3).WriteTo(&invBuf)  // level 3
		case 36: // hotbar slot 0: plain 16x oak_log
			_, _ = pk.VarInt(16).WriteTo(&invBuf)
			_, _ = pk.VarInt(logID).WriteTo(&invBuf)
			_, _ = pk.VarInt(0).WriteTo(&invBuf)
			_, _ = pk.VarInt(0).WriteTo(&invBuf)
		default:
			_, _ = pk.VarInt(0).WriteTo(&invBuf) // empty slot
		}
	}
	w.HandlePacket(pk.Packet{ID: proto.S2CPlayContainerSetContent, Data: invBuf.Bytes()})
	if w.Inv[5].Name != "iron_helmet" || w.Inv[5].Damage != 17 {
		t.Fatalf("slot 5 helmet mismatch: %+v", w.Inv[5])
	}
	if w.Inv[9].Name != "iron_pickaxe" || w.Inv[9].Damage != 42 || !w.Inv[9].Enchanted {
		t.Fatalf("slot 9 pickaxe mismatch: %+v", w.Inv[9])
	}
	if w.Inv[36].Name != "oak_log" || w.Inv[36].Count != 16 {
		t.Fatalf("slot 36 oak_log truncated after component slots: %+v", w.Inv[36])
	}

	// Verify S2CPlayMerchantOffers decodes plain villager trade
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayMerchantOffers,
		pk.VarInt(5),                                   // winID
		pk.VarInt(1),                                   // 1 offer
		pk.VarInt(swordID), pk.VarInt(3), pk.VarInt(0), // buyA: 3x diamond_sword
		pk.VarInt(1), pk.VarInt(swordID), pk.VarInt(0), pk.VarInt(0), // sell: 1x diamond_sword
		pk.Boolean(false), // no buyB
		pk.Boolean(false), // outOfStock
		pk.Int(1),         // uses
		pk.Int(12),        // maxUses
		pk.Int(5),         // xp
		pk.Int(-1),        // specialPriceDiff
		pk.Float(0.05),    // priceMultiplier
		pk.Int(0),         // demand
	))
	if len(w.MerchantOffers) != 1 || w.MerchantOffers[0].BuyACount != 3 || w.MerchantOffers[0].MaxUses != 12 || w.MerchantOffers[0].SpecialPriceDiff != -1 {
		t.Fatalf("MerchantOffers decode mismatch: %+v", w.MerchantOffers)
	}

	// 4. Cooldown, BossEvent, Border, Effects, Experience, Rotation, EntityEvent, DefaultSpawn, Vehicle, Motion, Passengers, Attributes, DamageEvent, Sign
	w.HandlePacket(pk.Marshal(proto.S2CPlayCooldown, pk.Identifier("minecraft:shield"), pk.VarInt(100)))
	if !w.IsItemOnCooldown("shield") {
		t.Errorf("expected shield on cooldown")
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayCooldown, pk.Identifier("minecraft:shield"), pk.VarInt(0)))
	if w.IsItemOnCooldown("shield") {
		t.Errorf("expected shield cooldown cleared")
	}

	bossID := uuid.New()
	var bossAdd bytes.Buffer
	_, _ = pk.UUID(bossID).WriteTo(&bossAdd)
	_, _ = pk.VarInt(0).WriteTo(&bossAdd)
	bossAdd.Write(encodeNBT(t, "Ender Dragon"))
	_, _ = pk.Float(0.75).WriteTo(&bossAdd)
	w.HandlePacket(pk.Packet{ID: proto.S2CPlayBossEvent, Data: bossAdd.Bytes()})
	if got := w.BossHealth("dragon"); math.Abs(float64(got-0.75)) > 1e-4 {
		t.Errorf("BossHealth = %v, want 0.75", got)
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayBossEvent, pk.UUID(bossID), pk.VarInt(2), pk.Float(0.25)))
	if got := w.BossHealth("dragon"); math.Abs(float64(got-0.25)) > 1e-4 {
		t.Errorf("BossHealth after update = %v, want 0.25", got)
	}
	w.HandlePacket(pk.Packet{
		ID:   proto.S2CPlayBossEvent,
		Data: append(append(bossID[:], 3), encodeNBT(t, "Wither")...),
	})
	if w.BossHealth("wither") < 0 {
		t.Errorf("BossHealth after rename failed")
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayBossEvent, pk.UUID(bossID), pk.VarInt(1)))
	if w.BossHealth("") != -1 {
		t.Errorf("expected boss removed")
	}

	w.HandlePacket(pk.Marshal(proto.S2CPlayInitializeBorder, pk.Double(10), pk.Double(20), pk.Double(100), pk.Double(200)))
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetBorderCenter, pk.Double(30), pk.Double(40)))
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetBorderSize, pk.Double(120)))
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetBorderLerpSize, pk.Double(120), pk.Double(160)))
	if w.BorderCenterX != 30 || w.BorderCenterZ != 40 || w.BorderRadius != 80 {
		t.Errorf("border state mismatch: (%v,%v) r=%v", w.BorderCenterX, w.BorderCenterZ, w.BorderRadius)
	}

	w.HandlePacket(pk.Marshal(proto.S2CPlayUpdateMobEffect, pk.VarInt(42), pk.VarInt(EffectHaste), pk.VarInt(1), pk.VarInt(200), pk.Byte(0)))
	if w.EffectLevel(EffectHaste) != 2 {
		t.Errorf("EffectLevel(Haste) = %d, want 2", w.EffectLevel(EffectHaste))
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlayRemoveMobEffect, pk.VarInt(42), pk.VarInt(EffectHaste)))
	if w.EffectLevel(EffectHaste) != 0 {
		t.Errorf("EffectLevel(Haste) after remove = %d, want 0", w.EffectLevel(EffectHaste))
	}

	w.HandlePacket(pk.Marshal(proto.S2CPlaySetExperience, pk.Float(0.5), pk.VarInt(30), pk.VarInt(1395)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayPlayerRotation, pk.Float(90), pk.Boolean(false), pk.Float(10), pk.Boolean(false)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayPlayerRotation, pk.Float(-30), pk.Boolean(true), pk.Float(5), pk.Boolean(true)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayEntityEvent, pk.Int(42), pk.Byte(9)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayEntityEvent, pk.Int(42), pk.Byte(35)))
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetDefaultSpawnPosition, pk.String("minecraft:overworld"), pk.Long(EncodeBlockPos(8, 64, -8)), pk.Float(0), pk.Float(0)))
	w.HandlePacket(pk.Marshal(proto.S2CPlayMoveVehicle, pk.Double(1), pk.Double(2), pk.Double(3), pk.Float(45), pk.Float(0)))
	if w.ExpLevel != 30 || w.Yaw != 45 || w.Pitch != 0 || w.UseItemCompleteSeq != 1 || w.TotemPopSeq != 1 || w.DefaultSpawnPos != [3]int{8, 64, -8} {
		t.Errorf("misc play packet state mismatch")
	}

	// SetEntityMotion + AddEntityMotion with LpVec3
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetEntityMotion, pk.VarInt(42), proto.LpVec3{X: 1.0, Y: 0.5, Z: -1.0}))
	w.HandlePacket(pk.Marshal(proto.S2CPlayAddEntityMotion, pk.VarInt(42), proto.LpVec3{X: 0.5, Y: 0.5, Z: 0.0}))
	if math.Abs(w.VX-1.5) > 1e-2 || math.Abs(w.VY-1.0) > 1e-2 || math.Abs(w.VZ+1.0) > 1e-2 {
		t.Errorf("velocity after LpVec3 motion = (%v,%v,%v)", w.VX, w.VY, w.VZ)
	}

	// SetPassengers
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetPassengers, pk.VarInt(700), pk.VarInt(1), pk.VarInt(42)))
	if w.RidingID != 700 {
		t.Errorf("RidingID = %d, want 700", w.RidingID)
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetPassengers, pk.VarInt(700), pk.VarInt(0)))
	if w.RidingID != 0 {
		t.Errorf("RidingID after dismount = %d, want 0", w.RidingID)
	}

	// UpdateAttributes: movement_speed (26), base=0.1, +0.02 (ADD_VALUE), +0.1 (ADD_MULTIPLIED_BASE), *1.5 (ADD_MULTIPLIED_TOTAL)
	// v1 = 0.1 + 0.02 = 0.12; val = (0.12 + 0.12*0.1) * 1.5 = 0.132 * 1.5 = 0.198
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayUpdateAttributes,
		pk.VarInt(42), pk.VarInt(1),
		pk.VarInt(26), pk.Double(0.1), pk.VarInt(3),
		pk.String("m1"), pk.Double(0.02), pk.VarInt(0),
		pk.String("m2"), pk.Double(0.1), pk.VarInt(1),
		pk.String("m3"), pk.Double(0.5), pk.VarInt(2),
	))
	if math.Abs(w.MovementSpeed-0.198) > 1e-6 {
		t.Errorf("MovementSpeed = %v, want 0.198", w.MovementSpeed)
	}

	// DamageEvent -> attacker = srcCause - 1
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayDamageEvent,
		pk.VarInt(42), pk.VarInt(1), pk.VarInt(89), pk.VarInt(0),
		pk.Boolean(true), pk.Double(1.0), pk.Double(2.0), pk.Double(3.0),
	))
	if w.LastDamageAttackerID != 88 || w.LastDamageSourcePos == nil || !w.IsHostileEntityLocked(&Entity{ID: 88, TypeName: "iron_golem"}, time.Now()) {
		t.Errorf("DamageEvent aggro tracking mismatch: attacker=%d pos=%v", w.LastDamageAttackerID, w.LastDamageSourcePos)
	}

	// BlockEntityData sign text
	signNBT := encodeNBT(t, map[string]any{
		"front_text": map[string]any{
			"messages": []any{`{"text":"Line 1"}`, `"Line 2"`, ""},
		},
	})
	var signBuf bytes.Buffer
	_, _ = pk.Long(EncodeBlockPos(4, 65, -9)).WriteTo(&signBuf)
	_, _ = pk.VarInt(7).WriteTo(&signBuf)
	signBuf.Write(signNBT)
	w.HandlePacket(pk.Packet{ID: proto.S2CPlayBlockEntityData, Data: signBuf.Bytes()})
	if got := w.SignTextAt(4, 65, -9); got != "Line 1 / Line 2" {
		t.Errorf("SignTextAt = %q, want 'Line 1 / Line 2'", got)
	}

	// SetEntityData: onFire, Air, living aiming, blaze aiming, dropped item, item_frame direction+item, serializer skipping
	itemType := findEntityTypeID(t, "item")
	blazeType := findEntityTypeID(t, "blaze")
	w.Entities[200] = &Entity{ID: 200, TypeID: itemType, TypeName: "item"}
	w.Entities[201] = &Entity{ID: 201, TypeID: blazeType, TypeName: "blaze"}
	w.Entities[202] = &Entity{ID: 202, TypeID: frameType, TypeName: "item_frame"}

	w.HandlePacket(pk.Marshal(
		proto.S2CPlaySetEntityData,
		pk.VarInt(42),
		pk.UnsignedByte(0), pk.VarInt(0), pk.Byte(0x01), // onFire
		pk.UnsignedByte(1), pk.VarInt(1), pk.VarInt(150), // Air=150
		pk.UnsignedByte(14), pk.VarInt(11), pk.Boolean(true), pk.Long(EncodeBlockPos(1, 64, 1)), // sleepingPos
		pk.UnsignedByte(0xFF),
	))
	if !w.OnFire || w.Air != 150 || !w.Sleeping {
		t.Errorf("self entity data mismatch: fire=%v air=%d sleep=%v", w.OnFire, w.Air, w.Sleeping)
	}

	var blazeMeta bytes.Buffer
	_, _ = pk.VarInt(201).WriteTo(&blazeMeta)
	blazeMeta.WriteByte(2)
	_, _ = pk.VarInt(5).WriteTo(&blazeMeta) // COMPONENT
	blazeMeta.Write(encodeNBT(t, "Blaze"))
	blazeMeta.WriteByte(16)
	_, _ = pk.VarInt(0).WriteTo(&blazeMeta) // BYTE
	blazeMeta.WriteByte(0x01)               // blaze charged
	blazeMeta.WriteByte(0xFF)
	w.HandlePacket(pk.Packet{ID: proto.S2CPlaySetEntityData, Data: blazeMeta.Bytes()})
	if !w.Entities[201].Aiming {
		t.Errorf("expected blaze Aiming=true")
	}

	w.HandlePacket(pk.Marshal(
		proto.S2CPlaySetEntityData,
		pk.VarInt(200),
		pk.UnsignedByte(8), pk.VarInt(7), pk.VarInt(1), pk.VarInt(swordID),
		pk.UnsignedByte(0xFF),
	))
	if w.Entities[200].ItemName != "diamond_sword" {
		t.Errorf("dropped item name = %q, want diamond_sword", w.Entities[200].ItemName)
	}

	w.HandlePacket(pk.Marshal(
		proto.S2CPlaySetEntityData,
		pk.VarInt(202),
		pk.UnsignedByte(8), pk.VarInt(12), pk.VarInt(4), // west -> Yaw=90
		pk.UnsignedByte(9), pk.VarInt(7), pk.VarInt(1), pk.VarInt(swordID),
		pk.UnsignedByte(0xFF),
	))
	if w.Entities[202].Yaw != 90 || w.Entities[202].ItemName != "diamond_sword" {
		t.Errorf("item_frame meta mismatch: %+v", w.Entities[202])
	}

	// PlayerInfoUpdate with skin texture URL + SkinURLByPlayerName
	pu := uuid.New()
	texJSON := `{"textures":{"SKIN":{"url":"http://textures.minecraft.net/skin/abc"}}}`
	texB64 := base64.StdEncoding.EncodeToString([]byte(texJSON))
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayPlayerInfoUpdate,
		pk.Byte(0x01), pk.VarInt(1),
		pk.UUID(pu), pk.String("Hero"), pk.VarInt(1),
		pk.String("textures"), pk.String(texB64), pk.Boolean(false),
	))
	if got := w.SkinURLByPlayerName("hero"); got != "https://textures.minecraft.net/skin/abc" {
		t.Errorf("SkinURLByPlayerName = %q", got)
	}

	// Respawn across dimension clears chunks/entities/effects
	w.HandlePacket(pk.Marshal(
		proto.S2CPlayRespawn,
		pk.VarInt(1), pk.String("minecraft:the_nether"), pk.VarInt(0),
	))
	if w.Dimension != "the_nether" || len(w.Entities) != 0 || w.OnFire || w.Sleeping {
		t.Errorf("cross-dimension Respawn did not reset world state: dim=%q ents=%d", w.Dimension, len(w.Entities))
	}

	// SetTime fallback without clock updates & SyncDayTime
	w.GameTime = 0
	w.DayTime = 0
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetTime, pk.Long(25000), pk.VarInt(0)))
	if w.DayTime != 1000 {
		t.Errorf("SetTime initial fallback = %d, want 1000", w.DayTime)
	}
	w.HandlePacket(pk.Marshal(proto.S2CPlaySetTime, pk.Long(25100), pk.VarInt(0)))
	if w.DayTime != 1100 {
		t.Errorf("SetTime advance fallback = %d, want 1100", w.DayTime)
	}
	w.SyncDayTime(48500)
	if w.DayTime != 500 {
		t.Errorf("SyncDayTime = %d, want 500", w.DayTime)
	}
}

func TestSNBTSyncAndSlotDetail(t *testing.T) {
	w := New()

	// Equipment sync (head, chest, legs, feet, offhand)
	equipSNBT := `{head:{count:1,id:"minecraft:diamond_helmet",components:{"minecraft:damage":10,"minecraft:enchantments":{"minecraft:protection":4}}},feet:{count:1,id:"minecraft:netherite_boots",components:{"minecraft:enchantments":{"minecraft:depth_strider":3}}},offhand:{count:1,id:"minecraft:shield"}}`
	w.SyncEquipmentFromSNBT(equipSNBT)
	if w.Inv[5].Name != "diamond_helmet" || w.Inv[5].Enchants["protection"] != 4 || w.Inv[5].Damage != 10 {
		t.Fatalf("head slot mismatch: %+v", w.Inv[5])
	}
	if w.Inv[8].Name != "netherite_boots" || w.BootEnchantLevel("depth_strider") != 3 {
		t.Fatalf("feet slot mismatch: %+v", w.Inv[8])
	}
	if w.Inv[45].Name != "shield" {
		t.Fatalf("offhand slot mismatch: %+v", w.Inv[45])
	}

	// Inventory sync preserves armor & offhand and maps hotbar/main slots
	invSNBT := `[{Slot:0b,count:1,id:"minecraft:diamond_pickaxe",components:{"minecraft:damage":5}},{Slot:9b,count:1,id:"minecraft:potion",components:{"minecraft:potion_contents":{potion:"minecraft:healing"}}},{Slot:10b,count:1,id:"minecraft:diamond_pickaxe",components:{"minecraft:damage":5}}]`
	w.SyncInventoryFromSNBT(invSNBT)
	if !w.IsInvSynced() {
		t.Fatalf("expected IsInvSynced=true")
	}
	if w.Inv[5].Name != "diamond_helmet" || w.Inv[45].Name != "shield" {
		t.Fatalf("SyncInventoryFromSNBT overwrote equipment: head=%+v offhand=%+v", w.Inv[5], w.Inv[45])
	}
	if w.Inv[36].Name != "diamond_pickaxe" || w.Inv[9].Potion != "healing" {
		t.Fatalf("inventory slots mismatch: hotbar0=%+v slot9=%+v", w.Inv[36], w.Inv[9])
	}
	details := w.InvDetails()
	joined := strings.Join(details, " | ")
	if !strings.Contains(joined, "diamond_pickaxe[dur:1556/1561] (×2)") || !strings.Contains(joined, "potion[healing]") {
		t.Errorf("InvDetails unexpected: %v", details)
	}
	if got := ParseSNBTSlotDetail("enchanted_book", `{components:{"minecraft:stored_enchantments":{"minecraft:mending":1}}}`); got != "enchanted_book[mending:1]" {
		t.Errorf("ParseSNBTSlotDetail = %q", got)
	}

	// Test extractTextComponentPlain helper
	nbtStr := []byte{0x08, 0x00, 0x05, 'H', 'e', 'l', 'l', 'o'}
	if got := extractTextComponentPlain(nbtStr); got != "Hello" {
		t.Errorf("extractTextComponentPlain(Tag_String) = %q, want Hello", got)
	}
}

// TestSyncInventoryFromSNBTNestedContainerIsolation exposes a real bug in world.go:
// SyncInventoryFromSNBT strips nested compounds for Slot/count/id, but calls parseSNBTEnchants,
// parseSNBTDamage, and parseSNBTPotion on the unstripped SNBT string, leaking inner shulker/bundle
// item metadata onto the outer container Slot itself.
func TestSyncInventoryFromSNBTNestedContainerIsolation(t *testing.T) {
	w := New()
	shulkerSNBT := `[{Slot:0b,count:1,id:"minecraft:shulker_box",components:{"minecraft:container":[{slot:0,item:{count:1,id:"minecraft:diamond_pickaxe",components:{"minecraft:damage":50,"minecraft:enchantments":{"minecraft:efficiency":5}}}}]}}]`
	w.SyncInventoryFromSNBT(shulkerSNBT)

	box := w.Inv[36]
	if box.Name != "shulker_box" {
		t.Fatalf("slot 36 Name = %q, want shulker_box", box.Name)
	}
	if box.Enchanted || len(box.Enchants) > 0 || box.Damage != 0 {
		t.Fatalf("nested item metadata leaked onto outer shulker_box Slot: %+v", box)
	}
}

// TestSyncEquipmentFromSNBTNestedKeyIsolation exposes a real bug in world.go:
// SyncEquipmentFromSNBT searches `inner` with strings.Index(inner, key+":") without respecting
// SNBT nesting, so a nested compound with a matching key (e.g. `legs:{count:1,id:"minecraft:diamond_leggings"}`
// inside `head`'s custom_data) is falsely parsed as worn legs equipment.
func TestSyncEquipmentFromSNBTNestedKeyIsolation(t *testing.T) {
	w := New()
	equipSNBT := `{head:{count:1,id:"minecraft:iron_helmet",components:{"minecraft:custom_data":{legs:{count:1,id:"minecraft:diamond_leggings"}}}},feet:{count:1,id:"minecraft:iron_boots"}}`
	w.SyncEquipmentFromSNBT(equipSNBT)

	if w.Inv[7].Name != "" {
		t.Fatalf("expected empty legs slot (Inv[7]), got %+v due to nested key match", w.Inv[7])
	}
	if w.Inv[5].Name != "iron_helmet" || w.Inv[8].Name != "iron_boots" {
		t.Fatalf("head/feet mismatch: head=%+v feet=%+v", w.Inv[5], w.Inv[8])
	}
}

func TestSoundPacketsDecoding(t *testing.T) {
	w := New()
	w.EntityID = 42
	w.X, w.Y, w.Z = 10, 64, -5
	w.Entities[99] = &Entity{ID: 99, TypeName: "skeleton", X: 14, Y: 64, Z: -2}

	// 1. S2CPlaySound with registry holder (id=1 -> registry 0 = entity.allay.ambient_with_item)
	w.HandlePacket(pk.Marshal(
		proto.S2CPlaySound,
		pk.VarInt(1),     // holder ID 0+1
		pk.VarInt(4),     // block source
		pk.Int(80),       // x=10.0
		pk.Int(512),      // y=64.0
		pk.Int(-40),      // z=-5.0
		pk.Float(0.8),    // volume
		pk.Float(1.1),    // pitch
		pk.Long(1234567), // seed
	))
	// 2. S2CPlaySoundEntity with inline holder (id=0 + Identifier + hasRange=false)
	w.HandlePacket(pk.Marshal(
		proto.S2CPlaySoundEntity,
		pk.VarInt(0),
		pk.Identifier("minecraft:entity.skeleton.shoot"),
		pk.Boolean(false),
		pk.VarInt(5),  // hostile
		pk.VarInt(99), // skeleton entity
		pk.Float(1.0),
		pk.Float(0.95),
		pk.Long(999),
	))

	evs, seq := w.SoundsSince(0)
	if seq != 2 || len(evs) != 2 {
		t.Fatalf("expected 2 decoded sounds, got seq=%d evs=%+v", seq, evs)
	}
	if evs[0].Name != proto.SoundEventNameByID(0) || evs[0].X != 10 || evs[0].Y != 64 || evs[0].Z != -5 {
		t.Fatalf("sound[0] mismatch: %+v", evs[0])
	}
	if evs[1].Name != "entity.skeleton.shoot" || evs[1].X != 14 || evs[1].Z != -2 {
		t.Fatalf("sound[1] mismatch: %+v", evs[1])
	}
}
