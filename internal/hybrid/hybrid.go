// Package hybrid provides optional dense vector retrieval and Reciprocal Rank
// Fusion (RRF) on top of the default lightweight SQLite FTS5 BM25 engine.
package hybrid

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

// DefaultRRFK is the standard Reciprocal Rank Fusion smoothing constant.
const DefaultRRFK = 60.0

// VectorFilter specifies metadata predicates pushed to a vector backend.
type VectorFilter struct {
	BookID         int          `json:"book_id,omitempty"`
	DeathAHMin     int          `json:"death_ah_min,omitempty"`
	DeathAHMax     int          `json:"death_ah_max,omitempty"`
	AllowedBookIDs map[int]bool `json:"-"`
}

// VectorHit represents one dense vector similarity match.
type VectorHit struct {
	PointID      string  `json:"point_id"`
	CanonicalURI string  `json:"canonical_uri"`
	BookID       int     `json:"book_id,omitempty"`
	Vol          int     `json:"vol,omitempty"`
	Page         int     `json:"page,omitempty"`
	DeathAH      int     `json:"death_ah,omitempty"`
	Title        string  `json:"title,omitempty"`
	Author       string  `json:"author,omitempty"`
	Snippet      string  `json:"snippet,omitempty"`
	Score        float64 `json:"score"`
}

// VectorBackend abstracts dense vector retrieval (Qdrant, local int8 .svec, etc.).
type VectorBackend interface {
	Name() string
	SearchVector(ctx context.Context, vec []float32, filter VectorFilter, limit int) ([]VectorHit, error)
}

// Embedder encodes natural language Arabic queries into float32 vectors.
type Embedder interface {
	EmbedQuery(ctx context.Context, query string) ([]float32, error)
}

// RankedDoc normalizes an intermediate candidate from either BM25 or Dense retrieval.
type RankedDoc struct {
	PointID      string
	CanonicalURI string
	Kind         string
	BookID       int
	ShamelaID    int
	Title        string
	Author       string
	AuthorID     int
	DeathAH      int
	Category     string
	Madhhab      string
	Vol          int
	Page         int
	Surah        int
	Ayah         int
	Snippet      string
	Score        float64
}

// FusedHit extends a search hit with BM25, dense, and combined RRF ranking metadata.
type FusedHit struct {
	store.SearchHit
	BM25Rank   int     `json:"bm25_rank,omitempty"`
	DenseRank  int     `json:"dense_rank,omitempty"`
	DenseScore float64 `json:"dense_score,omitempty"`
	RRFScore   float64 `json:"rrf_score"`
}

// Config configures hybrid retrieval behavior.
type Config struct {
	Enabled        bool
	RRFK           float64
	CandidateLimit int
}

// HybridResponse wraps hybrid or pure-BM25 search output cleanly.
type HybridResponse struct {
	Query      string           `json:"query"`
	FTSQuery   string           `json:"fts_query,omitempty"`
	SchemaMode store.SchemaMode `json:"schema_mode"`
	HybridUsed bool             `json:"hybrid_used"`
	Backend    string           `json:"vector_backend,omitempty"`
	RRFK       float64          `json:"rrf_k,omitempty"`
	Limit      int              `json:"limit"`
	Offset     int              `json:"offset"`
	Count      int              `json:"count"`
	Hits       []FusedHit       `json:"hits"`
}

// Searcher orchestrates pure BM25 (default v0.1.0) or BM25 + Vector RRF fusion.
type Searcher struct {
	Store    *store.Store
	Backend  VectorBackend
	Embedder Embedder
	Config   Config
}

