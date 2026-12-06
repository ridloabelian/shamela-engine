package hybrid_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/store"
	"github.com/ridloabelian/shamela-engine/internal/testutil"
)

func TestFuseRRF(t *testing.T) {
	bm25 := []hybrid.RankedDoc{
		{PointID: "p1", CanonicalURI: "shamela:4241:1:3", BookID: 4241, Vol: 1, Page: 3, Score: 3.1},
		{PointID: "p2", CanonicalURI: "shamela:8220:1:11", BookID: 8220, Vol: 1, Page: 11, Score: 2.0},
		{PointID: "p-nan", CanonicalURI: "shamela:99:1:1", Score: math.NaN()},
	}
	dense := []hybrid.RankedDoc{
		{PointID: "p2", CanonicalURI: "shamela:8220:1:11", BookID: 8220, Vol: 1, Page: 11, Score: 0.91},
		{PointID: "p3", CanonicalURI: "shamela:1446:2:143", BookID: 1446, Vol: 2, Page: 143, Score: 0.88},
		{PointID: "p1", CanonicalURI: "shamela:4241:1:3", BookID: 4241, Vol: 1, Page: 3, Score: 0.72},
	}

	fused := hybrid.FuseRRF(bm25, dense, 60, 10)
	if len(fused) != 3 {
		t.Fatalf("got %d fused hits (NaN should be dropped), want 3", len(fused))
	}
	// p1 has rank 1 + rank 3: 1/61 + 1/63
	// p2 has rank 2 + rank 1: 1/62 + 1/61 -> identical to 1/61 + 1/62 > p1
	if fused[0].PointID != "p2" {
		t.Fatalf("expected p2 ranked first, got %+v", fused[0])
	}
	if fused[0].BM25Rank != 2 || fused[0].DenseRank != 1 {
		t.Fatalf("unexpected ranks: %+v", fused[0])
	}
	if fused[1].PointID != "p1" || fused[2].PointID != "p3" {
		t.Fatalf("unexpected ordering: %+v", fused)
	}
}

