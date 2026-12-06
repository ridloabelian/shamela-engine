package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

func boolPtr(v bool) *bool { return &v }

func readOnlyAnnotations() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
}

func registerTools(server *mcp.Server, deps Dependencies) {
	registerSearchPages(server, deps)
	registerSearchBooks(server, deps)
	registerSearchAuthors(server, deps)
	registerGetPage(server, deps)
	registerGetPagesRange(server, deps)
	registerGetBookMeta(server, deps)
	registerListCategories(server, deps)
	registerBooksByPeriod(server, deps)
	registerFormatCitation(server, deps)
	registerEngineHealth(server, deps)
	registerGetQuranVerse(server, deps)
	registerGetQuranRange(server, deps)
}

// --- 1. search_pages ---

type searchPagesInput struct {
	Query        string `json:"query" jsonschema:"Arabic search query (supports exact phrases in quotes, AND/OR/NOT, and NEAR/proximity)."`
	BookID       int    `json:"book_id,omitempty" jsonschema:"Optional Shamela book_id (or shamela_id) filter."`
	AuthorID     int    `json:"author_id,omitempty" jsonschema:"Optional author_id filter."`
	Category     string `json:"category,omitempty" jsonschema:"Optional Arabic category name or ID."`
	Madhhab      string `json:"madhhab,omitempty" jsonschema:"Optional madhhab/discipline filter (hanafi, maliki, shafii, hanbali, tafsir, hadith, aqeedah, usul)."`
	DeathAHMin   int    `json:"death_ah_min,omitempty" jsonschema:"Minimum author death year (Hijri, excludes living/unknown 99999 sentinel)."`
	DeathAHMax   int    `json:"death_ah_max,omitempty" jsonschema:"Maximum author death year (Hijri, excludes living/unknown 99999 sentinel)."`
	IncludeQuran bool   `json:"include_quran,omitempty" jsonschema:"When true, include Quran verses (quran:<surah>:<ayah>) in search results."`
	Stem         *bool  `json:"stem,omitempty" jsonschema:"Enable Arabic light prefix/suffix stemming (default true)."`
	Hybrid       *bool  `json:"hybrid,omitempty" jsonschema:"Enable BM25 + dense vector RRF fusion when a vector backend is configured."`
	Limit        int    `json:"limit,omitempty" jsonschema:"Max results (default 20, max 200)."`
	Offset       int    `json:"offset,omitempty" jsonschema:"Pagination offset."`
}

func registerSearchPages(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_pages",
		Description: "Full-text BM25 (and optional RRF hybrid) search across Shamela pages and Quran verses, returning canonical URIs (shamela:<book_id>:<vol>:<page>).",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchPagesInput) (*mcp.CallToolResult, hybrid.HybridResponse, error) {
		searcher := *deps.Searcher
		if in.Hybrid != nil {
			searcher.Config.Enabled = *in.Hybrid
		}
		resp, err := searcher.Search(ctx, store.SearchRequest{
			Query:        in.Query,
			BookID:       in.BookID,
			AuthorID:     in.AuthorID,
			Category:     in.Category,
			Madhhab:      in.Madhhab,
			DeathAHMin:   in.DeathAHMin,
			DeathAHMax:   in.DeathAHMax,
			IncludeQuran: in.IncludeQuran,
			Stem:         in.Stem,
			Limit:        in.Limit,
			Offset:       in.Offset,
		})
		if err != nil {
			return nil, hybrid.HybridResponse{}, err
		}
		return nil, resp, nil
	})
}

// --- 2. search_books ---

type searchBooksInput struct {
	Query      string `json:"query,omitempty" jsonschema:"Optional Arabic book title or author substring."`
	AuthorID   int    `json:"author_id,omitempty" jsonschema:"Optional author_id filter."`
	Category   string `json:"category,omitempty" jsonschema:"Optional category filter."`
	Madhhab    string `json:"madhhab,omitempty" jsonschema:"Optional madhhab/discipline filter (hanafi, maliki, shafii, hanbali, tafsir, hadith, aqeedah)."`
	DeathAHMin int    `json:"death_ah_min,omitempty" jsonschema:"Minimum author death year AH."`
	DeathAHMax int    `json:"death_ah_max,omitempty" jsonschema:"Maximum author death year AH."`
	CenturyAH  int    `json:"century_ah,omitempty" jsonschema:"Optional Hijri century filter (e.g. 3 for 201-300 AH)."`
	Limit      int    `json:"limit,omitempty" jsonschema:"Max books returned (default 20, max 200)."`
	Offset     int    `json:"offset,omitempty" jsonschema:"Pagination offset."`
}

