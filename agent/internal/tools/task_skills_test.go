package tools

import "testing"

func TestParseCardinalDirAndTunnelOreClassifier(t *testing.T) {
	dx, dz, _ := parseCardinalDir("north", 0)
	if dx != 0 || dz != -1 {
		t.Fatalf("north = (%d,%d), want (0,-1)", dx, dz)
	}
	dx, dz, _ = parseCardinalDir("", -90) // MC yaw -90 = +X east
	if dx != 1 || dz != 0 {
		t.Fatalf("yaw -90 = (%d,%d), want (1,0)", dx, dz)
	}
	dx, dz, _ = parseCardinalDir("", 180) // MC yaw 180 = -Z north
	if dx != 0 || dz != -1 {
		t.Fatalf("yaw 180 = (%d,%d), want (0,-1)", dx, dz)
	}
	if !isValuableTunnelOre("iron_ore") || !isValuableTunnelOre("ancient_debris") || isValuableTunnelOre("stone") {
		t.Fatalf("unexpected isValuableTunnelOre classification")
	}
}
