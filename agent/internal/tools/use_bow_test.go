package tools

import "testing"

func TestCalcBowAngles(t *testing.T) {
	// Target 30 blocks ahead at same elevation: pitch must be negative (aim slightly up to counter gravity)
	yaw, pitch := calcBowAngles(0, 66, 0, 0, 66, 30)
	if yaw < -1 || yaw > 1 {
		t.Fatalf("expected yaw ~0 for +Z target, got %.2f", yaw)
	}
	if pitch >= 0 || pitch < -25 {
		t.Fatalf("expected slight upward pitch (-1..-25 deg) for 30m flat shot, got %.2f", pitch)
	}

	// Flying ghast 20 blocks ahead and 20 blocks higher: must aim strongly upward (pitch < -45 deg)
	_, highPitch := calcBowAngles(0, 66, 0, 20, 86, 0)
	if highPitch > -45 || highPitch < -80 {
		t.Fatalf("expected steep upward pitch for flying ghast, got %.2f", highPitch)
	}
}
