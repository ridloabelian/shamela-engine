// Package httpapi serves the REST JSON API, OpenAPI 3.1 schema, health check,
// and Prometheus metrics for shamela-engine.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

// Options configures the REST HTTP server handler.
type Options struct {
	Store       *store.Store
	Searcher    *hybrid.Searcher
	Version     string
	CORSOrigin  string
	MCPHandler  http.Handler
	MCPEndpoint string
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

// NewHandler builds an instrumented http.Handler for shamela-engine REST endpoints.
func NewHandler(opts Options) http.Handler {
	metrics := NewMetrics()
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	openAPIBytes := buildOpenAPISpec(version)

	searcher := opts.Searcher
	if searcher == nil {
		searcher = &hybrid.Searcher{Store: opts.Store}
	}

	mux := http.NewServeMux()

	instrument := func(route string, fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			fn(rec, r)
			metrics.ObserveHTTP(route, rec.status, time.Since(start))
		}
	}

	mux.HandleFunc("GET /health", instrument("/health", func(w http.ResponseWriter, r *http.Request) {
		h, err := opts.Store.Health(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		statusCode := http.StatusOK
		if !h.FTS5Ready {
			statusCode = http.StatusServiceUnavailable
		}
		writeJSON(w, statusCode, map[string]any{
			"status":         h.Status,
			"version":        version,
			"hybrid_enabled": searcher.Config.Enabled,
			"health":         h,
		})
	}))

	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(metrics.RenderPrometheus()))
	})

	mux.HandleFunc("GET /openapi.json", instrument("/openapi.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write(openAPIBytes)
	}))

	mux.HandleFunc("GET /v1/search", instrument("/v1/search", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		queryText := strings.TrimSpace(q.Get("q"))
		if queryText == "" {
			writeErr(w, http.StatusBadRequest, "missing required query parameter 'q'")
			return
		}

		req := store.SearchRequest{
			Query:        queryText,
			BookID:       queryInt(q.Get("book_id"), 0),
			AuthorID:     queryInt(q.Get("author_id"), 0),
			Category:     q.Get("category"),
			Madhhab:      q.Get("madhhab"),
			DeathAHMin:   queryInt(q.Get("death_ah_min"), 0),
			DeathAHMax:   queryInt(q.Get("death_ah_max"), 0),
			IncludeQuran: queryBool(q.Get("include_quran"), false),
			Limit:        queryInt(q.Get("limit"), 20),
			Offset:       queryInt(q.Get("offset"), 0),
		}
		if q.Has("stem") {
			v := queryBool(q.Get("stem"), true)
			req.Stem = &v
		}

		useHybrid := searcher.Config.Enabled
		if q.Has("hybrid") {
			useHybrid = queryBool(q.Get("hybrid"), useHybrid)
		}

		active := *searcher
		active.Config.Enabled = useHybrid

		t0 := time.Now()
		resp, err := active.Search(r.Context(), req)
		modeLabel := "bm25"
		if useHybrid {
			modeLabel = "hybrid"
		}
		metrics.ObserveSearch(modeLabel, time.Since(t0))

		if err != nil {
			writeErr(w, classifySearchErrorStatus(err), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /v1/books", instrument("/v1/books", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		books, err := opts.Store.SearchBooks(r.Context(), store.BookFilter{
			Query:      q.Get("q"),
			AuthorID:   queryInt(q.Get("author_id"), 0),
			Category:   q.Get("category"),
			Madhhab:    q.Get("madhhab"),
			DeathAHMin: queryInt(q.Get("death_ah_min"), 0),
			DeathAHMax: queryInt(q.Get("death_ah_max"), 0),
			CenturyAH:  queryInt(q.Get("century_ah"), 0),
			Limit:      queryInt(q.Get("limit"), 50),
			Offset:     queryInt(q.Get("offset"), 0),
		})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrUnsupportedFilter) {
				status = http.StatusBadRequest
			}
			writeErr(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": len(books), "books": books})
	}))

	mux.HandleFunc("GET /v1/books/{book_id}", instrument("/v1/books/{book_id}", func(w http.ResponseWriter, r *http.Request) {
		bookID, err := strconv.Atoi(r.PathValue("book_id"))
		if err != nil || bookID <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid book_id")
			return
		}
		includeTOC := queryBool(r.URL.Query().Get("toc"), true)
		meta, err := opts.Store.GetBookMeta(r.Context(), bookID, includeTOC)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, meta)
	}))

	mux.HandleFunc("GET /v1/books/{book_id}/pages/{page}", instrument("/v1/books/{book_id}/pages/{page}", func(w http.ResponseWriter, r *http.Request) {
		bookID, err1 := strconv.Atoi(r.PathValue("book_id"))
		page, err2 := strconv.Atoi(r.PathValue("page"))
		if err1 != nil || err2 != nil || bookID <= 0 || page <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid book_id or page")
			return
		}
		q := r.URL.Query()
		vol := queryInt(q.Get("vol"), 0)
		ctxWin := queryInt(q.Get("context"), 1)

		res, err := opts.Store.GetPage(r.Context(), bookID, vol, page, ctxWin)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /v1/books/{book_id}/pages", instrument("/v1/books/{book_id}/pages", func(w http.ResponseWriter, r *http.Request) {
		bookID, err := strconv.Atoi(r.PathValue("book_id"))
		if err != nil || bookID <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid book_id")
			return
		}
		q := r.URL.Query()
		vol := queryInt(q.Get("vol"), 1)
		startPage := queryInt(q.Get("start"), 1)
		endPage := queryInt(q.Get("end"), startPage+9)

		pages, err := opts.Store.GetPagesRange(r.Context(), bookID, vol, startPage, endPage)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": len(pages), "pages": pages})
	}))

	mux.HandleFunc("GET /v1/authors", instrument("/v1/authors", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		authors, err := opts.Store.SearchAuthors(r.Context(), store.AuthorFilter{
			Query:      q.Get("q"),
			DeathAHMin: queryInt(q.Get("death_ah_min"), 0),
			DeathAHMax: queryInt(q.Get("death_ah_max"), 0),
			Limit:      queryInt(q.Get("limit"), 50),
			Offset:     queryInt(q.Get("offset"), 0),
		})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrUnsupportedFilter) {
				status = http.StatusBadRequest
			}
			writeErr(w, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": len(authors), "authors": authors})
	}))

	mux.HandleFunc("GET /v1/categories", instrument("/v1/categories", func(w http.ResponseWriter, r *http.Request) {
		cats, err := opts.Store.ListCategories(r.Context())
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": len(cats), "categories": cats})
	}))

	mux.HandleFunc("GET /v1/cite/{book_id}/{page}", instrument("/v1/cite/{book_id}/{page}", func(w http.ResponseWriter, r *http.Request) {
		bookID, err1 := strconv.Atoi(r.PathValue("book_id"))
		page, err2 := strconv.Atoi(r.PathValue("page"))
		if err1 != nil || err2 != nil || bookID <= 0 || page <= 0 {
			writeErr(w, http.StatusBadRequest, "invalid book_id or page")
			return
		}
		q := r.URL.Query()
		cit, err := opts.Store.FormatCitation(r.Context(), store.CiteRequest{
			BookID: bookID,
			Vol:    queryInt(q.Get("vol"), 1),
			Page:   page,
			Style:  q.Get("style"),
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, cit)
	}))

	mux.HandleFunc("GET /v1/cite", instrument("/v1/cite", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		uri := strings.TrimSpace(q.Get("uri"))
		if uri == "" {
			writeErr(w, http.StatusBadRequest, "missing required query parameter 'uri'")
			return
		}
		cit, err := opts.Store.FormatCitation(r.Context(), store.CiteRequest{
			URI:   uri,
			Style: q.Get("style"),
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, cit)
	}))

	mux.HandleFunc("GET /v1/quran/{surah}/{ayah}", instrument("/v1/quran/{surah}/{ayah}", func(w http.ResponseWriter, r *http.Request) {
		surah, err1 := strconv.Atoi(r.PathValue("surah"))
		ayah, err2 := strconv.Atoi(r.PathValue("ayah"))
		_, maxAyahs, ok := canonical.SurahInfo(surah)
		if err1 != nil || err2 != nil || !ok || ayah < 1 || ayah > maxAyahs {
			writeErr(w, http.StatusBadRequest, "invalid surah or ayah")
			return
		}
		ctxWin := queryInt(r.URL.Query().Get("context"), 1)
		res, err := opts.Store.GetQuranVerse(r.Context(), surah, ayah, ctxWin)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("GET /v1/quran/{surah}", instrument("/v1/quran/{surah}", func(w http.ResponseWriter, r *http.Request) {
		surah, err := strconv.Atoi(r.PathValue("surah"))
		surahName, _, ok := canonical.SurahInfo(surah)
		if err != nil || !ok {
			writeErr(w, http.StatusBadRequest, "invalid surah")
			return
		}
		q := r.URL.Query()
		startAyah := queryInt(q.Get("start"), 1)
		endAyah := queryInt(q.Get("end"), 0)
		verses, err := opts.Store.GetQuranRange(r.Context(), surah, startAyah, endAyah)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, err.Error())
			return
		}
		if err != nil {
			if strings.Contains(err.Error(), "exceeds surah") {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"surah":         surah,
			"surah_name_ar": surahName,
			"count":         len(verses),
			"verses":        verses,
		})
	}))

	if opts.MCPHandler != nil {
		mcpEndpoint := strings.TrimSpace(opts.MCPEndpoint)
		if mcpEndpoint == "" {
			mcpEndpoint = "/mcp"
		}
		mux.Handle(mcpEndpoint, opts.MCPHandler)
	}

	return recoverMiddleware(corsMiddleware(opts.CORSOrigin, mux))
}

func corsMiddleware(origin string, next http.Handler) http.Handler {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		if origin != "*" {
			w.Header().Add("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id")
		w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				writeErr(w, http.StatusInternalServerError, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func classifySearchErrorStatus(err error) int {
	if errors.Is(err, store.ErrUnsupportedFilter) {
		return http.StatusBadRequest
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "empty or unsearchable Arabic query"),
		strings.Contains(msg, "hybrid mode enabled but vector backend"):
		return http.StatusBadRequest
	case strings.HasPrefix(msg, "embedder "),
		strings.HasPrefix(msg, "vector search ("):
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func queryInt(s string, def int) int {
	if strings.TrimSpace(s) == "" {
		return def
	}
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return def
	}
	return v
}

func queryBool(s string, def bool) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return def
	}
	switch s {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return def
	}
}
