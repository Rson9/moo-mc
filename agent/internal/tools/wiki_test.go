package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestExtractWikiSectionAndPagination(t *testing.T) {
	sample := "Hopper intro.\n\n== Empty ==\n\n== Obtaining ==\nCraft with 5 iron ingots and 1 chest.\n\n== Usage ==\nTransfers items at 2.5/s."
	got, ok := extractWikiSectionText(sample, "usage")
	if !ok || !strings.Contains(got, "2.5/s") || strings.Contains(got, "Obtaining") {
		t.Fatalf("unexpected section extract: ok=%v got=%q", ok, got)
	}
	if _, ok := extractWikiSectionText(sample, "nonexistent"); ok {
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

	// Verify paragraph-boundary pagination
	longText := strings.Repeat("Line one of wiki content.\n", 10)
	pages := paginateWikiText(longText, 80)
	if len(pages) < 3 {
		t.Fatalf("expected >= 3 pages, got %d: %v", len(pages), pages)
	}
	for i, p := range pages {
		if len([]rune(p)) > 80 {
			t.Fatalf("page %d exceeds 80 runes: %d", i+1, len([]rune(p)))
		}
	}
}

func TestWikiLive(t *testing.T) {
	if os.Getenv("WIKI_LIVE") != "1" {
		t.Skip("set WIKI_LIVE=1 to run live Minecraft Wiki queries")
	}
	tb := &Toolbox{}
	cases := []map[string]any{
		{"query": "composter", "section": "Usage", "page": 1},
		{"query": "composter", "section": "Usage", "page": 2},
		{"query": "Commands/fill", "page": 1},
		{"query": "Commands/fill", "page": 2},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		res := tb.Wiki(ctx, tc)
		cancel()
		b, _ := json.MarshalIndent(res, "", "  ")
		t.Logf("\n=== QUERY: %v (summary len=%d) ===\n%s\n", tc, len([]rune(strArg(res, "summary"))), string(b))
	}
}
