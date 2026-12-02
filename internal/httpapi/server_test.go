package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/ridloabelian/shamela-engine/internal/httpapi"
	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/testutil"
)

func TestHTTPAPIEndpoints(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	h := httpapi.NewHandler(httpapi.Options{
		Store:    st,
		Searcher: &hybrid.Searcher{Store: st},
		Version:  "v0.1.0-test",
	})

	doGet := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	t.Run("health", func(t *testing.T) {
		rr := doGet("/health")
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /health = %d: %s", rr.Code, rr.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if payload["status"] != "ok" {
			t.Fatalf("unexpected health: %v", payload)
		}
	})

	t.Run("openapi.json valid JSON", func(t *testing.T) {
		rr := doGet("/openapi.json")
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /openapi.json = %d", rr.Code)
		}
		var spec map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &spec); err != nil {
			t.Fatal(err)
		}
		if spec["openapi"] != "3.1.0" {
			t.Fatalf("unexpected openapi version: %v", spec["openapi"])
		}
	})

	t.Run("search with Arabic query and scholarly filters", func(t *testing.T) {
		rr := doGet("/v1/search?q=" + url.QueryEscape("الطهارة") + "&madhhab=shafii&death_ah_min=150&death_ah_max=600")
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /v1/search = %d: %s", rr.Code, rr.Body.String())
		}
		var resp hybrid.HybridResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Count == 0 {
			t.Fatal("expected >0 hits")
		}
		for _, hit := range resp.Hits {
			if !strings.HasPrefix(hit.CanonicalURI, "shamela:") {
				t.Fatalf("missing canonical URI: %+v", hit)
			}
		}
	})

	t.Run("search missing q returns 400", func(t *testing.T) {
		if rr := doGet("/v1/search"); rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rr.Code)
		}
	})

	t.Run("books, book meta, page context, range, authors, categories, cite", func(t *testing.T) {
		for _, path := range []string{
			"/v1/books?century_ah=4",
			"/v1/books/4241?toc=true",
			"/v1/books/1446/pages/143?vol=2&context=1",
			"/v1/books/1446/pages?vol=2&start=142&end=144",
			"/v1/authors?death_ah_min=200&death_ah_max=450",
			"/v1/categories",
			"/v1/cite/1446/143?vol=2&style=academic",
			"/v1/cite?uri=" + url.QueryEscape("quran:2:255"),
		} {
			rr := doGet(path)
			if rr.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", path, rr.Code, rr.Body.String())
			}
		}
		if rr := doGet("/v1/books/999999/pages/1"); rr.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for missing book, got %d", rr.Code)
		}
	})

	t.Run("metrics exposes prometheus counters and histograms", func(t *testing.T) {
		rr := doGet("/metrics")
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /metrics = %d", rr.Code)
		}
		body := rr.Body.String()
		for _, want := range []string{
			"shamela_http_requests_total",
			"shamela_http_request_duration_seconds_bucket",
			"shamela_search_queries_total",
			"shamela_search_duration_seconds_bucket",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("/metrics missing %q:\n%s", want, body)
			}
		}
	})
}
