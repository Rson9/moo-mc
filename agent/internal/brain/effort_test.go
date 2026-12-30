package brain

import "testing"

func TestEscalateEffort(t *testing.T) {
	cases := []struct {
		base  string
		fails int
		want  string
	}{
		{"low", 0, "low"}, {"low", 1, "low"}, {"low", 2, "medium"}, {"low", 4, "high"},
		{"medium", 2, "high"}, {"high", 5, "high"}, {"xhigh", 3, "xhigh"}, {"", 3, ""},
	}
	for _, c := range cases {
		if got := escalateEffort(c.base, c.fails); got != c.want {
			t.Fatalf("escalateEffort(%q,%d)=%q want %q", c.base, c.fails, got, c.want)
		}
	}
}