func TestLocalInt8RoundTripAndHybridSearcher(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	ctx := context.Background()

	// Verify pure-BM25 mode works cleanly with nil backend.
	pure := &hybrid.Searcher{Store: st}
	resp, err := pure.Search(ctx, store.SearchRequest{Query: "الطهارة"})
	if err != nil {
		t.Fatalf("pure Search: %v", err)
	}
	if resp.HybridUsed || resp.Count == 0 {
		t.Fatalf("unexpected pure response: %+v", resp)
	}

	// Build a compact local int8 .svec index.
	svecPath := filepath.Join(t.TempDir(), "test.svec")
	err = hybrid.WriteSVEC(svecPath, 4, []hybrid.SVECRecord{
		{
			PointID:      "pid-shafii-3",
			CanonicalURI: "shamela:4241:1:3",
			BookID:       4241,
			Vol:          1,
			Page:         3,
			DeathAH:      593,
			Title:        "متن أبي شجاع",
			Author:       "أبو شجاع",
			Vector:       []float32{0.9, 0.1, 0.0, 0.0},
		},
		{
			PointID:      "pid-umm-143",
			CanonicalURI: "shamela:1446:2:143",
			BookID:       1446,
			Vol:          2,
			Page:         143,
			DeathAH:      204,
			Title:        "الأم للشافعي",
			Author:       "الشافعي",
			Vector:       []float32{0.0, 0.9, 0.1, 0.0},
		},
		{
			PointID:      "pid-sentinel-1",
			CanonicalURI: "shamela:1009:1:1",
			BookID:       1009,
			Vol:          1,
			Page:         1,
			DeathAH:      99999,
			Vector:       []float32{0.95, 0.0, 0.0, 0.0},
		},
	})
	if err != nil {
		t.Fatalf("WriteSVEC: %v", err)
	}

	backend, err := hybrid.OpenLocalInt8(svecPath)
	if err != nil {
		t.Fatalf("OpenLocalInt8: %v", err)
	}

	// Filter by DeathAH should exclude 99999 sentinel.
	vhits, err := backend.SearchVector(ctx, []float32{1, 0, 0, 0}, hybrid.VectorFilter{DeathAHMin: 100, DeathAHMax: 600}, 10)
	if err != nil {
		t.Fatalf("SearchVector: %v", err)
	}
	if len(vhits) != 2 || vhits[0].CanonicalURI != "shamela:4241:1:3" {
		t.Fatalf("unexpected vector hits: %+v", vhits)
	}

	// Test HTTP embedder + Hybrid Searcher together.
	embSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([][]float32{{0.95, 0.1, 0, 0}})
	}))
	defer embSrv.Close()

	searcher := &hybrid.Searcher{
		Store:    st,
		Backend:  backend,
		Embedder: hybrid.NewHTTPEmbedder(embSrv.URL+"/embed", "intfloat/multilingual-e5-base", "", true),
		Config:   hybrid.Config{Enabled: true, RRFK: 60, CandidateLimit: 50},
	}

	hResp, err := searcher.Search(ctx, store.SearchRequest{Query: "الطهارة", Limit: 10})
	if err != nil {
		t.Fatalf("hybrid Search: %v", err)
	}
	if !hResp.HybridUsed || hResp.Count == 0 {
		t.Fatalf("unexpected hybrid response: %+v", hResp)
	}

	// Regression tests for hybrid filter/scope parity:
	// (a) IncludeQuran=false hides dense quran hits even if indexed in .svec
	qSvecPath := filepath.Join(t.TempDir(), "with_quran.svec")
	if err := hybrid.WriteSVEC(qSvecPath, 4, []hybrid.SVECRecord{
		{
			PointID:      "pid-quran-kursi",
			CanonicalURI: "quran:2:255",
			BookID:       0,
			Vol:          2,
			Page:         255,
			Title:        "البقرة",
			Vector:       []float32{0.99, 0.0, 0.0, 0.0},
		},
		{
			PointID:      "pid-shafii-3",
			CanonicalURI: "shamela:4241:1:3",
			BookID:       4241,
			Vol:          1,
			Page:         3,
			DeathAH:      593,
			Title:        "متن أبي شجاع",
			Vector:       []float32{0.85, 0.1, 0.0, 0.0},
		},
		{
			PointID:      "pid-umm-143",
			CanonicalURI: "shamela:1446:2:143",
			BookID:       1446,
			Vol:          2,
			Page:         143,
			DeathAH:      204,
			Title:        "الأم للشافعي",
			Vector:       []float32{0.82, 0.1, 0.0, 0.0},
		},
		{
			PointID:      "pid-quduri-13",
			CanonicalURI: "shamela:8220:1:13",
			BookID:       8220,
			Vol:          1,
			Page:         13,
			DeathAH:      428,
			Title:        "مختصر القدوري",
			Vector:       []float32{0.80, 0.1, 0.0, 0.0},
		},
	}); err != nil {
		t.Fatalf("WriteSVEC with quran: %v", err)
	}
	qBackend, err := hybrid.OpenLocalInt8(qSvecPath)
	if err != nil {
		t.Fatal(err)
	}
	qSearcher := &hybrid.Searcher{
		Store:    st,
		Backend:  qBackend,
		Embedder: hybrid.NewHTTPEmbedder(embSrv.URL+"/embed", "intfloat/multilingual-e5-base", "", true),
		Config:   hybrid.Config{Enabled: true, RRFK: 60, CandidateLimit: 50},
	}

	noQuranResp, err := qSearcher.Search(ctx, store.SearchRequest{Query: "الطهارة", IncludeQuran: false, Limit: 20})
	if err != nil {
		t.Fatalf("hybrid without quran err: %v", err)
	}
	for _, h := range noQuranResp.Hits {
		if h.Kind == "quran" {
			t.Fatalf("dense quran hit leaked when IncludeQuran=false: %+v", h)
		}
	}

	// (b) shamela_id alias (1655 -> 1446) resolves cleanly for dense vector filtering
	aliasResp, err := qSearcher.Search(ctx, store.SearchRequest{Query: "الله", BookID: 1655, Limit: 10})
	if err != nil {
		t.Fatalf("hybrid shamela_id alias err: %v", err)
	}
	if aliasResp.Count == 0 {
		t.Fatal("expected hits for shamela_id 1655 -> 1446")
	}
	for _, h := range aliasResp.Hits {
		if h.BookID != 1446 {
			t.Fatalf("expected resolved book_id 1446, got %+v", h)
		}
	}

	// (c) scholarly metadata filter (madhhab=hanafi) rejects dense-only shafii/maliki hits
	hanafiResp, err := qSearcher.Search(ctx, store.SearchRequest{Query: "الماء", Madhhab: "hanafi", Limit: 10})
	if err != nil {
		t.Fatalf("hybrid madhhab filter err: %v", err)
	}
	if hanafiResp.Count == 0 {
		t.Fatal("expected hanafi hit")
	}
	for _, h := range hanafiResp.Hits {
		if h.BookID != 8220 {
			t.Fatalf("non-hanafi book leaked into hybrid results: %+v", h)
		}
	}
}

func TestQdrantBackendHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/collections/shamela/points/search" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"result": []map[string]any{
				{
					"id":    "00000069-67ea-665c-70e1-4250b0140317",
					"score": 0.87,
					"payload": map[string]any{
						"book_id":    1446,
						"title":      "الأم للشافعي",
						"author":     "الشافعي",
						"death_year": 204,
						"page":       "V02P143",
						"text":       "يؤمن بالله",
					},
				},
			},
		})
	}))
	defer srv.Close()

	qb := hybrid.NewQdrantBackend(srv.URL, "shamela", "test-key")
	hits, err := qb.SearchVector(context.Background(), []float32{0.1, 0.2}, hybrid.VectorFilter{BookID: 1446, DeathAHMin: 150, DeathAHMax: 300}, 10)
	if err != nil {
		t.Fatalf("Qdrant SearchVector: %v", err)
	}
	if len(hits) != 1 || hits[0].CanonicalURI != "shamela:1446:2:143" {
		t.Fatalf("unexpected qdrant hits: %+v", hits)
	}
}

func TestHybridDenseHydrationAndFilterPushdown(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewNativeTestStore(t)

	// Write a vector index where 1446:2:143 is dense-only (missing snippet/category/madhhab/shamela_id).
	svecPath := filepath.Join(t.TempDir(), "hydrate.svec")
	err := hybrid.WriteSVEC(svecPath, 4, []hybrid.SVECRecord{
		{
			PointID:      "pid-umm-143",
			CanonicalURI: "shamela:1446:2:143",
			BookID:       1446,
			Vol:          2,
			Page:         143,
			DeathAH:      204,
			Vector:       []float32{0.99, 0.1, 0, 0},
		},
		{
			PointID:      "pid-quduri-11",
			CanonicalURI: "shamela:8220:1:11",
			BookID:       8220,
			Vol:          1,
			Page:         11,
			DeathAH:      428,
			Vector:       []float32{0.80, 0.1, 0, 0},
		},
	})
	if err != nil {
		t.Fatalf("WriteSVEC: %v", err)
	}
	backend, err := hybrid.OpenLocalInt8(svecPath)
	if err != nil {
		t.Fatalf("OpenLocalInt8: %v", err)
	}

	// Verify AllowedBookIDs pushdown on LocalInt8Backend.
	pushedHits, err := backend.SearchVector(ctx, []float32{1, 0, 0, 0}, hybrid.VectorFilter{
		AllowedBookIDs: map[int]bool{1446: true},
	}, 10)
	if err != nil {
		t.Fatalf("SearchVector AllowedBookIDs: %v", err)
	}
	if len(pushedHits) != 1 || pushedHits[0].BookID != 1446 {
		t.Fatalf("expected only book 1446 from AllowedBookIDs pushdown, got %+v", pushedHits)
	}

	// Search for "الماء الدائم" which only matches 8220 in BM25, so 1446:2:143 comes strictly from dense retrieval.
	embSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([][]float32{{0.99, 0.1, 0, 0}})
	}))
	defer embSrv.Close()

	searcher := &hybrid.Searcher{
		Store:    st,
		Backend:  backend,
		Embedder: hybrid.NewHTTPEmbedder(embSrv.URL+"/embed", "intfloat/multilingual-e5-base", "", true),
		Config:   hybrid.Config{Enabled: true, RRFK: 60, CandidateLimit: 50},
	}

	resp, err := searcher.Search(ctx, store.SearchRequest{Query: `"الماء الدائم"`, Limit: 10})
	if err != nil {
		t.Fatalf("Searcher.Search: %v", err)
	}
	var denseOnly *hybrid.FusedHit
	for i := range resp.Hits {
		if resp.Hits[i].CanonicalURI == "shamela:1446:2:143" {
			denseOnly = &resp.Hits[i]
			break
		}
	}
	if denseOnly == nil {
		t.Fatalf("expected dense-only hit shamela:1446:2:143 in %+v", resp.Hits)
	}
	if denseOnly.BM25Rank != 0 || denseOnly.DenseRank == 0 {
		t.Fatalf("expected dense-only rank metadata, got %+v", denseOnly)
	}
	if denseOnly.Snippet == "" || denseOnly.Title == "" || denseOnly.Category == "" || denseOnly.Madhhab != "shafii" || denseOnly.ShamelaID != 1655 || denseOnly.AuthorID == 0 {
		t.Fatalf("dense-only hit not fully hydrated: %+v", denseOnly)
	}
}

