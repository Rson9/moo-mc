package tools

import (
	"math"
	"testing"
)

func TestSolveBowElevationExactHit(t *testing.T) {
	cases := []struct {
		name   string
		horiz  float64
		dy     float64
		maxErr float64
	}{
		{"mid_flat_25m", 25, 0, 0.15},
		{"pillar_crystal_37m_up25", 27, 25, 0.2},
		{"long_range_70m_up10", 70, 10, 0.25},
		{"downhill_40m_down15", 40, -15, 0.2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ang, ok := solveBowElevation(tc.horiz, tc.dy, false)
			if !ok {
				t.Fatalf("expected reachable shot for %+v", tc)
			}
			y, _, reached := simulateBow2D(ang, tc.horiz, tc.dy)
			if !reached {
				t.Fatalf("arrow did not reach horiz=%.1f", tc.horiz)
			}
			if diff := math.Abs(y - tc.dy); diff > tc.maxErr {
				t.Fatalf("ballistic error %.3f > %.3f (got y=%.2f want=%.2f, pitch=%.1f°)", diff, tc.maxErr, y, tc.dy, -ang*180/math.Pi)
			}
		})
	}
}

func TestSolveBowHighArcHigherThanLowArc(t *testing.T) {
	low, ok1 := solveBowElevation(25, 10, false)
	high, ok2 := solveBowElevation(25, 10, true)
	if !ok1 || !ok2 {
		t.Fatalf("expected both low and high arcs reachable: ok1=%v ok2=%v", ok1, ok2)
	}
	if high <= low+0.15 {
		t.Fatalf("expected high arc (%.2f rad) noticeably steeper than low arc (%.2f rad)", high, low)
	}
	yHigh, _, reached := simulateBow2D(high, 25, 10)
	if !reached || math.Abs(yHigh-10) > 0.25 {
		t.Fatalf("high arc missed target: y=%.2f reached=%v", yHigh, reached)
	}
}
