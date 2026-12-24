package tools

import "testing"

func TestValidateMayorCommand(t *testing.T) {
	blocked := []string{
		"kill @e",
		"/kill @e[type=zombie]",
		"minecraft:kill Moo_Agent",
		"execute as @e[type=zombie] run kill @s",
		"execute at Moo_Agent run execute as @a run kill @s",
		"stop",
		"op Moo_Agent",
		"whitelist remove minorcell",
		"gamerule keepInventory false",
		"summon minecraft:wither 300 70 -460",
		"summon tnt 300 70 -460",
		"fill 280 65 -490 320 75 -450 air",
		"fill ~ ~ ~ ~5 ~5 ~5 stone",
		"clear @a",
		"clear minorcell",
		"item replace entity minorcell armor.head with minecraft:diamond_helmet",
		"tp @a 0 100 0",
		"clone 0 0 0 10 10 10 20 20 20",
	}
	for _, cmd := range blocked {
		if ok, _ := ValidateMayorCommand(cmd); ok {
			t.Errorf("expected BLOCKED for %q, got allowed", cmd)
		}
	}

	allowed := []string{
		"data get block 311 66 -472 Items",
		"/data get entity Moo_Agent Pos",
		"execute if entity @e[type=minecraft:villager]",
		"time set day",
		"weather clear",
		"locate biome minecraft:forest",
		"setblock 304 67 -468 minecraft:torch",
		"fill 300 66 -470 303 66 -467 minecraft:spruce_slab[type=bottom] replace air",
		"summon minecraft:cow 345 66 -468",
		"give Moo_Agent minecraft:torch 16",
		"effect give Moo_Agent minecraft:night_vision 120 0 true",
		"clear minorcell minecraft:poppy",
		"tp minorcell 304 66 -468",
	}
	for _, cmd := range allowed {
		if ok, reason := ValidateMayorCommand(cmd); !ok {
			t.Errorf("expected ALLOWED for %q, got blocked (%s)", cmd, reason)
		}
	}
}
