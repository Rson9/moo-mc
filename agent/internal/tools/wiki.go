package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const mcWikiAPI = "https://minecraft.wiki/api.php"

type wikiCacheEntry struct {
	result map[string]any
	at     time.Time
}

var (
	wikiMu    sync.RWMutex
	wikiCache = map[string]wikiCacheEntry{}
	wikiHTTP  = &http.Client{Timeout: 10 * time.Second}
)

func wikiGetJSON(ctx context.Context, params url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mcWikiAPI+"?"+params.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "MooAgent/1.0 (Minecraft Bot)")
	resp, err := wikiHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wiki HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

// listWikiSections returns top-level (== Heading ==) section names from MediaWiki plaintext.
func listWikiSections(fullText string) []string {
	var sections []string
	for _, line := range strings.Split(fullText, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "== ") && strings.HasSuffix(t, " ==") && !strings.HasPrefix(t, "===") {
			name := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(t, "== "), " =="))
			if name != "" {
				sections = append(sections, name)
			}
		}
	}
	return sections
}

func headingLevel(s string) int {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "==") || !strings.HasSuffix(t, "==") {
		return 0
	}
	n := 0
	for n < len(t) && t[n] == '=' {
		n++
	}
	return n
}

// stripEmptyHeadings removes MediaWiki headings that have no body text or child subheadings.
func stripEmptyHeadings(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if lvl := headingLevel(lines[i]); lvl > 0 {
			hasContent := false
			for j := i + 1; j < len(lines); j++ {
				t := strings.TrimSpace(lines[j])
				if t == "" {
					continue
				}
				nextLvl := headingLevel(lines[j])
				if nextLvl == 0 || nextLvl > lvl {
					hasContent = true
				}
				break
			}
			if !hasContent {
				continue
			}
		}
		out = append(out, lines[i])
	}
	cleaned := strings.TrimSpace(strings.Join(out, "\n"))
	for strings.Contains(cleaned, "\n\n\n") {
		cleaned = strings.ReplaceAll(cleaned, "\n\n\n", "\n\n")
	}
	return cleaned
}

func extractWikiSection(fullText, sectionKW string, maxRunes int) (string, bool) {
	text := stripEmptyHeadings(fullText)
	if sectionKW != "" {
		kw := strings.ToLower(strings.TrimSpace(sectionKW))
		lines := strings.Split(text, "\n")
		start := -1
		for i, line := range lines {
			t := strings.TrimSpace(line)
			if strings.HasPrefix(t, "==") && strings.Contains(strings.ToLower(t), kw) {
				start = i
				break
			}
		}
		if start < 0 {
			return "", false
		}
		var sb strings.Builder
		sb.WriteString(lines[start])
		for i := start + 1; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if strings.HasPrefix(t, "== ") && !strings.HasPrefix(t, "===") {
				break
			}
			sb.WriteByte('\n')
			sb.WriteString(lines[i])
		}
		text = strings.TrimSpace(sb.String())
	}
	return truncateRunes(text, maxRunes), true
}

