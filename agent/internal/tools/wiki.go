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
	"unicode"
)

const (
	mcWikiZH = "https://zh.minecraft.wiki/api.php"
	mcWikiEN = "https://minecraft.wiki/api.php"
)

type wikiCacheEntry struct {
	result map[string]any
	at     time.Time
}

var (
	wikiMu    sync.RWMutex
	wikiCache = map[string]wikiCacheEntry{}
	wikiHTTP  = &http.Client{Timeout: 10 * time.Second}
)

func hasCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func wikiGetJSON(ctx context.Context, endpoint string, params url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"?"+params.Encode(), nil)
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

func extractWikiSection(fullText, sectionKW string, maxRunes int) string {
	text := strings.TrimSpace(fullText)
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
		if start >= 0 {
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
	}
	// Collapse excessive blank lines for compact token usage
	for strings.Contains(text, "\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n", "\n\n")
	}
	return truncateRunes(text, maxRunes)
}

// Wiki queries official Minecraft Wiki (zh.minecraft.wiki / minecraft.wiki) via MediaWiki JSON API.
func (tb *Toolbox) Wiki(ctx context.Context, args map[string]any) map[string]any {
	query := strings.TrimSpace(strArg(args, "query"))
	if query == "" {
		return map[string]any{"ok": false, "reason": "missing_query", "hint": "请提供要查询的 Minecraft 词条或关键词，如 漏斗 / copper_ore / hopper"}
	}
	section := strings.TrimSpace(strArg(args, "section"))
	lang := strings.ToLower(strings.TrimSpace(strArg(args, "lang")))
	endpoint := mcWikiEN
	if lang == "zh" || (lang == "" && hasCJK(query)) {
		endpoint = mcWikiZH
		lang = "zh"
	} else {
		lang = "en"
	}

	cacheKey := lang + "|" + strings.ToLower(query) + "|" + strings.ToLower(section)
	wikiMu.RLock()
	if ent, ok := wikiCache[cacheKey]; ok && time.Since(ent.at) < 30*time.Minute {
		wikiMu.RUnlock()
		return ent.result
	}
	wikiMu.RUnlock()

	// Check local crafting recipes first so the agent also knows exact local craft support.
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

	// Step 1: Search MediaWiki for the best matching article title
	searchParams := url.Values{
		"action":   {"query"},
		"list":     {"search"},
		"srsearch": {query},
		"srlimit":  {"4"},
		"format":   {"json"},
	}
	var searchResp struct {
		Query struct {
			Search []struct {
				Title string `json:"title"`
			} `json:"search"`
		} `json:"query"`
	}
	if err := wikiGetJSON(ctx, endpoint, searchParams, &searchResp); err != nil {
		out := map[string]any{"ok": false, "reason": "wiki_error", "error": err.Error()}
		if localRecipe != nil {
			out["localCraftRecipe"] = localRecipe
		}
		return out
	}
	if len(searchResp.Query.Search) == 0 {
		out := map[string]any{"ok": false, "reason": "not_found", "query": query, "lang": lang, "hint": "未找到该词条，可换中文或英文标准名再查。"}
		if localRecipe != nil {
			out["localCraftRecipe"] = localRecipe
		}
		return out
	}

	bestTitle := searchResp.Query.Search[0].Title
	otherTitles := make([]string, 0, len(searchResp.Query.Search)-1)
	for _, s := range searchResp.Query.Search[1:] {
		otherTitles = append(otherTitles, s.Title)
	}

	// Step 2: Fetch clean plain-text extract (bounded to keep token cost low)
	exChars := "1800"
	if section != "" {
		exChars = "5000"
	}
	extractParams := url.Values{
		"action":      {"query"},
		"prop":        {"extracts"},
		"explaintext": {"1"},
		"exchars":     {exChars},
		"redirects":   {"1"},
		"titles":      {bestTitle},
		"format":      {"json"},
	}
	var extractResp struct {
		Query struct {
			Pages map[string]struct {
				Title   string `json:"title"`
				Extract string `json:"extract"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := wikiGetJSON(ctx, endpoint, extractParams, &extractResp); err != nil {
		return map[string]any{"ok": false, "reason": "wiki_error", "title": bestTitle, "error": err.Error()}
	}

	var pageTitle, pageText string
	for _, p := range extractResp.Query.Pages {
		pageTitle = p.Title
		pageText = p.Extract
		break
	}
	summary := extractWikiSection(pageText, section, 1200)

	res := map[string]any{
		"ok":      true,
		"lang":    lang,
		"title":   pageTitle,
		"summary": summary,
	}
	if len(otherTitles) > 0 {
		res["related"] = otherTitles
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
