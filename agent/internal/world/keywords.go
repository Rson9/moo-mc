package world

import (
	"strings"
	"sync"

	"github.com/minorcell/moo-mc/agent/internal/proto"
)

var (
	canonicalBlockOnce  sync.Once
	canonicalEntityOnce sync.Once
	canonicalBlockSet   map[string]bool
	canonicalEntitySet  map[string]bool

	itemMatcherCache   sync.Map // kw -> func(string) bool
	blockMatcherCache  sync.Map
	entityMatcherCache sync.Map
)

func canonicalBlock(name string) bool {
	canonicalBlockOnce.Do(func() {
		canonicalBlockSet = make(map[string]bool, len(proto.BlockNames))
		for _, n := range proto.BlockNames {
			canonicalBlockSet[n] = true
		}
	})
	return canonicalBlockSet[name]
}

func canonicalEntity(name string) bool {
	canonicalEntityOnce.Do(func() {
		canonicalEntitySet = make(map[string]bool, len(proto.EntityTypeNames))
		for _, n := range proto.EntityTypeNames {
			if n != "" {
				canonicalEntitySet[n] = true
			}
		}
	})
	return canonicalEntitySet[name]
}

var colorPrefixes = []string{
	"light_blue_", "light_gray_", "black_", "blue_", "brown_", "cyan_", "gray_", "green_",
	"lime_", "magenta_", "orange_", "pink_", "purple_", "red_", "white_", "yellow_",
}

func stripColorPrefix(name string) string {
	for _, p := range colorPrefixes {
		if strings.HasPrefix(name, p) {
			return strings.TrimPrefix(name, p)
		}
	}
	return name
}

func keywordTagCandidates(kw string, extra ...string) []string {
	out := []string{kw}
	if !strings.HasSuffix(kw, "s") {
		out = append(out, kw+"s")
	}
	out = append(out, extra...)
	return out
}

func collectTagMembers(get func(string) []string, tags []string) map[string]bool {
	var set map[string]bool
	for _, tag := range tags {
		members := get(tag)
		if len(members) == 0 {
			continue
		}
		if set == nil {
			set = make(map[string]bool, len(members))
		}
		for _, m := range members {
			set[strings.TrimPrefix(m, "minecraft:")] = true
		}
	}
	return set
}

func keywordFamilyMatches(name, kw string) bool {
	rem := stripColorPrefix(name)
	base := strings.TrimSuffix(kw, "s")
	if rem == kw || (base != "" && rem == base) {
		return true
	}
	if strings.HasSuffix(rem, "_"+kw) || (base != "" && strings.HasSuffix(rem, "_"+base)) {
		return true
	}
	return false
}

func normalizeKeyword(raw string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "minecraft:")
}

func buildItemMatcher(kw string) func(string) bool {
	kw = normalizeKeyword(kw)
	if kw == "" {
		return func(string) bool { return false }
	}
	_, isCanonical := proto.ItemProps(kw)
	tags := collectTagMembers(proto.ItemTagMembers, keywordTagCandidates(kw))
	return func(itemName string) bool {
		name := normalizeKeyword(itemName)
		if name == "" {
			return false
		}
		if name == kw {
			return true
		}
		if isCanonical {
			return false
		}
		if tags != nil {
			return tags[name]
		}
		if keywordFamilyMatches(name, kw) {
			return true
		}
		return strings.Contains(name, kw)
	}
}

func buildBlockMatcher(kw string) func(string) bool {
	kw = normalizeKeyword(kw)
	if kw == "" {
		return func(string) bool { return false }
	}
	isCanonical := canonicalBlock(kw)
	var tags map[string]bool
	if !isCanonical && !strings.HasSuffix(kw, "_ore") {
		// Prefer the dedicated ore tag (copper -> copper_ores) over ambiguous material-family tags
		// (vanilla also has a "copper" tag that only contains copper blocks).
		tags = collectTagMembers(proto.BlockTagMembers, []string{kw + "_ores"})
	}
	if tags == nil {
		tags = collectTagMembers(proto.BlockTagMembers, keywordTagCandidates(kw))
	}
	return func(blockName string) bool {
		name := normalizeKeyword(blockName)
		if name == "" {
			return false
		}
		if name == kw {
			return true
		}
		if isCanonical {
			return false
		}
		if tags != nil {
			return tags[name]
		}
		if keywordFamilyMatches(name, kw) {
			return true
		}
		return strings.Contains(name, kw)
	}
}

func buildEntityMatcher(kw string) func(string) bool {
	kw = normalizeKeyword(kw)
	if kw == "" {
		return func(string) bool { return false }
	}
	isCanonical := canonicalEntity(kw)
	tags := collectTagMembers(proto.EntityTagMembers, keywordTagCandidates(kw))
	return func(entityName string) bool {
		name := normalizeKeyword(entityName)
		if name == "" {
			return false
		}
		if name == kw {
			return true
		}
		if isCanonical {
			return false
		}
		if tags != nil {
			return tags[name]
		}
		return strings.Contains(name, kw)
	}
}

func cachedMatcher(cache *sync.Map, build func(string) func(string) bool, kw string) func(string) bool {
	kw = normalizeKeyword(kw)
	if v, ok := cache.Load(kw); ok {
		return v.(func(string) bool)
	}
	f := build(kw)
	actual, _ := cache.LoadOrStore(kw, f)
	return actual.(func(string) bool)
}

// ItemKeywordMatches resolves an inventory item keyword to canonical item IDs using:
// exact id -> official item tag family -> color/suffix family -> safe substring fallback.
// A canonical item ID (e.g. "coal", "glass") NEVER substring-matches derivative items like "charcoal".
func ItemKeywordMatches(itemName, kw string) bool {
	return cachedMatcher(&itemMatcherCache, buildItemMatcher, kw)(itemName)
}

// BlockKeywordMatches resolves a block keyword using the same exact -> tag -> family -> substring policy.
func BlockKeywordMatches(blockName, kw string) bool {
	return cachedMatcher(&blockMatcherCache, buildBlockMatcher, kw)(blockName)
}

// EntityKeywordMatches resolves an entity keyword: exact id / official entity tag family / substring,
// with canonical entity IDs protected from substring matches (e.g. "pig" never matches "piglin").
func EntityKeywordMatches(entityName, kw string) bool {
	return cachedMatcher(&entityMatcherCache, buildEntityMatcher, kw)(entityName)
}
