package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExtractWikiSection(t *testing.T) {
	sample := "Hopper intro.\n\n== Empty ==\n\n== Obtaining ==\nCraft with 5 iron ingots and 1 chest.\n\n== Usage ==\nTransfers items at 2.5/s."
	got, ok := extractWikiSection(sample, "usage", 500)
	if !ok || !strings.Contains(got, "2.5/s") || strings.Contains(got, "Obtaining") {
		t.Fatalf("unexpected section extract: ok=%v got=%q", ok, got)
	}
	if _, ok := extractWikiSection(sample, "nonexistent", 500); ok {
		t.Fatalf("expected missing section to return ok=false")
	}
	secs := listWikiSections(sample)
	if len(secs) != 3 || secs[1] != "Obtaining" || secs[2] != "Usage" {
		t.Fatalf("unexpected sections: %v", secs)
	}
	cleaned := stripEmptyHeadings(sample)
	if strings.Contains(cleaned, "== Empty ==") {
		t.Fatalf("expected empty heading stripped: %q", cleaned)
	}
}

func TestWikiLive(t *testing.T) {
	if os.Getenv("WIKI_LIVE") != "1" {
		t.Skip("set WIKI_LIVE=1 to run live Minecraft Wiki queries")
	}
	tb := &Toolbox{}
	cases := []map[string]any{
		{"query": "hopper"},
		{"query": "copper_ore", "section": "Obtaining"},
		{"query": "redstone_repeater", "section": "Usage"},
		{"query": "Commands/fill"},
		{"query": "nonexistent_block_xyz123"},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		res := tb.Wiki(ctx, tc)
		cancel()
		b, _ := json.MarshalIndent(res, "", "  ")
		t.Logf("\n=== QUERY: %v ===\n%s\n", tc, string(b))
	}
}
