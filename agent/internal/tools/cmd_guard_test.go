package tools

import "testing"

func TestValidateAdminCommand(t *testing.T) {
	blocked := []string{
		"stop",
		"/op Moo_Agent",
		"minecraft:whitelist remove someone",
		"ban griefplayer",
		"kick player1",
		"reload",
		"datapack disable vanilla",
		"execute as @a run stop",
	}
	for _, cmd := range blocked {
		if ok, _ := ValidateAdminCommand(cmd); ok {
			t.Errorf("expected BLOCKED for %q, got allowed", cmd)
		}
	}

	allowed := []string{
		"data get block 311 66 -472 Items",
		"data get entity minorcell equipment",
		"execute if entity @e[type=minecraft:villager]",
		"time set day",
		"weather clear",
		"locate structure mineshaft",
		"setblock 304 67 -468 minecraft:torch",
		"fill 280 65 -490 320 75 -450 stone",
		"clone 0 0 0 10 10 10 20 20 20",
		"summon minecraft:cow 345 66 -468",
		"give player1 minecraft:torch 64",
		"tp player1 304 66 -468",
		"clear player1 minecraft:poppy",
		"kill @e[type=zombie,distance=..16]",
		"gamerule doDaylightCycle true",
	}
	for _, cmd := range allowed {
		if ok, reason := ValidateAdminCommand(cmd); !ok {
			t.Errorf("expected ALLOWED for %q, got blocked (%s)", cmd, reason)
		}
	}
}