type booksListOutput struct {
	Count int                 `json:"count"`
	Books []store.BookSummary `json:"books"`
}

func registerSearchBooks(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_books",
		Description: "Search or list Shamela books by title, author, category, madhhab, or author death era. Each book carries canonical_uri shamela:<book_id>:1:1.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchBooksInput) (*mcp.CallToolResult, booksListOutput, error) {
		books, err := deps.Store.SearchBooks(ctx, store.BookFilter{
			Query:      in.Query,
			AuthorID:   in.AuthorID,
			Category:   in.Category,
			Madhhab:    in.Madhhab,
			DeathAHMin: in.DeathAHMin,
			DeathAHMax: in.DeathAHMax,
			CenturyAH:  in.CenturyAH,
			Limit:      in.Limit,
			Offset:     in.Offset,
		})
		if err != nil {
			return nil, booksListOutput{}, err
		}
		return nil, booksListOutput{Count: len(books), Books: books}, nil
	})
}

// --- 3. search_authors ---

type searchAuthorsInput struct {
	Query      string `json:"query,omitempty" jsonschema:"Optional Arabic author name query."`
	DeathAHMin int    `json:"death_ah_min,omitempty" jsonschema:"Minimum Hijri death year."`
	DeathAHMax int    `json:"death_ah_max,omitempty" jsonschema:"Maximum Hijri death year."`
	Limit      int    `json:"limit,omitempty" jsonschema:"Max results (default 20)."`
	Offset     int    `json:"offset,omitempty" jsonschema:"Pagination offset."`
}

type authorsListOutput struct {
	Count   int                   `json:"count"`
	Authors []store.AuthorSummary `json:"authors"`
}

func registerSearchAuthors(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "search_authors",
		Description: "Search classical Islamic scholars/authors by name and Hijri death year range.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in searchAuthorsInput) (*mcp.CallToolResult, authorsListOutput, error) {
		authors, err := deps.Store.SearchAuthors(ctx, store.AuthorFilter{
			Query:      in.Query,
			DeathAHMin: in.DeathAHMin,
			DeathAHMax: in.DeathAHMax,
			Limit:      in.Limit,
			Offset:     in.Offset,
		})
		if err != nil {
			return nil, authorsListOutput{}, err
		}
		return nil, authorsListOutput{Count: len(authors), Authors: authors}, nil
	})
}

// --- 4. get_page ---

type getPageInput struct {
	BookID  int  `json:"book_id" jsonschema:"Shamela book_id (or shamela_id)."`
	Vol     int  `json:"vol,omitempty" jsonschema:"1-based volume number (optional)."`
	Page    int  `json:"page" jsonschema:"1-based page number."`
	Context *int `json:"context,omitempty" jsonschema:"Number of preceding and following context pages to include (default 1, max 10)."`
}

func registerGetPage(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_page",
		Description: "Read a full Shamela page along with surrounding context pages (page-N..page+N), TOC breadcrumb, and canonical_uri.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getPageInput) (*mcp.CallToolResult, store.PageContextResponse, error) {
		ctxWin := 1
		if in.Context != nil {
			ctxWin = *in.Context
		}
		resp, err := deps.Store.GetPage(ctx, in.BookID, in.Vol, in.Page, ctxWin)
		if err != nil {
			return nil, store.PageContextResponse{}, err
		}
		return nil, resp, nil
	})
}

// --- 5. get_pages_range ---

type getPagesRangeInput struct {
	BookID    int `json:"book_id" jsonschema:"Shamela book_id (or shamela_id)."`
	Vol       int `json:"vol,omitempty" jsonschema:"1-based volume number (default 1)."`
	StartPage int `json:"start_page" jsonschema:"First page number to return."`
	EndPage   int `json:"end_page" jsonschema:"Last page number to return (max 50 pages per call)."`
}

type pagesRangeOutput struct {
	BookID int                `json:"book_id"`
	Vol    int                `json:"vol"`
	Count  int                `json:"count"`
	Pages  []store.PageRecord `json:"pages"`
}