// Search executes either pure FTS5 BM25 (when hybrid is disabled) or BM25 +
// dense vector retrieval merged via Reciprocal Rank Fusion.
func (s *Searcher) Search(ctx context.Context, req store.SearchRequest) (HybridResponse, error) {
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}

	if !s.Config.Enabled {
		bm25Resp, err := s.Store.SearchPages(ctx, req)
		if err != nil {
			return HybridResponse{}, err
		}
		hits := make([]FusedHit, 0, len(bm25Resp.Hits))
		for i, h := range bm25Resp.Hits {
			hits = append(hits, FusedHit{
				SearchHit: h,
				BM25Rank:  offset + i + 1,
				RRFScore:  h.BM25Score,
			})
		}
		return HybridResponse{
			Query:      req.Query,
			FTSQuery:   bm25Resp.FTSQuery,
			SchemaMode: bm25Resp.SchemaMode,
			HybridUsed: false,
			Limit:      limit,
			Offset:     offset,
			Count:      len(hits),
			Hits:       hits,
		}, nil
	}

	if s.Backend == nil || s.Embedder == nil {
		return HybridResponse{}, fmt.Errorf("hybrid mode enabled but vector backend or embedder is not configured")
	}

	candLimit := s.Config.CandidateLimit
	if candLimit <= 0 {
		candLimit = 150
	}
	if candLimit < limit+offset {
		candLimit = limit + offset
	}

	rrfK := s.Config.RRFK
	if rrfK <= 0 || math.IsNaN(rrfK) || math.IsInf(rrfK, 0) {
		rrfK = DefaultRRFK
	}

	resolvedBookID := req.BookID
	if resolvedBookID > 0 {
		var err error
		resolvedBookID, err = s.Store.ResolveBookID(ctx, req.BookID)
		if err != nil {
			return HybridResponse{}, err
		}
	}

	hasMetaFilter := req.AuthorID > 0 ||
		strings.TrimSpace(req.Category) != "" ||
		strings.TrimSpace(req.Madhhab) != "" ||
		req.DeathAHMin > 0 ||
		req.DeathAHMax > 0

	bm25Req := req
	bm25Req.Limit = candLimit
	bm25Req.Offset = 0

	var (
		wg           sync.WaitGroup
		bm25Resp     store.SearchResponse
		bm25Err      error
		queryVec     []float32
		embedErr     error
		allowedBooks map[int]bool
		filterErr    error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		bm25Resp, bm25Err = s.Store.SearchPages(ctx, bm25Req)
	}()
	go func() {
		defer wg.Done()
		queryVec, embedErr = s.Embedder.EmbedQuery(ctx, req.Query)
	}()
	if hasMetaFilter {
		wg.Add(1)
		go func() {
			defer wg.Done()
			allowedBooks, filterErr = s.Store.MatchingBookSet(ctx, store.BookFilter{
				AuthorID:   req.AuthorID,
				Category:   req.Category,
				Madhhab:    req.Madhhab,
				DeathAHMin: req.DeathAHMin,
				DeathAHMax: req.DeathAHMax,
			})
		}()
	}
	wg.Wait()

	if bm25Err != nil {
		return HybridResponse{}, bm25Err
	}
	if embedErr != nil {
		return HybridResponse{}, fmt.Errorf("embedder query: %w", embedErr)
	}
	if filterErr != nil {
		return HybridResponse{}, fmt.Errorf("resolve scholarly filter parity: %w", filterErr)
	}

	var vecHits []VectorHit
	if !(hasMetaFilter && len(allowedBooks) == 0) {
		var vecErr error
		vecHits, vecErr = s.Backend.SearchVector(ctx, queryVec, VectorFilter{
			BookID:         resolvedBookID,
			DeathAHMin:     req.DeathAHMin,
			DeathAHMax:     req.DeathAHMax,
			AllowedBookIDs: allowedBooks,
		}, candLimit)
		if vecErr != nil {
			return HybridResponse{}, fmt.Errorf("vector search (%s): %w", s.Backend.Name(), vecErr)
		}
	}

	bm25Docs := make([]RankedDoc, 0, len(bm25Resp.Hits))
	for _, h := range bm25Resp.Hits {
		bm25Docs = append(bm25Docs, RankedDoc{
			PointID:      h.PointID,
			CanonicalURI: h.CanonicalURI,
			Kind:         h.Kind,
			BookID:       h.BookID,
			ShamelaID:    h.ShamelaID,
			Title:        h.Title,
			Author:       h.Author,
			AuthorID:     h.AuthorID,
			DeathAH:      h.DeathAH,
			Category:     h.Category,
			Madhhab:      h.Madhhab,
			Vol:          h.Vol,
			Page:         h.Page,
			Surah:        h.Surah,
			Ayah:         h.Ayah,
			Snippet:      h.Snippet,
			Score:        h.BM25Score,
		})
	}

	denseDocs := make([]RankedDoc, 0, len(vecHits))
	for _, v := range vecHits {
		kind := "book"
		var surah, ayah int
		if ref, err := canonical.ParseURI(v.CanonicalURI); err == nil && ref.Kind == canonical.KindQuran {
			kind = "quran"
			surah = ref.Surah
			ayah = ref.Ayah
		}
		if kind == "quran" && (!req.IncludeQuran || resolvedBookID > 0 || hasMetaFilter) {
			continue
		}
		if kind == "book" && resolvedBookID > 0 && v.BookID != resolvedBookID {
			continue
		}
		if kind == "book" && hasMetaFilter && !allowedBooks[v.BookID] {
			continue
		}
		denseDocs = append(denseDocs, RankedDoc{
			PointID:      v.PointID,
			CanonicalURI: v.CanonicalURI,
			Kind:         kind,
			BookID:       v.BookID,
			Title:        v.Title,
			Author:       v.Author,
			DeathAH:      v.DeathAH,
			Vol:          v.Vol,
			Page:         v.Page,
			Surah:        surah,
			Ayah:         ayah,
			Snippet:      v.Snippet,
			Score:        v.Score,
		})
	}

	fused := FuseRRF(bm25Docs, denseDocs, rrfK, limit+offset)
	if offset >= len(fused) {
		fused = []FusedHit{}
	} else {
		fused = fused[offset:]
		if len(fused) > limit {
			fused = fused[:limit]
		}
	}

	var missingURIs []string
	for _, h := range fused {
		if h.CanonicalURI == "" {
			continue
		}
		if h.Snippet == "" || h.Title == "" || h.Category == "" || (h.Kind == "book" && h.Madhhab == "") {
			missingURIs = append(missingURIs, h.CanonicalURI)
		}
	}
	if len(missingURIs) > 0 {
		hydrated, err := s.Store.HydrateHitsByURI(ctx, missingURIs)
		if err != nil {
			return HybridResponse{}, fmt.Errorf("hydrate hybrid hits: %w", err)
		}
		for i := range fused {
			hyd, ok := hydrated[fused[i].CanonicalURI]
			if !ok {
				continue
			}
			if fused[i].Snippet == "" {
				fused[i].Snippet = hyd.Snippet
			}
			if fused[i].Title == "" {
				fused[i].Title = hyd.Title
			}
			if fused[i].Author == "" {
				fused[i].Author = hyd.Author
			}
			if fused[i].AuthorID == 0 {
				fused[i].AuthorID = hyd.AuthorID
			}
			if fused[i].DeathAH == 0 {
				fused[i].DeathAH = hyd.DeathAH
			}
			if fused[i].Category == "" {
				fused[i].Category = hyd.Category
			}
			if fused[i].Madhhab == "" {
				fused[i].Madhhab = hyd.Madhhab
			}
			if fused[i].ShamelaID == 0 {
				fused[i].ShamelaID = hyd.ShamelaID
			}
			if fused[i].PointID == "" {
				fused[i].PointID = hyd.PointID
			}
		}
	}

	return HybridResponse{
		Query:      req.Query,
		FTSQuery:   bm25Resp.FTSQuery,
		SchemaMode: bm25Resp.SchemaMode,
		HybridUsed: true,
		Backend:    s.Backend.Name(),
		RRFK:       rrfK,
		Limit:      limit,
		Offset:     offset,
		Count:      len(fused),
		Hits:       fused,
	}, nil
}

