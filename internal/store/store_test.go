package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/ridloabelian/shamela-engine/internal/store"
	"github.com/ridloabelian/shamela-engine/internal/testutil"
)

func TestNativeStoreSearchAndFilters(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	ctx := context.Background()

	t.Run("health check", func(t *testing.T) {
		h, err := st.Health(ctx)
		if err != nil {
			t.Fatalf("Health: %v", err)
		}
		if h.SchemaMode != store.SchemaNative || !h.FTS5Ready {
			t.Fatalf("unexpected health: %+v", h)
		}
		if h.Books != 6 || h.QuranCount != 8 || h.Pages < 20 {
			t.Fatalf("unexpected counts: %+v", h)
		}
	})

	t.Run("search with stem recall and canonical URI", func(t *testing.T) {
		resp, err := st.SearchPages(ctx, store.SearchRequest{Query: "الطهارة الماء"})
		if err != nil {
			t.Fatalf("SearchPages: %v", err)
		}
		if resp.Count == 0 {
			t.Fatal("expected >0 hits")
		}
		for _, h := range resp.Hits {
			if !strings.HasPrefix(h.CanonicalURI, "shamela:") {
				t.Fatalf("missing canonical_uri: %+v", h)
			}
			if h.BM25Score <= 0 {
				t.Fatalf("expected positive BM25Score, got %f", h.BM25Score)
			}
		}
	})

	t.Run("exact phrase and boolean filters", func(t *testing.T) {
		resp, err := st.SearchPages(ctx, store.SearchRequest{
			Query:   `"الماء الدائم"`,
			Madhhab: "hanafi",
		})
		if err != nil {
			t.Fatalf("SearchPages hanafi phrase: %v", err)
		}
		if resp.Count == 0 {
			t.Fatal("expected hit in Hanafi al-Quduri")
		}
		for _, h := range resp.Hits {
			if h.BookID != 8220 || h.Madhhab != "hanafi" {
				t.Fatalf("unexpected book/madhhab in filtered search: %+v", h)
			}
		}
	})

	t.Run("death_ah range excludes 99999 sentinel and out-of-range scholars", func(t *testing.T) {
		resp, err := st.SearchPages(ctx, store.SearchRequest{
			Query:      "الله",
			DeathAHMin: 150,
			DeathAHMax: 400,
			Limit:      50,
		})
		if err != nil {
			t.Fatalf("SearchPages period filter: %v", err)
		}
		if resp.Count == 0 {
			t.Fatal("expected hits between 150 and 400 AH")
		}
		for _, h := range resp.Hits {
			if h.DeathAH < 150 || h.DeathAH > 400 || h.BookID == 1009 || h.BookID == 4241 || h.BookID == 8220 {
				t.Fatalf("period filter leaked book %d (death=%d)", h.BookID, h.DeathAH)
			}
		}
	})

	t.Run("include_quran returns quran canonical URI", func(t *testing.T) {
		resp, err := st.SearchPages(ctx, store.SearchRequest{
			Query:        "الكرسي",
			IncludeQuran: true,
		})
		if err != nil {
			t.Fatalf("SearchPages quran: %v", err)
		}
		foundQuran := false
		for _, h := range resp.Hits {
			if h.CanonicalURI == "quran:2:255" && h.Kind == "quran" {
				foundQuran = true
			}
		}
		if !foundQuran {
			t.Fatalf("expected quran:2:255 hit, got: %+v", resp.Hits)
		}
	})

	t.Run("include_quran with metadata filter preserves limit and offset pagination", func(t *testing.T) {
		p0, err := st.SearchPages(ctx, store.SearchRequest{
			Query:        "الماء",
			Madhhab:      "shafii",
			IncludeQuran: true,
			Limit:        1,
			Offset:       0,
		})
		if err != nil {
			t.Fatalf("page 0 err: %v", err)
		}
		p1, err := st.SearchPages(ctx, store.SearchRequest{
			Query:        "الماء",
			Madhhab:      "shafii",
			IncludeQuran: true,
			Limit:        1,
			Offset:       1,
		})
		if err != nil {
			t.Fatalf("page 1 err: %v", err)
		}
		if p0.Count != 1 || p1.Count != 1 {
			t.Fatalf("expected 1 hit per page, got p0=%d p1=%d", p0.Count, p1.Count)
		}
		if p0.Hits[0].CanonicalURI == p1.Hits[0].CanonicalURI {
			t.Fatalf("offset=1 returned same hit as offset=0: %s", p1.Hits[0].CanonicalURI)
		}
	})

	t.Run("books by period excludes 99999 sentinel", func(t *testing.T) {
		books, err := st.BooksByPeriod(ctx, 0, 0, 4, 20, 0) // 4th century AH: 301..400
		if err != nil {
			t.Fatalf("BooksByPeriod: %v", err)
		}
		if len(books) != 2 { // 1671 (334 AH) and 4244 (386 AH)
			t.Fatalf("expected 2 books in 4th century AH, got %d: %+v", len(books), books)
		}
	})

	t.Run("categories and authors", func(t *testing.T) {
		cats, err := st.ListCategories(ctx)
		if err != nil || len(cats) < 4 {
			t.Fatalf("ListCategories err=%v len=%d", err, len(cats))
		}
		authors, err := st.SearchAuthors(ctx, store.AuthorFilter{DeathAHMin: 200, DeathAHMax: 450})
		if err != nil || len(authors) == 0 {
			t.Fatalf("SearchAuthors err=%v len=%d", err, len(authors))
		}
		for _, a := range authors {
			if a.DeathAH == 99999 || a.DeathAH < 200 || a.DeathAH > 450 {
				t.Fatalf("invalid death date in filtered authors: %+v", a)
			}
		}
	})
}

