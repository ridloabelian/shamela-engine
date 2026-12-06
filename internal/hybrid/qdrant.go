package hybrid

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
)

// QdrantBackend queries a remote Qdrant collection over its HTTP REST API
// (compatible with Maktabati/shamela-vectors Qdrant collections).
type QdrantBackend struct {
	BaseURL    string
	Collection string
	APIKey     string
	Client     *http.Client
}

// NewQdrantBackend constructs a Qdrant HTTP client for the given base URL and collection.
func NewQdrantBackend(baseURL, collection, apiKey string) *QdrantBackend {
	return &QdrantBackend{
		BaseURL:    strings.TrimRight(baseURL, "/"),
		Collection: collection,
		APIKey:     apiKey,
		Client:     &http.Client{Timeout: 15 * time.Second},
	}
}

func (q *QdrantBackend) Name() string {
	return "qdrant:" + q.Collection
}

type qdrantSearchReq struct {
	Vector      []float32 `json:"vector"`
	Limit       int       `json:"limit"`
	WithPayload bool      `json:"with_payload"`
	Filter      any       `json:"filter,omitempty"`
}

type qdrantSearchResp struct {
	Status any `json:"status"`
	Result []struct {
		ID      any            `json:"id"`
		Score   float64        `json:"score"`
		Payload map[string]any `json:"payload"`
	} `json:"result"`
}

func (q *QdrantBackend) SearchVector(ctx context.Context, vec []float32, filter VectorFilter, limit int) ([]VectorHit, error) {
	if len(vec) == 0 {
		return nil, fmt.Errorf("query vector is empty")
	}
	if limit <= 0 {
		limit = 150
	}

	fetchLimit := limit
	if filter.BookID == 0 && len(filter.AllowedBookIDs) > 256 {
		fetchLimit = min(limit*4, 1000)
		if fetchLimit < limit {
			fetchLimit = limit
		}
	}

	reqBody := qdrantSearchReq{
		Vector:      vec,
		Limit:       fetchLimit,
		WithPayload: true,
		Filter:      buildQdrantFilter(filter),
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("%s/collections/%s/points/search", q.BaseURL, q.Collection)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if q.APIKey != "" {
		req.Header.Set("api-key", q.APIKey)
	}

	client := q.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("qdrant HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed qdrantSearchResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode qdrant response: %w", err)
	}

	hits := make([]VectorHit, 0, len(parsed.Result))
	for _, r := range parsed.Result {
		if math.IsNaN(r.Score) || math.IsInf(r.Score, 0) {
			continue
		}
		pid := fmt.Sprint(r.ID)
		bookID := payloadInt(r.Payload, "book_id")
		rawPage := payloadStr(r.Payload, "page")
		vol, page, uri, _ := canonical.ParseBM25PageRef(bookID, rawPage)
		death := payloadInt(r.Payload, "death_year")
		if death >= 90000 || death <= 0 {
			death = 0
		}
		hits = append(hits, VectorHit{
			PointID:      pid,
			CanonicalURI: uri,
			BookID:       bookID,
			Vol:          vol,
			Page:         page,
			DeathAH:      death,
			Title:        payloadStr(r.Payload, "title"),
			Author:       payloadStr(r.Payload, "author"),
			Snippet:      payloadStr(r.Payload, "text"),
			Score:        r.Score,
		})
	}
	return hits, nil
}

func buildQdrantFilter(f VectorFilter) map[string]any {
	var must []map[string]any
	if f.BookID > 0 {
		must = append(must, map[string]any{
			"key":   "book_id",
			"match": map[string]any{"value": f.BookID},
		})
	} else if len(f.AllowedBookIDs) > 0 && len(f.AllowedBookIDs) <= 256 {
		ids := make([]int, 0, len(f.AllowedBookIDs))
		for id := range f.AllowedBookIDs {
			ids = append(ids, id)
		}
		sort.Ints(ids)
		must = append(must, map[string]any{
			"key":   "book_id",
			"match": map[string]any{"any": ids},
		})
	}
	if f.DeathAHMin > 0 || f.DeathAHMax > 0 {
		rng := map[string]any{"gt": 0, "lt": 90000}
		if f.DeathAHMin > 0 {
			rng["gte"] = f.DeathAHMin
		}
		if f.DeathAHMax > 0 {
			rng["lte"] = f.DeathAHMax
		}
		must = append(must, map[string]any{
			"key":   "death_year",
			"range": rng,
		})
	}
	if len(must) == 0 {
		return nil
	}
	return map[string]any{"must": must}
}

func payloadStr(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k]; ok && v != nil {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func payloadInt(m map[string]any, k string) int {
	if m == nil {
		return 0
	}
	v, ok := m[k]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

// HTTPEmbedder calls an external embedding endpoint (HuggingFace TEI `/embed`,
// OpenAI-compatible `/v1/embeddings`, or Ollama `/api/embeddings`) to encode
// queries using models such as `intfloat/multilingual-e5-base`.
type HTTPEmbedder struct {
	Endpoint    string
	Model       string
	APIKey      string
	PrefixQuery bool
	Client      *http.Client
}

// NewHTTPEmbedder constructs a query embedder targeting an HTTP embedding API.
func NewHTTPEmbedder(endpoint, model, apiKey string, prefixE5 bool) *HTTPEmbedder {
	return &HTTPEmbedder{
		Endpoint:    strings.TrimRight(endpoint, "/"),
		Model:       model,
		APIKey:      apiKey,
		PrefixQuery: prefixE5,
		Client:      &http.Client{Timeout: 15 * time.Second},
	}
}

func (e *HTTPEmbedder) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	text := strings.TrimSpace(query)
	if text == "" {
		return nil, fmt.Errorf("empty query")
	}
	if e.PrefixQuery && !strings.HasPrefix(text, "query: ") {
		text = "query: " + text
	}

	var payload any
	switch {
	case strings.HasSuffix(e.Endpoint, "/embed"):
		payload = map[string]any{"inputs": text}
	case strings.HasSuffix(e.Endpoint, "/api/embeddings"):
		payload = map[string]any{"model": e.Model, "prompt": text}
	default:
		payload = map[string]any{"model": e.Model, "input": text}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}

	client := e.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embedder HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	// 1) TEI array-of-arrays: [[0.1, 0.2, ...]] or flat [0.1, 0.2, ...]
	var teiNested [][]float32
	if err := json.Unmarshal(body, &teiNested); err == nil && len(teiNested) > 0 && len(teiNested[0]) > 0 {
		return teiNested[0], nil
	}
	var teiFlat []float32
	if err := json.Unmarshal(body, &teiFlat); err == nil && len(teiFlat) > 0 {
		return teiFlat, nil
	}

	// 2) OpenAI /v1/embeddings or Ollama /api/embeddings
	var obj struct {
		Embedding []float32 `json:"embedding"`
		Data      []struct {
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, fmt.Errorf("decode embedding response: %w", err)
	}
	if len(obj.Embedding) > 0 {
		return obj.Embedding, nil
	}
	if len(obj.Data) > 0 && len(obj.Data[0].Embedding) > 0 {
		return obj.Data[0].Embedding, nil
	}
	return nil, fmt.Errorf("embedder returned empty vector")
}