func registerGetPagesRange(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_pages_range",
		Description: "Read a contiguous range of Shamela book pages (up to 50 pages per call), each tagged with canonical_uri.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getPagesRangeInput) (*mcp.CallToolResult, pagesRangeOutput, error) {
		vol := in.Vol
		if vol <= 0 {
			vol = 1
		}
		pages, err := deps.Store.GetPagesRange(ctx, in.BookID, vol, in.StartPage, in.EndPage)
		if err != nil {
			return nil, pagesRangeOutput{}, err
		}
		return nil, pagesRangeOutput{
			BookID: pages[0].BookID,
			Vol:    vol,
			Count:  len(pages),
			Pages:  pages,
		}, nil
	})
}

// --- 6. get_book_meta ---

type getBookMetaInput struct {
	BookID     int   `json:"book_id" jsonschema:"Shamela book_id (or shamela_id)."`
	IncludeTOC *bool `json:"include_toc,omitempty" jsonschema:"Include table of contents entries (default true)."`
}

func registerGetBookMeta(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_book_meta",
		Description: "Return bibliographic metadata (title, author, death AH, betaka card, volume/page counts, canonical_uri) and optional TOC.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getBookMetaInput) (*mcp.CallToolResult, store.BookMetaResponse, error) {
		incTOC := true
		if in.IncludeTOC != nil {
			incTOC = *in.IncludeTOC
		}
		meta, err := deps.Store.GetBookMeta(ctx, in.BookID, incTOC)
		if err != nil {
			return nil, store.BookMetaResponse{}, err
		}
		return nil, meta, nil
	})
}

// --- 7. list_categories ---

type listCategoriesInput struct{}

type categoriesListOutput struct {
	Count      int                     `json:"count"`
	Categories []store.CategorySummary `json:"categories"`
}

func registerListCategories(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_categories",
		Description: "List indexed Shamela categories, madhhab/discipline tags, and book counts.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ listCategoriesInput) (*mcp.CallToolResult, categoriesListOutput, error) {
		cats, err := deps.Store.ListCategories(ctx)
		if err != nil {
			return nil, categoriesListOutput{}, err
		}
		return nil, categoriesListOutput{Count: len(cats), Categories: cats}, nil
	})
}

// --- 8. books_by_period ---

type booksByPeriodInput struct {
	DeathAHMin int `json:"death_ah_min,omitempty" jsonschema:"Minimum author death year AH."`
	DeathAHMax int `json:"death_ah_max,omitempty" jsonschema:"Maximum author death year AH."`
	CenturyAH  int `json:"century_ah,omitempty" jsonschema:"Hijri century (e.g. 3 for 201-300 AH)."`
	Limit      int `json:"limit,omitempty" jsonschema:"Max results (default 20)."`
	Offset     int `json:"offset,omitempty" jsonschema:"Pagination offset."`
}

func registerBooksByPeriod(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "books_by_period",
		Description: "List classical works authored within a Hijri death year range or century (excluding unknown/living 99999 sentinel dates). Always returns canonical_uri.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in booksByPeriodInput) (*mcp.CallToolResult, booksListOutput, error) {
		books, err := deps.Store.BooksByPeriod(ctx, in.DeathAHMin, in.DeathAHMax, in.CenturyAH, in.Limit, in.Offset)
		if err != nil {
			return nil, booksListOutput{}, err
		}
		return nil, booksListOutput{Count: len(books), Books: books}, nil
	})
}

// --- 9. format_citation ---

type formatCitationInput struct {
	URI    string `json:"uri,omitempty" jsonschema:"Canonical URI (shamela:<book_id>:<vol>:<page> or quran:<surah>:<ayah>)."`
	BookID int    `json:"book_id,omitempty" jsonschema:"Shamela book_id (used when uri is omitted)."`
	Vol    int    `json:"vol,omitempty" jsonschema:"1-based volume number (default 1)."`
	Page   int    `json:"page,omitempty" jsonschema:"1-based page number."`
	Surah  int    `json:"surah,omitempty" jsonschema:"Quran surah number (1..114) when citing a verse."`
	Ayah   int    `json:"ayah,omitempty" jsonschema:"Quran ayah number when citing a verse."`
	Style  string `json:"style,omitempty" jsonschema:"Citation style: arabic (default), academic, or markdown."`
}

func registerFormatCitation(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "format_citation",
		Description: "Format a bibliographic citation in arabic, academic, or markdown style with a canonical URI (shamela:<book_id>:<vol>:<page> or quran:<surah>:<ayah>).",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in formatCitationInput) (*mcp.CallToolResult, store.CiteResponse, error) {
		cit, err := deps.Store.FormatCitation(ctx, store.CiteRequest{
			URI:    in.URI,
			BookID: in.BookID,
			Vol:    in.Vol,
			Page:   in.Page,
			Surah:  in.Surah,
			Ayah:   in.Ayah,
			Style:  in.Style,
		})
		if err != nil {
			return nil, store.CiteResponse{}, err
		}
		return nil, cit, nil
	})
}