func TestReaderAndCitations(t *testing.T) {
	st := testutil.NewNativeTestStore(t)
	ctx := context.Background()

	t.Run("GetPage with context and TOC breadcrumb", func(t *testing.T) {
		res, err := st.GetPage(ctx, 4241, 1, 3, 1)
		if err != nil {
			t.Fatalf("GetPage: %v", err)
		}
		if res.CanonicalURI != "shamela:4241:1:3" {
			t.Fatalf("CanonicalURI = %q", res.CanonicalURI)
		}
		if len(res.PrevPages) != 1 || res.PrevPages[0].Page != 2 {
			t.Fatalf("unexpected PrevPages: %+v", res.PrevPages)
		}
		if len(res.NextPages) != 1 || res.NextPages[0].Page != 4 {
			t.Fatalf("unexpected NextPages: %+v", res.NextPages)
		}
		if len(res.TOCBreadcrumb) == 0 || res.TOCBreadcrumb[0] != "كتاب الطهارة" {
			t.Fatalf("unexpected TOCBreadcrumb: %+v", res.TOCBreadcrumb)
		}
	})

	t.Run("GetPage resolves shamela_id alias and multi-volume", func(t *testing.T) {
		// 1655 is shamela_id of book_id 1446 (Al-Umm)
		res, err := st.GetPage(ctx, 1655, 2, 143, 1)
		if err != nil {
			t.Fatalf("GetPage via shamela_id: %v", err)
		}
		if res.Page.BookID != 1446 || res.Page.ShamelaID != 1655 || res.CanonicalURI != "shamela:1446:2:143" {
			t.Fatalf("unexpected page: %+v", res.Page)
		}
		if len(res.PrevPages) != 1 || res.PrevPages[0].Page != 142 {
			t.Fatalf("unexpected prev_pages: %+v", res.PrevPages)
		}
		if len(res.NextPages) != 1 || res.NextPages[0].Page != 144 {
			t.Fatalf("unexpected next_pages: %+v", res.NextPages)
		}
	})

	t.Run("GetPagesRange", func(t *testing.T) {
		pages, err := st.GetPagesRange(ctx, 1446, 2, 142, 144)
		if err != nil {
			t.Fatalf("GetPagesRange: %v", err)
		}
		if len(pages) != 3 {
			t.Fatalf("got %d pages, want 3", len(pages))
		}
	})

	t.Run("GetBookMeta with TOC", func(t *testing.T) {
		meta, err := st.GetBookMeta(ctx, 4241, true)
		if err != nil {
			t.Fatalf("GetBookMeta: %v", err)
		}
		if meta.Book.CanonicalURI != "shamela:4241:1:1" || len(meta.TOC) == 0 {
			t.Fatalf("unexpected meta: %+v", meta)
		}
	})

	t.Run("GetPage missing returns ErrNotFound", func(t *testing.T) {
		_, err := st.GetPage(ctx, 4241, 1, 9999, 1)
		if !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound, got %v", err)
		}
	})

	t.Run("FormatCitation book and quran", func(t *testing.T) {
		c1, err := st.FormatCitation(ctx, store.CiteRequest{BookID: 1446, Vol: 2, Page: 143, Style: "arabic"})
		if err != nil {
			t.Fatalf("FormatCitation book: %v", err)
		}
		if c1.CanonicalURI != "shamela:1446:2:143" || !strings.Contains(c1.Citation, "204") {
			t.Fatalf("unexpected citation: %+v", c1)
		}

		c2, err := st.FormatCitation(ctx, store.CiteRequest{URI: "quran:2:255", Style: "academic"})
		if err != nil {
			t.Fatalf("FormatCitation quran: %v", err)
		}
		if c2.CanonicalURI != "quran:2:255" || !strings.Contains(c2.Citation, "2:255") {
			t.Fatalf("unexpected quran citation: %+v", c2)
		}
	})
}

