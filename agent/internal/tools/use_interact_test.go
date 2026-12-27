package tools

import (
	"testing"
	"time"
)

func TestDrinkDuration(t *testing.T) {
	cases := []struct {
		item string
		want time.Duration
	}{
		{"potion", 1750 * time.Millisecond},
		{"milk_bucket", 1750 * time.Millisecond},
		{"ominous_bottle", 1750 * time.Millisecond},
		{"honey_bottle", 2150 * time.Millisecond},
		{"splash_potion", 0},
		{"lingering_potion", 0},
		{"ender_eye", 0},
		{"cooked_beef", 0},
	}
	for _, tc := range cases {
		if got := drinkDuration(tc.item); got != tc.want {
			t.Errorf("drinkDuration(%q) = %v, want %v", tc.item, got, tc.want)
		}
	}
}

func TestCompassDirection(t *testing.T) {
	cases := []struct {
		dx, dz      float64
		wantLabel   string
		wantBearing int
	}{
		{0, -10, "北 (N)", 0},
		{10, -10, "东北 (NE)", 45},
		{10, 0, "东 (E)", 90},
		{10, 10, "东南 (SE)", 135},
		{0, 10, "南 (S)", 180},
		{-10, 10, "西南 (SW)", 225},
		{-10, 0, "西 (W)", 270},
		{-10, -10, "西北 (NW)", 315},
	}
	for _, tc := range cases {
		label, deg := compassDirection(tc.dx, tc.dz)
		if label != tc.wantLabel || deg != tc.wantBearing {
			t.Errorf("compassDirection(%.1f, %.1f) = (%q, %d), want (%q, %d)",
				tc.dx, tc.dz, label, deg, tc.wantLabel, tc.wantBearing)
		}
	}
}
