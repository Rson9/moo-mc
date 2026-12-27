package world

import "testing"

func TestParseSNBTEnchantsAndPotion(t *testing.T) {
	pickSNBT := `{Slot:0b,count:1,id:"minecraft:netherite_pickaxe",components:{"minecraft:damage":51,"minecraft:enchantments":{"minecraft:efficiency":5,"minecraft:fortune":3,"minecraft:mending":1}}}`
	ench := parseSNBTEnchants(pickSNBT)
	if ench["efficiency"] != 5 || ench["fortune"] != 3 || ench["mending"] != 1 {
		t.Fatalf("unexpected enchants: %v", ench)
	}
	s := Slot{Name: "netherite_pickaxe", Count: 1, Damage: 51, Enchanted: true, Enchants: ench}
	detail := FormatSlotDetail(s)
	want := "netherite_pickaxe[efficiency:5,fortune:3,mending:1,dur:1980/2031]"
	if detail != want {
		t.Fatalf("FormatSlotDetail = %q, want %q", detail, want)
	}

	potSNBT := `{Slot:1b,count:1,id:"minecraft:potion",components:{"minecraft:potion_contents":{potion:"minecraft:long_slow_falling"}}}`
	if got := parseSNBTPotion(potSNBT); got != "long_slow_falling" {
		t.Fatalf("parseSNBTPotion = %q, want long_slow_falling", got)
	}
	ps := Slot{Name: "potion", Count: 1, Potion: "long_slow_falling"}
	if got := FormatSlotDetail(ps); got != "potion[long_slow_falling]" {
		t.Fatalf("FormatSlotDetail(potion) = %q", got)
	}
}