func TestBM25ChunksCompatStore(t *testing.T) {
	st := testutil.NewBM25ChunksTestStore(t)
	ctx := context.Background()

	if st.Mode() != store.SchemaBM25Chunks {
		t.Fatalf("mode = %s, want bm25_chunks", st.Mode())
	}

	h, err := st.Health(ctx)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if !h.FTS5Ready || h.Books != 6 || h.QuranCount != 8 {
		t.Fatalf("unexpected chunks health: %+v", h)
	}

	resp, err := st.SearchPages(ctx, store.SearchRequest{Query: "الطهارة", Madhhab: "shafii"})
	if err != nil {
		t.Fatalf("SearchPages chunks: %v", err)
	}
	if resp.Count == 0 {
		t.Fatal("expected hits in chunks mode")
	}
	for _, hit := range resp.Hits {
		if !strings.HasPrefix(hit.CanonicalURI, "shamela:") || hit.PointID == "" {
			t.Fatalf("unexpected chunks hit: %+v", hit)
		}
	}

	qResp, err := st.SearchPages(ctx, store.SearchRequest{Query: "الحي القيوم", IncludeQuran: true})
	if err != nil {
		t.Fatalf("SearchPages chunks quran: %v", err)
	}
	if qResp.Count == 0 || qResp.Hits[0].CanonicalURI != "quran:2:255" {
		t.Fatalf("expected quran:2:255 hit in chunks mode, got %+v", qResp.Hits)
	}

	pg, err := st.GetPage(ctx, 1446, 2, 143, 1)
	if err != nil {
		t.Fatalf("GetPage chunks: %v", err)
	}
	if pg.CanonicalURI != "shamela:1446:2:143" || len(pg.PrevPages) != 1 || len(pg.NextPages) != 1 {
		t.Fatalf("unexpected chunks page context: %+v", pg)
	}
}

func TestHealthCacheInvalidationAndEmptyDBs(t *testing.T) {
	ctx := context.Background()

	t.Run("native health cache invalidates on UpsertBookBatch", func(t *testing.T) {
		st := testutil.NewNativeTestStore(t)
		h1, err := st.Health(ctx)
		if err != nil {
			t.Fatalf("Health 1: %v", err)
		}
		h2, err := st.Health(ctx)
		if err != nil {
			t.Fatalf("Health 2: %v", err)
		}
		if h1.Books != h2.Books || h1.Pages != h2.Pages || !h2.FTS5Ready {
			t.Fatalf("cached health mismatch: h1=%+v h2=%+v", h1, h2)
		}

		err = st.UpsertBookBatch(ctx, store.BookInput{
			BookID:               999001,
			TitleAr:              "كتاب تجريبي",
			CategoryID:           16,
			CategoryNameAr:       "الفقه الشافعي",
			MainAuthorID:         888001,
			MainAuthorNameAr:     "مؤلف تجريبي",
			MainAuthorDeathHijri: 450,
		}, nil, []store.PageInput{
			{PageID: 1, BookID: 999001, Vol: 1, PageNum: 1, SequenceNum: 1, Body: "باب الطهارة والوضوء"},
		})
		if err != nil {
			t.Fatalf("UpsertBookBatch: %v", err)
		}

		h3, err := st.Health(ctx)
		if err != nil {
			t.Fatalf("Health 3: %v", err)
		}
		if h3.Books != h1.Books+1 || h3.Pages != h1.Pages+1 {
			t.Fatalf("health cache did not invalidate after ingest: before=%+v after=%+v", h1, h3)
		}
	})

	t.Run("empty native store health", func(t *testing.T) {
		st, err := store.Open(filepath.Join(t.TempDir(), "empty_native.db"), store.OpenOptions{CreateIfMissing: true})
		if err != nil {
			t.Fatalf("Open empty native: %v", err)
		}
		defer st.Close()

		h, err := st.Health(ctx)
		if err != nil {
			t.Fatalf("Health empty native: %v", err)
		}
		if !h.FTS5Ready || h.Status != "ok" || h.Books != 0 || h.Pages != 0 {
			t.Fatalf("unexpected empty native health: %+v", h)
		}
	})

	t.Run("empty bm25_chunks store health", func(t *testing.T) {
		dbPath := filepath.Join(t.TempDir(), "empty_chunks.db")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec(`
			CREATE VIRTUAL TABLE chunks USING fts5(
				text_norm,
				point_id UNINDEXED,
				book_id UNINDEXED,
				title UNINDEXED,
				author UNINDEXED,
				page UNINDEXED,
				category_ar UNINDEXED,
				tokenize = 'unicode61'
			);`)
		_ = db.Close()
		if err != nil {
			t.Fatal(err)
		}

		st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
		if err != nil {
			t.Fatalf("Open empty chunks: %v", err)
		}
		defer st.Close()

		h, err := st.Health(ctx)
		if err != nil {
			t.Fatalf("Health empty chunks: %v", err)
		}
		if !h.FTS5Ready || h.Status != "ok" || h.Books != 0 || h.Pages != 0 || h.QuranCount != 0 || h.Categories != 0 {
			t.Fatalf("unexpected empty chunks health: %+v", h)
		}
	})
}

