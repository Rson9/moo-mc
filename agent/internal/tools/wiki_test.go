package tools

import (
	"strings"
	"testing"
)

func TestExtractWikiSection(t *testing.T) {
	sample := "Hopper intro.\n\n== Obtaining ==\nCraft with 5 iron ingots and 1 chest.\n\n== Usage ==\nTransfers items at 2.5/s."
	got := extractWikiSection(sample, "usage", 500)
	if !strings.Contains(got, "2.5/s") || strings.Contains(got, "Obtaining") {
		t.Fatalf("unexpected section extract: %q", got)
	}
	if !hasCJK("漏斗") || hasCJK("hopper") {
		t.Fatalf("hasCJK detection failed")
	}
}
