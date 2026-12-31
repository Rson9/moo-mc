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
	"unicode/utf8"
)

const (
	mcWikiAPI     = "https://minecraft.wiki/api.php"
	wikiPageRunes = 4000
)

type wikiArticleCache struct {
	title   string
	text    string
	related []string
	found   bool
	at      time.Time
}

var (
	wikiMu    sync.RWMutex
	wikiCache = map[string]wikiArticleCache{}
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

func extractWikiSectionText(fullText, sectionKW string) (string, bool) {
	text := stripEmptyHeadings(fullText)
	if sectionKW == "" {
		return text, true
	}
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
	return strings.TrimSpace(sb.String()), true
}

// paginateWikiText splits text into pages of at most maxRunes runes, preferring newline boundaries.
func paginateWikiText(text string, maxRunes int) []string {
	text = strings.TrimSpace(text)
	if text == "" || maxRunes <= 0 {
		return []string{text}
	}
	if utf8.RuneCountInString(text) <= maxRunes {
		return []string{text}
	}
	lines := strings.Split(text, "\n")
	var pages []string
	var cur strings.Builder
	curRunes := 0
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			pages = append(pages, s)
		}
		cur.Reset()
		curRunes = 0
	}
	for _, line := range lines {
		lr := utf8.RuneCountInString(line)
		// If a single line exceeds maxRunes, split it on rune boundaries.
		if lr > maxRunes {
			flush()
			rs := []rune(line)
			for i := 0; i < len(rs); i += maxRunes {
				end := i + maxRunes
				if end > len(rs) {
					end = len(rs)
				}
				pages = append(pages, strings.TrimSpace(string(rs[i:end])))
			}
			continue
		}
		add := lr
		if curRunes > 0 {
			add++ // newline
		}
		if curRunes > 0 && curRunes+add > maxRunes {
			flush()
		}
		if curRunes > 0 {
			cur.WriteByte('\n')
			curRunes++
		}
		cur.WriteString(line)
		curRunes += lr
	}
	flush()
	if len(pages) == 0 {
		return []string{""}
	}
	return pages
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

func getWikiArticle(ctx context.Context, query string) (wikiArticleCache, error) {
	key := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(query), "minecraft:"))
	wikiMu.RLock()
	if ent, ok := wikiCache[key]; ok && time.Since(ent.at) < 30*time.Minute {
		wikiMu.RUnlock()
		return ent, nil
	}
	wikiMu.RUnlock()

	titleQuery := strings.TrimPrefix(query, "minecraft:")
	pageTitle, pageText, found, err := fetchWikiExtract(ctx, titleQuery)
	if err != nil {
		return wikiArticleCache{}, err
	}
	var related []string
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
					return wikiArticleCache{}, err
				}
				if len(titles) > 1 {
					related = titles[1:]
				}
			}
		}
	}

	ent := wikiArticleCache{
		title:   pageTitle,
		text:    pageText,
		related: related,
		found:   found,
		at:      time.Now(),
	}
	wikiMu.Lock()
	if len(wikiCache) > 64 {
		wikiCache = map[string]wikiArticleCache{}
	}
	wikiCache[key] = ent
	wikiMu.Unlock()
	return ent, nil
}

// Wiki queries the official English Minecraft Wiki (minecraft.wiki) with pagination and local craft recipes.
func (tb *Toolbox) Wiki(ctx context.Context, args map[string]any) map[string]any {
	query := strings.TrimSpace(strArg(args, "query"))
	if query == "" {
		return map[string]any{"ok": false, "reason": "missing_query", "hint": "Provide an English Minecraft term, e.g. hopper, copper_ore, redstone_repeater, Commands/fill."}
	}
	section := strings.TrimSpace(strArg(args, "section"))
	page := int(numArg(args, "page", 1))
	if page < 1 {
		page = 1
	}

	// Match local survivalRecipes using the shared keyword/family lookup (synthesis recipes preferred over dye variants).
	var localRecipe map[string]any
	qNorm := strings.TrimPrefix(strings.ToLower(strings.ReplaceAll(query, " ", "_")), "minecraft:")
	if cs := findMatchingRecipes(qNorm); len(cs) > 0 {
		r := cs[0]
		localRecipe = map[string]any{
			"output":      r.Output,
			"yield":       r.Yield,
			"needsTable":  r.NeedsTable,
			"ingredients": r.Ingredients,
		}
	}

	art, err := getWikiArticle(ctx, query)
	if err != nil {
		out := map[string]any{"ok": false, "reason": "wiki_error", "error": err.Error()}
		if localRecipe != nil {
			out["localCraftRecipe"] = localRecipe
		}
		return out
	}
	if !art.found {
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

	sections := listWikiSections(art.text)
	content, secOK := extractWikiSectionText(art.text, section)
	if !secOK {
		content, _ = extractWikiSectionText(art.text, "")
	}
	pages := paginateWikiText(content, wikiPageRunes)
	totalPages := len(pages)
	if page > totalPages {
		page = totalPages
	}

	res := map[string]any{
		"ok":         true,
		"title":      art.title,
		"page":       page,
		"totalPages": totalPages,
		"hasMore":    page < totalPages,
		"summary":    pages[page-1],
		"sections":   sections,
	}
	if section != "" && !secOK {
		res["sectionNotFound"] = section
	}
	if len(art.related) > 0 {
		res["related"] = art.related
	}
	if localRecipe != nil {
		res["localCraftRecipe"] = localRecipe
	}
	return res
}