func TestBM25ChunksUnsupportedFilters(t *testing.T) {
	st := testutil.NewBM25ChunksTestStore(t)
	ctx := context.Background()

	if _, err := st.SearchPages(ctx, store.SearchRequest{Query: "الطهارة", DeathAHMin: 150}); !errors.Is(err, store.ErrUnsupportedFilter) {
		t.Fatalf("SearchPages(death_ah_min) expected ErrUnsupportedFilter, got %v", err)
	}
	if _, err := st.SearchPages(ctx, store.SearchRequest{Query: "الطهارة", AuthorID: 1}); !errors.Is(err, store.ErrUnsupportedFilter) {
		t.Fatalf("SearchPages(author_id) expected ErrUnsupportedFilter, got %v", err)
	}
	if _, err := st.SearchBooks(ctx, store.BookFilter{CenturyAH: 4}); !errors.Is(err, store.ErrUnsupportedFilter) {
		t.Fatalf("SearchBooks(century_ah) expected ErrUnsupportedFilter, got %v", err)
	}
	if _, err := st.BooksByPeriod(ctx, 0, 0, 4, 10, 0); !errors.Is(err, store.ErrUnsupportedFilter) {
		t.Fatalf("BooksByPeriod expected ErrUnsupportedFilter, got %v", err)
	}
	if _, err := st.SearchAuthors(ctx, store.AuthorFilter{DeathAHMax: 500}); !errors.Is(err, store.ErrUnsupportedFilter) {
		t.Fatalf("SearchAuthors(death_ah_max) expected ErrUnsupportedFilter, got %v", err)
	}
	if _, err := st.MatchingBookSet(ctx, store.BookFilter{DeathAHMin: 200}); !errors.Is(err, store.ErrUnsupportedFilter) {
		t.Fatalf("MatchingBookSet(death_ah_min) expected ErrUnsupportedFilter, got %v", err)
	}
}

func TestStemmedOnlySnippetFallbackAndHydration(t *testing.T) {
	ctx := context.Background()
	st := testutil.NewNativeTestStore(t)

	// "كالوضوء" does not appear verbatim in text_norm, so match comes via text_stemmed ("وضوء").
	resp, err := st.SearchPages(ctx, store.SearchRequest{Query: "كالوضوء"})
	if err != nil {
		t.Fatalf("SearchPages stemmed: %v", err)
	}
	if resp.Count == 0 {
		t.Fatal("expected hits for stemmed query كالوضوء")
	}
	for _, h := range resp.Hits {
		if !strings.Contains(h.Snippet, "«") || !strings.Contains(h.Snippet, "»") {
			t.Fatalf("expected highlighted snippet fallback for stemmed match, got %q", h.Snippet)
		}
	}

	// Hydrate both shamela and quran URIs in native and bm25_chunks modes.
	uris := []string{"shamela:1446:2:143", "quran:2:255"}
	hydNative, err := st.HydrateHitsByURI(ctx, uris)
	if err != nil {
		t.Fatalf("HydrateHitsByURI native: %v", err)
	}
	if h, ok := hydNative["shamela:1446:2:143"]; !ok || h.Snippet == "" || h.Madhhab != "shafii" || h.ShamelaID != 1655 || h.DeathAH != 204 {
		t.Fatalf("unexpected native shamela hydration: %+v", hydNative["shamela:1446:2:143"])
	}
	if h, ok := hydNative["quran:2:255"]; !ok || h.Kind != "quran" || h.Snippet == "" || h.Category != "القرآن الكريم" {
		t.Fatalf("unexpected native quran hydration: %+v", hydNative["quran:2:255"])
	}

	chunksStore := testutil.NewBM25ChunksTestStore(t)
	hydChunks, err := chunksStore.HydrateHitsByURI(ctx, uris)
	if err != nil {
		t.Fatalf("HydrateHitsByURI chunks: %v", err)
	}
	if h, ok := hydChunks["shamela:1446:2:143"]; !ok || h.Snippet == "" || h.Madhhab != "shafii" || h.PointID == "" {
		t.Fatalf("unexpected chunks shamela hydration: %+v", hydChunks["shamela:1446:2:143"])
	}
	if h, ok := hydChunks["quran:2:255"]; !ok || h.Kind != "quran" || h.Snippet == "" || h.PointID == "" {
		t.Fatalf("unexpected chunks quran hydration: %+v", hydChunks["quran:2:255"])
	}
}

