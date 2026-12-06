package httpapi

import "encoding/json"

func buildOpenAPISpec(version string) []byte {
	spec := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       "shamela-engine REST API",
			"version":     version,
			"description": "Headless Al-Maktaba al-Shamela search engine API powered by pure-Go SQLite FTS5 BM25 + optional RRF hybrid retrieval.",
			"license": map[string]any{
				"name": "MIT",
			},
		},
		"paths": map[string]any{
			"/health": map[string]any{
				"get": map[string]any{
					"summary": "Database, FTS5 readiness, and corpus counts",
					"responses": map[string]any{
						"200": map[string]any{"description": "Engine health status"},
					},
				},
			},
			"/metrics": map[string]any{
				"get": map[string]any{
					"summary": "Prometheus text exposition metrics",
					"responses": map[string]any{
						"200": map[string]any{"description": "Prometheus v0.0.4 metrics"},
					},
				},
			},
			"/v1/search": map[string]any{
				"get": map[string]any{
					"summary": "Search pages with Arabic normalization, light stemming, scholarly filters, and optional RRF hybrid mode",
					"parameters": []map[string]any{
						{"name": "q", "in": "query", "required": true, "schema": map[string]any{"type": "string"}},
						{"name": "book_id", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "author_id", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "category", "in": "query", "schema": map[string]any{"type": "string"}},
						{"name": "madhhab", "in": "query", "schema": map[string]any{"type": "string"}},
						{"name": "death_ah_min", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "death_ah_max", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "include_quran", "in": "query", "schema": map[string]any{"type": "boolean"}},
						{"name": "stem", "in": "query", "schema": map[string]any{"type": "boolean"}},
						{"name": "hybrid", "in": "query", "schema": map[string]any{"type": "boolean"}},
						{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "default": 20}},
						{"name": "offset", "in": "query", "schema": map[string]any{"type": "integer", "default": 0}},
					},
					"responses": map[string]any{
						"200": map[string]any{"description": "Search results with canonical_uri"},
						"400": map[string]any{"description": "Invalid query"},
					},
				},
			},
			"/v1/books": map[string]any{
				"get": map[string]any{
					"summary": "List or filter Shamela books by title, category, madhhab, author, or Hijri death period",
					"parameters": []map[string]any{
						{"name": "q", "in": "query", "schema": map[string]any{"type": "string"}},
						{"name": "author_id", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "category", "in": "query", "schema": map[string]any{"type": "string"}},
						{"name": "madhhab", "in": "query", "schema": map[string]any{"type": "string"}},
						{"name": "death_ah_min", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "death_ah_max", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "century_ah", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer"}},
						{"name": "offset", "in": "query", "schema": map[string]any{"type": "integer"}},
					},
					"responses": map[string]any{"200": map[string]any{"description": "Book summaries"}},
				},
			},
			"/v1/books/{book_id}": map[string]any{
				"get": map[string]any{
					"summary": "Get bibliographic metadata and optional TOC for a book",
					"parameters": []map[string]any{
						{"name": "book_id", "in": "path", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "toc", "in": "query", "schema": map[string]any{"type": "boolean", "default": true}},
					},
					"responses": map[string]any{
						"200": map[string]any{"description": "Book metadata + TOC"},
						"404": map[string]any{"description": "Book not found"},
					},
				},
			},
			"/v1/books/{book_id}/pages/{page}": map[string]any{
				"get": map[string]any{
					"summary": "Read a specific page with surrounding context pages and TOC breadcrumb",
					"parameters": []map[string]any{
						{"name": "book_id", "in": "path", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "page", "in": "path", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "vol", "in": "query", "schema": map[string]any{"type": "integer", "default": 1}},
						{"name": "context", "in": "query", "schema": map[string]any{"type": "integer", "default": 1}},
					},
					"responses": map[string]any{
						"200": map[string]any{"description": "Page and context"},
						"404": map[string]any{"description": "Page not found"},
					},
				},
			},
			"/v1/books/{book_id}/pages": map[string]any{
				"get": map[string]any{
					"summary": "Read a contiguous page range [start..end]",
					"parameters": []map[string]any{
						{"name": "book_id", "in": "path", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "vol", "in": "query", "schema": map[string]any{"type": "integer", "default": 1}},
						{"name": "start", "in": "query", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "end", "in": "query", "schema": map[string]any{"type": "integer"}},
					},
					"responses": map[string]any{"200": map[string]any{"description": "Page range"}},
				},
			},
			"/v1/authors": map[string]any{
				"get": map[string]any{
					"summary":   "Search classical authors and death Hijri dates",
					"responses": map[string]any{"200": map[string]any{"description": "Author list"}},
				},
			},
			"/v1/categories": map[string]any{
				"get": map[string]any{
					"summary":   "List indexed Shamela categories and madhhab mappings",
					"responses": map[string]any{"200": map[string]any{"description": "Category summaries"}},
				},
			},
			"/v1/cite/{book_id}/{page}": map[string]any{
				"get": map[string]any{
					"summary": "Format a scholarly citation with canonical shamela URI",
					"parameters": []map[string]any{
						{"name": "book_id", "in": "path", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "page", "in": "path", "required": true, "schema": map[string]any{"type": "integer"}},
						{"name": "vol", "in": "query", "schema": map[string]any{"type": "integer", "default": 1}},
						{"name": "style", "in": "query", "schema": map[string]any{"type": "string", "enum": []string{"arabic", "academic", "markdown"}}},
					},
					"responses": map[string]any{"200": map[string]any{"description": "Formatted citation"}},
				},
			},
			"/v1/cite": map[string]any{
				"get": map[string]any{
					"summary": "Format citation from any canonical URI (shamela:... or quran:...)",
					"parameters": []map[string]any{
						{"name": "uri", "in": "query", "required": true, "schema": map[string]any{"type": "string"}},
						{"name": "style", "in": "query", "schema": map[string]any{"type": "string", "enum": []string{"arabic", "academic", "markdown"}}},
					},
					"responses": map[string]any{"200": map[string]any{"description": "Formatted citation"}},
				},
			},
			"/v1/quran/{surah}/{ayah}": map[string]any{
				"get": map[string]any{
					"summary": "Read a Quran verse with surrounding context verses",
					"parameters": []map[string]any{
						{"name": "surah", "in": "path", "required": true, "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 114}},
						{"name": "ayah", "in": "path", "required": true, "schema": map[string]any{"type": "integer", "minimum": 1}},
						{"name": "context", "in": "query", "schema": map[string]any{"type": "integer", "default": 1}},
					},
					"responses": map[string]any{
						"200": map[string]any{"description": "Verse and context"},
						"400": map[string]any{"description": "Invalid surah or ayah"},
						"404": map[string]any{"description": "Verse not found"},
					},
				},
			},
			"/v1/quran/{surah}": map[string]any{
				"get": map[string]any{
					"summary": "Read a contiguous range of Quran verses [start..end] within a surah",
					"parameters": []map[string]any{
						{"name": "surah", "in": "path", "required": true, "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 114}},
						{"name": "start", "in": "query", "schema": map[string]any{"type": "integer", "default": 1}},
						{"name": "end", "in": "query", "schema": map[string]any{"type": "integer"}},
					},
					"responses": map[string]any{
						"200": map[string]any{"description": "Quran verse range"},
						"400": map[string]any{"description": "Invalid surah or ayah range"},
						"404": map[string]any{"description": "Verses not found"},
					},
				},
			},
		},
	}
	b, _ := json.MarshalIndent(spec, "", "  ")
	return append(b, '\n')
}