func fetchWikiExtract(ctx context.Context, title string) (pageTitle, pageText string, found bool, err error) {
	params := url.Values{
		"action":      {"query"},
		"prop":        {"extracts"},
		"explaintext": {"1"},
		"redirects":   {"1"},
		"titles":      {title},
		"format":      {"json"},
	}
	var resp struct {
		Query struct {
			Pages map[string]struct {
				PageID  int    `json:"pageid"`
				Title   string `json:"title"`
				Extract string `json:"extract"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := wikiGetJSON(ctx, params, &resp); err != nil {
		return "", "", false, err
	}
	for id, p := range resp.Query.Pages {
		if id == "-1" || p.PageID == 0 || strings.TrimSpace(p.Extract) == "" {
			return "", "", false, nil
		}
		return p.Title, p.Extract, true, nil
	}
	return "", "", false, nil
}

// Wiki queries the official English Minecraft Wiki (minecraft.wiki) and local craft recipes.
func (tb *Toolbox) Wiki(ctx context.Context, args map[string]any) map[string]any {
	query := strings.TrimSpace(strArg(args, "query"))
	if query == "" {
		return map[string]any{"ok": false, "reason": "missing_query", "hint": "Provide an English Minecraft term, e.g. hopper, copper_ore, redstone_repeater, Commands/fill."}
	}
	section := strings.TrimSpace(strArg(args, "section"))

	cacheKey := strings.ToLower(query) + "|" + strings.ToLower(section)
	wikiMu.RLock()
	if ent, ok := wikiCache[cacheKey]; ok && time.Since(ent.at) < 30*time.Minute {
		wikiMu.RUnlock()
		return ent.result
	}
	wikiMu.RUnlock()

	// Match local survivalRecipes using normalized English item ID.
	var localRecipe map[string]any
	qNorm := strings.TrimPrefix(strings.ToLower(strings.ReplaceAll(query, " ", "_")), "minecraft:")
	for _, r := range survivalRecipes {
		if r.Output == qNorm {
			localRecipe = map[string]any{
				"output":      r.Output,
				"yield":       r.Yield,
				"needsTable":  r.NeedsTable,
				"ingredients": r.Ingredients,
			}
			break
		}
	}

	// Step 1: Try direct title/redirect lookup first (handles underscores like copper_ore -> Copper Ore).
	titleQuery := strings.TrimPrefix(query, "minecraft:")
	pageTitle, pageText, found, err := fetchWikiExtract(ctx, titleQuery)
	if err != nil {
		out := map[string]any{"ok": false, "reason": "wiki_error", "error": err.Error()}
		if localRecipe != nil {
			out["localCraftRecipe"] = localRecipe
		}
		return out
	}

	var related []string
	// Step 2: Fallback to OpenSearch (prefix/title search) if exact title missed.
	if !found {
		searchParams := url.Values{
			"action":    {"opensearch"},
			"search":    {strings.ReplaceAll(titleQuery, "_", " ")},
			"limit":     {"5"},
			"namespace": {"0"},
			"format":    {"json"},
		}
		var osResp []json.RawMessage
		if err := wikiGetJSON(ctx, searchParams, &osResp); err == nil && len(osResp) >= 2 {
			var titles []string
			_ = json.Unmarshal(osResp[1], &titles)
			if len(titles) > 0 {
				pageTitle, pageText, found, err = fetchWikiExtract(ctx, titles[0])
				if err != nil {
					out := map[string]any{"ok": false, "reason": "wiki_error", "error": err.Error()}
					if localRecipe != nil {
						out["localCraftRecipe"] = localRecipe
					}
					return out
				}
				if len(titles) > 1 {
					related = titles[1:]
				}
			}
		}
	}

	if !found {
		out := map[string]any{
			"ok":     false,
			"reason": "not_found",
			"query":  query,
			"hint":   "No matching English Minecraft Wiki page found. Try standard English item/block/command name (e.g. hopper, copper_ore, Commands/fill).",
		}
		if localRecipe != nil {
			out["localCraftRecipe"] = localRecipe
		}
		return out
	}

	sections := listWikiSections(pageText)
	summary, secOK := extractWikiSection(pageText, section, 1200)
	if !secOK {
		summary, _ = extractWikiSection(pageText, "", 600)
	}

	res := map[string]any{
		"ok":       true,
		"title":    pageTitle,
		"summary":  summary,
		"sections": sections,
	}
	if section != "" && !secOK {
		res["sectionNotFound"] = section
	}
	if len(related) > 0 {
		res["related"] = related
	}
	if localRecipe != nil {
		res["localCraftRecipe"] = localRecipe
	}

	wikiMu.Lock()
	if len(wikiCache) > 64 {
		wikiCache = map[string]wikiCacheEntry{}
	}
	wikiCache[cacheKey] = wikiCacheEntry{result: res, at: time.Now()}
	wikiMu.Unlock()

	return res
}