func TestQuranReaderNativeAndChunks(t *testing.T) {
	ctx := context.Background()

	runSuite := func(t *testing.T, st *store.Store) {
		t.Helper()
		res, err := st.GetQuranVerse(ctx, 1, 2, 1)
		if err != nil {
			t.Fatalf("GetQuranVerse(1:2): %v", err)
		}
		if res.CanonicalURI != "quran:1:2" || res.Verse.Ayah != 2 {
			t.Fatalf("unexpected verse: %+v", res)
		}
		if len(res.PrevVerses) != 1 || res.PrevVerses[0].CanonicalURI != "quran:1:1" {
			t.Fatalf("unexpected prev verses: %+v", res.PrevVerses)
		}
		if len(res.NextVerses) != 1 || res.NextVerses[0].CanonicalURI != "quran:1:3" {
			t.Fatalf("unexpected next verses: %+v", res.NextVerses)
		}

		kursi, err := st.GetQuranVerse(ctx, 2, 255, 0)
		if err != nil {
			t.Fatalf("GetQuranVerse(2:255): %v", err)
		}
		if kursi.CanonicalURI != "quran:2:255" || !strings.Contains(kursi.Verse.Body, "القيوم") && !strings.Contains(kursi.Verse.Body, "الْقَيُّومُ") {
			t.Fatalf("unexpected kursi verse: %+v", kursi.Verse)
		}

		rng, err := st.GetQuranRange(ctx, 1, 2, 5)
		if err != nil {
			t.Fatalf("GetQuranRange(1:2-5): %v", err)
		}
		if len(rng) != 4 || rng[0].Ayah != 2 || rng[3].Ayah != 5 {
			t.Fatalf("unexpected range: %+v", rng)
		}

		if _, err := st.GetQuranVerse(ctx, 2, 100, 1); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("expected ErrNotFound for missing verse 2:100, got %v", err)
		}
		if _, err := st.GetQuranVerse(ctx, 115, 1, 0); err == nil {
			t.Fatal("expected error for invalid surah 115")
		}
		if _, err := st.GetQuranVerse(ctx, 1, 8, 0); err == nil {
			t.Fatal("expected error for ayah 8 in surah 1")
		}
	}

	t.Run("native", func(t *testing.T) {
		runSuite(t, testutil.NewNativeTestStore(t))
	})
	t.Run("bm25_chunks", func(t *testing.T) {
		runSuite(t, testutil.NewBM25ChunksTestStore(t))
	})
}

func BenchmarkSearchBM25(b *testing.B) {
	st := testutil.NewNativeTestStore(b)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if _, err := st.SearchPages(ctx, store.SearchRequest{Query: "الطهارة الماء", Limit: 20}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSearchFiltered(b *testing.B) {
	st := testutil.NewNativeTestStore(b)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if _, err := st.SearchPages(ctx, store.SearchRequest{
			Query:      "الطهارة",
			Madhhab:    "shafii",
			DeathAHMin: 150,
			DeathAHMax: 600,
			Limit:      20,
		}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetPage(b *testing.B) {
	st := testutil.NewNativeTestStore(b)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		if _, err := st.GetPage(ctx, 1446, 2, 143, 1); err != nil {
			b.Fatal(err)
		}
	}
}