// FuseRRF merges ranked BM25 and dense candidates using Reciprocal Rank Fusion:
//
//	RRF(d) = sum_{r in rankings} 1 / (k + rank_r(d))
func FuseRRF(bm25, dense []RankedDoc, k float64, limit int) []FusedHit {
	if k <= 0 || math.IsNaN(k) || math.IsInf(k, 0) {
		k = DefaultRRFK
	}
	if limit <= 0 {
		limit = 20
	}

	entries := make(map[string]*FusedHit, len(bm25)+len(dense))
	uriIndex := make(map[string]string, len(bm25)+len(dense))

	resolveKey := func(d RankedDoc) string {
		if d.PointID != "" {
			if prev, ok := uriIndex[d.CanonicalURI]; ok && d.CanonicalURI != "" {
				return prev
			}
			return "pid:" + d.PointID
		}
		if d.CanonicalURI != "" {
			if prev, ok := uriIndex[d.CanonicalURI]; ok {
				return prev
			}
			return "uri:" + d.CanonicalURI
		}
		return ""
	}

	rankIdx := 0
	for _, d := range bm25 {
		if math.IsNaN(d.Score) || math.IsInf(d.Score, 0) {
			continue
		}
		key := resolveKey(d)
		if key == "" {
			continue
		}
		rankIdx++
		if d.CanonicalURI != "" {
			uriIndex[d.CanonicalURI] = key
		}
		entry, ok := entries[key]
		if !ok {
			entry = &FusedHit{
				SearchHit: store.SearchHit{
					CanonicalURI: d.CanonicalURI,
					Kind:         d.Kind,
					PointID:      d.PointID,
					BookID:       d.BookID,
					ShamelaID:    d.ShamelaID,
					Title:        d.Title,
					Author:       d.Author,
					AuthorID:     d.AuthorID,
					DeathAH:      d.DeathAH,
					Category:     d.Category,
					Madhhab:      d.Madhhab,
					Vol:          d.Vol,
					Page:         d.Page,
					Surah:        d.Surah,
					Ayah:         d.Ayah,
					Snippet:      d.Snippet,
					BM25Score:    d.Score,
				},
			}
			entries[key] = entry
		}
		if entry.BM25Rank == 0 {
			entry.BM25Rank = rankIdx
			entry.BM25Score = d.Score
			entry.RRFScore += 1.0 / (k + float64(rankIdx))
		}
	}

	rankIdx = 0
	for _, d := range dense {
		if math.IsNaN(d.Score) || math.IsInf(d.Score, 0) {
			continue
		}
		key := resolveKey(d)
		if key == "" {
			continue
		}
		rankIdx++
		if d.CanonicalURI != "" {
			if _, exists := uriIndex[d.CanonicalURI]; !exists {
				uriIndex[d.CanonicalURI] = key
			}
		}
		entry, ok := entries[key]
		if !ok {
			entry = &FusedHit{
				SearchHit: store.SearchHit{
					CanonicalURI: d.CanonicalURI,
					Kind:         d.Kind,
					PointID:      d.PointID,
					BookID:       d.BookID,
					ShamelaID:    d.ShamelaID,
					Title:        d.Title,
					Author:       d.Author,
					AuthorID:     d.AuthorID,
					DeathAH:      d.DeathAH,
					Category:     d.Category,
					Madhhab:      d.Madhhab,
					Vol:          d.Vol,
					Page:         d.Page,
					Surah:        d.Surah,
					Ayah:         d.Ayah,
					Snippet:      d.Snippet,
				},
			}
			entries[key] = entry
		} else {
			if entry.Snippet == "" && d.Snippet != "" {
				entry.Snippet = d.Snippet
			}
			if entry.PointID == "" && d.PointID != "" {
				entry.PointID = d.PointID
			}
		}
		if entry.DenseRank == 0 {
			entry.DenseRank = rankIdx
			entry.DenseScore = d.Score
			entry.RRFScore += 1.0 / (k + float64(rankIdx))
		}
	}

	out := make([]FusedHit, 0, len(entries))
	for _, e := range entries {
		out = append(out, *e)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].RRFScore != out[j].RRFScore {
			return out[i].RRFScore > out[j].RRFScore
		}
		if out[i].BM25Rank != out[j].BM25Rank {
			if out[i].BM25Rank == 0 {
				return false
			}
			if out[j].BM25Rank == 0 {
				return true
			}
			return out[i].BM25Rank < out[j].BM25Rank
		}
		return out[i].CanonicalURI < out[j].CanonicalURI
	})

	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
