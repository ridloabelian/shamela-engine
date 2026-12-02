package mcpserver_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/mcpserver"
	"github.com/ridloabelian/shamela-engine/internal/testutil"
)

var (
	shamelaURIRe = regexp.MustCompile(`^shamela:\d+:\d+:\d+$`)
	quranURIRe   = regexp.MustCompile(`^quran:\d+:\d+$`)
)

func callJSONTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("CallTool(%s) returned error result: %+v", name, res.Content)
	}
	if len(res.Content) == 0 {
		t.Fatalf("CallTool(%s) returned empty content", name)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s) expected TextContent, got %T", name, res.Content[0])
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("CallTool(%s) invalid JSON %q: %v", name, tc.Text, err)
	}
	return out
}

func TestMCPAll10ToolsEndToEnd(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	srv := mcpserver.NewServer(mcpserver.Dependencies{
		Store:    st,
		Searcher: &hybrid.Searcher{Store: st},
		Version:  "v0.1.0-test",
	})

	ctx := context.Background()
	t1, t2 := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, t1, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	listRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	expectedTools := []string{
		"search_pages",
		"search_books",
		"search_authors",
		"get_page",
		"get_pages_range",
		"get_book_meta",
		"list_categories",
		"books_by_period",
		"format_citation",
		"engine_health",
	}
	gotNames := make(map[string]bool)
	for _, tool := range listRes.Tools {
		gotNames[tool.Name] = true
	}
	for _, want := range expectedTools {
		if !gotNames[want] {
			t.Fatalf("missing expected MCP tool %q in %v", want, gotNames)
		}
	}

	// 1. search_pages
	sp := callJSONTool(t, cs, "search_pages", map[string]any{
		"query":   "الطهارة",
		"madhhab": "shafii",
	})
	hits := sp["hits"].([]any)
	if len(hits) == 0 {
		t.Fatal("search_pages returned 0 hits")
	}
	firstHit := hits[0].(map[string]any)
	if !shamelaURIRe.MatchString(firstHit["canonical_uri"].(string)) {
		t.Fatalf("bad canonical_uri: %v", firstHit["canonical_uri"])
	}

	// 2. search_books
	sb := callJSONTool(t, cs, "search_books", map[string]any{"madhhab": "hanafi"})
	if int(sb["count"].(float64)) == 0 {
		t.Fatal("search_books hanafi returned 0")
	}

	// 3. search_authors
	sa := callJSONTool(t, cs, "search_authors", map[string]any{"death_ah_min": 150, "death_ah_max": 450})
	if int(sa["count"].(float64)) == 0 {
		t.Fatal("search_authors returned 0")
	}

	// 4. get_page (with explicit context=0 vs default context=1)
	gp0 := callJSONTool(t, cs, "get_page", map[string]any{"book_id": 4241, "page": 3, "context": 0})
	if len(gp0["prev_pages"].([]any)) != 0 || len(gp0["next_pages"].([]any)) != 0 {
		t.Fatalf("expected 0 context pages when context=0, got %+v", gp0)
	}
	gp := callJSONTool(t, cs, "get_page", map[string]any{"book_id": 1446, "vol": 2, "page": 143})
	if gp["canonical_uri"] != "shamela:1446:2:143" {
		t.Fatalf("get_page URI = %v", gp["canonical_uri"])
	}

	// 5. get_pages_range
	gpr := callJSONTool(t, cs, "get_pages_range", map[string]any{"book_id": 1446, "vol": 2, "start_page": 142, "end_page": 144})
	if int(gpr["count"].(float64)) != 3 {
		t.Fatalf("get_pages_range count = %v, want 3", gpr["count"])
	}

	// 6. get_book_meta
	gbm := callJSONTool(t, cs, "get_book_meta", map[string]any{"book_id": 4241})
	bookMeta := gbm["book"].(map[string]any)
	if bookMeta["canonical_uri"] != "shamela:4241:1:1" {
		t.Fatalf("get_book_meta URI = %v", bookMeta["canonical_uri"])
	}

	// 7. list_categories
	lc := callJSONTool(t, cs, "list_categories", map[string]any{})
	if int(lc["count"].(float64)) < 4 {
		t.Fatalf("list_categories count = %v", lc["count"])
	}

	// 8. books_by_period
	bp := callJSONTool(t, cs, "books_by_period", map[string]any{"century_ah": 4})
	if int(bp["count"].(float64)) != 2 {
		t.Fatalf("books_by_period 4th century = %v, want 2", bp["count"])
	}

	// 9. format_citation (both shamela and quran)
	fc1 := callJSONTool(t, cs, "format_citation", map[string]any{"uri": "shamela:1446:2:143", "style": "arabic"})
	if fc1["canonical_uri"] != "shamela:1446:2:143" {
		t.Fatalf("format_citation shamela URI = %v", fc1["canonical_uri"])
	}
	fc2 := callJSONTool(t, cs, "format_citation", map[string]any{"surah": 2, "ayah": 255, "style": "academic"})
	if !quranURIRe.MatchString(fc2["canonical_uri"].(string)) {
		t.Fatalf("format_citation quran URI = %v", fc2["canonical_uri"])
	}

	// 10. engine_health
	eh := callJSONTool(t, cs, "engine_health", map[string]any{})
	if eh["status"] != "ok" || eh["fts5_ready"] != true {
		t.Fatalf("engine_health = %+v", eh)
	}
}

func TestMCPStreamableHTTPHandler(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	srv := mcpserver.NewServer(mcpserver.Dependencies{Store: st, Version: "v0.1.0-test"})
	h := mcpserver.NewHTTPHandler(srv, "/mcp")
	ts := httptest.NewServer(h)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		t.Fatal("/mcp route missing")
	}
}