// --- 10. engine_health ---

type engineHealthInput struct{}

type engineHealthOutput struct {
	store.HealthReport
	Version       string `json:"version"`
	HybridEnabled bool   `json:"hybrid_enabled"`
	VectorBackend string `json:"vector_backend,omitempty"`
}

func registerEngineHealth(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "engine_health",
		Description: "Report SQLite schema mode, database size, indexed book/page/author/Quran counts, FTS5 readiness, and hybrid configuration.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ engineHealthInput) (*mcp.CallToolResult, engineHealthOutput, error) {
		h, err := deps.Store.Health(ctx)
		if err != nil {
			return nil, engineHealthOutput{}, err
		}
		out := engineHealthOutput{
			HealthReport:  h,
			Version:       deps.Version,
			HybridEnabled: deps.Searcher != nil && deps.Searcher.Config.Enabled,
		}
		if deps.Searcher != nil && deps.Searcher.Backend != nil {
			out.VectorBackend = deps.Searcher.Backend.Name()
		}
		return nil, out, nil
	})
}

// --- 11. get_quran_verse ---

type getQuranVerseInput struct {
	URI     string `json:"uri,omitempty" jsonschema:"Canonical Quran URI (quran:<surah>:<ayah>)."`
	Surah   int    `json:"surah,omitempty" jsonschema:"Surah number (1..114, used when uri is omitted)."`
	Ayah    int    `json:"ayah,omitempty" jsonschema:"Ayah number within the surah (used when uri is omitted)."`
	Context *int   `json:"context,omitempty" jsonschema:"Number of preceding and following ayahs to include (default 1, max 10)."`
}

func registerGetQuranVerse(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_quran_verse",
		Description: "Read a Quran verse (with Uthmani and normalized text) along with surrounding context ayahs and canonical_uri.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getQuranVerseInput) (*mcp.CallToolResult, store.QuranVerseContextResponse, error) {
		surah, ayah := in.Surah, in.Ayah
		if strings.TrimSpace(in.URI) != "" {
			ref, err := canonical.ParseURI(in.URI)
			if err != nil {
				return nil, store.QuranVerseContextResponse{}, err
			}
			if ref.Kind != canonical.KindQuran {
				return nil, store.QuranVerseContextResponse{}, fmt.Errorf("expected quran URI, got %q", in.URI)
			}
			surah, ayah = ref.Surah, ref.Ayah
		}
		ctxWin := 1
		if in.Context != nil {
			ctxWin = *in.Context
		}
		resp, err := deps.Store.GetQuranVerse(ctx, surah, ayah, ctxWin)
		if err != nil {
			return nil, store.QuranVerseContextResponse{}, err
		}
		return nil, resp, nil
	})
}

// --- 12. get_quran_range ---

type getQuranRangeInput struct {
	Surah     int `json:"surah" jsonschema:"Surah number (1..114)."`
	StartAyah int `json:"start_ayah,omitempty" jsonschema:"First ayah number (default 1)."`
	EndAyah   int `json:"end_ayah,omitempty" jsonschema:"Last ayah number (max 50 verses per call)."`
}

type quranRangeOutput struct {
	Surah       int                      `json:"surah"`
	SurahNameAr string                   `json:"surah_name_ar"`
	Count       int                      `json:"count"`
	Verses      []store.QuranVerseRecord `json:"verses"`
}

func registerGetQuranRange(server *mcp.Server, deps Dependencies) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_quran_range",
		Description: "Read a contiguous range of Quran verses (up to 50 ayahs per call) within a surah, each tagged with canonical_uri.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in getQuranRangeInput) (*mcp.CallToolResult, quranRangeOutput, error) {
		surahName, _, ok := canonical.SurahInfo(in.Surah)
		if !ok {
			return nil, quranRangeOutput{}, fmt.Errorf("invalid surah %d (expected 1..114)", in.Surah)
		}
		verses, err := deps.Store.GetQuranRange(ctx, in.Surah, in.StartAyah, in.EndAyah)
		if err != nil {
			return nil, quranRangeOutput{}, err
		}
		return nil, quranRangeOutput{
			Surah:       in.Surah,
			SurahNameAr: surahName,
			Count:       len(verses),
			Verses:      verses,
		}, nil
	})
}