func TestQdrantAllowedBookIDsPushdown(t *testing.T) {
	var gotPayload map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &gotPayload)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "result": []any{}})
	}))
	defer srv.Close()

	qb := hybrid.NewQdrantBackend(srv.URL, "shamela", "")
	_, err := qb.SearchVector(context.Background(), []float32{0.5, 0.5}, hybrid.VectorFilter{
		AllowedBookIDs: map[int]bool{8220: true, 1446: true},
	}, 10)
	if err != nil {
		t.Fatalf("Qdrant SearchVector: %v", err)
	}
	filterObj, _ := gotPayload["filter"].(map[string]any)
	mustList, _ := filterObj["must"].([]any)
	if len(mustList) != 1 {
		t.Fatalf("expected 1 must filter, got %+v", gotPayload)
	}
	cond := mustList[0].(map[string]any)
	if cond["key"] != "book_id" {
		t.Fatalf("unexpected filter key: %+v", cond)
	}
	matchObj := cond["match"].(map[string]any)
	anyRaw := matchObj["any"].([]any)
	gotIDs := []int{int(anyRaw[0].(float64)), int(anyRaw[1].(float64))}
	if !reflect.DeepEqual(gotIDs, []int{1446, 8220}) {
		t.Fatalf("expected sorted [1446, 8220], got %+v", gotIDs)
	}
}

func TestOpenLocalInt8RejectsCorruptCount(t *testing.T) {
	corruptPath := filepath.Join(t.TempDir(), "corrupt.svec")
	f, err := os.Create(corruptPath)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("SVEC")
	_ = binary.Write(f, binary.LittleEndian, uint32(1))
	_ = binary.Write(f, binary.LittleEndian, uint32(768))
	_ = binary.Write(f, binary.LittleEndian, uint64(10_000_000))
	_ = f.Close()

	_, err = hybrid.OpenLocalInt8(corruptPath)
	if err == nil || !strings.Contains(err.Error(), "invalid svec record count") {
		t.Fatalf("expected invalid svec record count error, got %v", err)
	}
}

func BenchmarkFuseRRF(b *testing.B) {
	bm25 := make([]hybrid.RankedDoc, 150)
	dense := make([]hybrid.RankedDoc, 150)
	for i := range 150 {
		bm25[i] = hybrid.RankedDoc{PointID: string(rune('a'+i%26)) + string(rune('0'+i)), CanonicalURI: "shamela:1:1:" + string(rune('1'+i)), Score: float64(150 - i)}
		dense[i] = hybrid.RankedDoc{PointID: string(rune('a'+(149-i)%26)) + string(rune('0'+(149-i))), CanonicalURI: "shamela:1:1:" + string(rune('1'+(149-i))), Score: float64(150 - i)}
	}
	b.ResetTimer()
	for b.Loop() {
		_ = hybrid.FuseRRF(bm25, dense, 60, 20)
	}
}

func BenchmarkLocalInt8Search(b *testing.B) {
	const numVecs = 2000
	const dim = 768
	recs := make([]hybrid.SVECRecord, numVecs)
	for i := range numVecs {
		vec := make([]float32, dim)
		for j := range dim {
			vec[j] = float32(((i*31 + j*17) % 100) - 50)
		}
		recs[i] = hybrid.SVECRecord{
			PointID:      "pid-" + strconv.Itoa(i),
			CanonicalURI: "shamela:1446:1:" + strconv.Itoa(i+1),
			BookID:       1446,
			Vol:          1,
			Page:         int32(i + 1),
			DeathAH:      204,
			Vector:       vec,
		}
	}
	svecPath := filepath.Join(b.TempDir(), "bench.svec")
	if err := hybrid.WriteSVEC(svecPath, dim, recs); err != nil {
		b.Fatal(err)
	}
	backend, err := hybrid.OpenLocalInt8(svecPath)
	if err != nil {
		b.Fatal(err)
	}
	q := make([]float32, dim)
	for j := range dim {
		q[j] = float32((j % 19) - 9)
	}
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if _, err := backend.SearchVector(ctx, q, hybrid.VectorFilter{}, 20); err != nil {
			b.Fatal(err)
		}
	}
}
