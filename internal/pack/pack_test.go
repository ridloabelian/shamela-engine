package pack_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/ridloabelian/shamela-engine/internal/pack"
	"github.com/ridloabelian/shamela-engine/internal/store"
	"github.com/ridloabelian/shamela-engine/internal/testutil"
)

func TestEmbeddedManifest(t *testing.T) {
	m, err := pack.LoadManifest("")
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	expected := []string{"mini-smoke", "core-tafsir", "kutub-tisah", "four-madhahib", "full-shamela"}
	for _, name := range expected {
		pk, err := m.Get(name)
		if err != nil {
			t.Fatalf("missing pack %q: %v", name, err)
		}
		if pk.SourceType == pack.SourceHFShamela4JSONL && len(pk.Books) == 0 {
			t.Fatalf("pack %q has no books", name)
		}
		if pk.SourceType == pack.SourceHFZstSQLite && len(pk.ZstParts) != 14 {
			t.Fatalf("pack %q has %d parts, want 14", name, len(pk.ZstParts))
		}
	}
}

func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestPullShamela4JSONLAndResume(t *testing.T) {
	fix := testutil.LoadFixture(t)
	book := fix.Books[2] // 4241 Abi Shuja

	metaBytes, _ := json.Marshal(book.Metadata)
	var tocBuf bytes.Buffer
	for _, tc := range book.TOC {
		line, _ := json.Marshal(tc)
		tocBuf.Write(line)
		tocBuf.WriteByte('\n')
	}
	var pagesBuf bytes.Buffer
	for _, pg := range book.Pages {
		line, _ := json.Marshal(pg)
		pagesBuf.Write(line)
		pagesBuf.WriteByte('\n')
	}
	var qBuf bytes.Buffer
	for _, q := range fix.QuranVerses {
		line, _ := json.Marshal(q)
		qBuf.Write(line)
		qBuf.WriteByte('\n')
	}

	mfBytes, _ := json.Marshal(map[string]any{
		"book_id": book.Metadata.BookID,
		"files": []map[string]any{
			{"path": "book_metadata.json", "sha256": shaHex(metaBytes)},
			{"path": "toc.jsonl", "sha256": shaHex(tocBuf.Bytes())},
			{"path": "pages.jsonl", "sha256": shaHex(pagesBuf.Bytes())},
		},
	})

	var requestCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifest.json"):
			_, _ = w.Write(mfBytes)
		case strings.HasSuffix(r.URL.Path, "/book_metadata.json"):
			_, _ = w.Write(metaBytes)
		case strings.HasSuffix(r.URL.Path, "/toc.jsonl"):
			_, _ = w.Write(tocBuf.Bytes())
		case strings.HasSuffix(r.URL.Path, "/pages.jsonl"):
			_, _ = w.Write(pagesBuf.Bytes())
		case strings.HasSuffix(r.URL.Path, "/_meta/quran_verses.jsonl"):
			_, _ = w.Write(qBuf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	customManifest := map[string]any{
		"version": "0.1.0",
		"datasets": map[string]any{
			"shamela4": map[string]any{
				"repo":            "test/shamela4",
				"resolve_base":    srv.URL,
				"quran_meta_path": "_meta/quran_verses.jsonl",
			},
		},
		"packs": []map[string]any{
			{
				"name":        "mini-smoke",
				"source_type": "hf_shamela4_jsonl",
				"books": []map[string]any{
					{
						"book_id":  book.Metadata.BookID,
						"title_ar": book.Metadata.TitleAr,
						"madhhab":  "shafii",
						"hf_path":  book.HFPath,
					},
				},
			},
		},
	}
	mRaw, _ := json.Marshal(customManifest)
	if err := os.WriteFile(manifestPath, mRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	outDB := filepath.Join(t.TempDir(), "pulled.db")
	res, err := pack.Pull(context.Background(), pack.PullOptions{
		PackName:     "mini-smoke",
		OutDBPath:    outDB,
		ManifestPath: manifestPath,
		WithQuran:    true,
	})
	if err != nil {
		t.Fatalf("Pull: %v", err)
	}
	if res.BooksLoaded != 1 || res.PagesLoaded != len(book.Pages) || res.QuranLoaded != len(fix.QuranVerses) {
		t.Fatalf("unexpected pull result: %+v", res)
	}

	st, err := store.Open(outDB, store.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("open pulled DB: %v", err)
	}
	defer st.Close()

	sr, err := st.SearchPages(context.Background(), store.SearchRequest{Query: "الطهارة", Madhhab: "shafii", IncludeQuran: true})
	if err != nil || sr.Count == 0 {
		t.Fatalf("search pulled DB err=%v count=%d", err, sr.Count)
	}

	// Verify Resume skips both already-ingested books and existing Quran verses without HTTP calls.
	prevReqs := requestCount
	res2, err := pack.Pull(context.Background(), pack.PullOptions{
		PackName:     "mini-smoke",
		OutDBPath:    outDB,
		ManifestPath: manifestPath,
		WithQuran:    true,
		Resume:       true,
	})
	if err != nil {
		t.Fatalf("Pull resume: %v", err)
	}
	if res2.BooksSkipped != 1 || !res2.QuranSkipped || res2.QuranLoaded != 0 || requestCount != prevReqs {
		t.Fatalf("expected resume skip without HTTP calls: res2=%+v reqs=%d->%d", res2, prevReqs, requestCount)
	}
}

func TestPullStreamingPagesChecksumRollback(t *testing.T) {
	fix := testutil.LoadFixture(t)
	book := fix.Books[2]

	metaBytes, _ := json.Marshal(book.Metadata)
	var pagesBuf bytes.Buffer
	for _, pg := range book.Pages {
		line, _ := json.Marshal(pg)
		pagesBuf.Write(line)
		pagesBuf.WriteByte('\n')
	}
	mfBytes, _ := json.Marshal(map[string]any{
		"book_id": book.Metadata.BookID,
		"files": []map[string]any{
			{"path": "book_metadata.json", "sha256": shaHex(metaBytes)},
			{"path": "pages.jsonl", "sha256": strings.Repeat("0", 64)},
		},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifest.json"):
			_, _ = w.Write(mfBytes)
		case strings.HasSuffix(r.URL.Path, "/book_metadata.json"):
			_, _ = w.Write(metaBytes)
		case strings.HasSuffix(r.URL.Path, "/pages.jsonl"):
			_, _ = w.Write(pagesBuf.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	mRaw, _ := json.Marshal(map[string]any{
		"version": "0.1.0",
		"datasets": map[string]any{
			"shamela4": map[string]any{
				"repo":         "test/shamela4",
				"resolve_base": srv.URL,
			},
		},
		"packs": []map[string]any{
			{
				"name":        "mini-smoke",
				"source_type": "hf_shamela4_jsonl",
				"books": []map[string]any{
					{
						"book_id":  book.Metadata.BookID,
						"title_ar": book.Metadata.TitleAr,
						"madhhab":  "shafii",
						"hf_path":  book.HFPath,
					},
				},
			},
		},
	})
	if err := os.WriteFile(manifestPath, mRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	outDB := filepath.Join(t.TempDir(), "rollback.db")
	_, err := pack.Pull(context.Background(), pack.PullOptions{
		PackName:     "mini-smoke",
		OutDBPath:    outDB,
		ManifestPath: manifestPath,
	})
	if err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("expected pages.jsonl sha256 mismatch error, got %v", err)
	}

	st, err := store.Open(outDB, store.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("open DB after rollback: %v", err)
	}
	defer st.Close()
	has, err := st.HasBook(context.Background(), book.Metadata.BookID)
	if err != nil {
		t.Fatalf("HasBook: %v", err)
	}
	if has {
		t.Fatalf("expected book %d rolled back on sha256 mismatch, but HasBook=true", book.Metadata.BookID)
	}
}

func TestPullStreamingZstSQLite(t *testing.T) {
	// Build a valid chunks DB on disk via testutil, read bytes, zstd-compress, and split into 2 parts.
	srcStore := testutil.NewBM25ChunksTestStore(t)
	srcPath := srcStore.Path()
	_ = srcStore.Close()

	rawDB, err := os.ReadFile(srcPath)
	if err != nil {
		t.Fatalf("read source db: %v", err)
	}
	var zbuf bytes.Buffer
	zw, err := zstd.NewWriter(&zbuf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(rawDB); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	compressed := zbuf.Bytes()
	mid := len(compressed) / 2
	partA := compressed[:mid]
	partB := compressed[mid:]

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bm25_shamela.db.zst.aa":
			_, _ = w.Write(partA)
		case "/bm25_shamela.db.zst.ab":
			_, _ = w.Write(partB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	customManifest := map[string]any{
		"version": "0.1.0",
		"datasets": map[string]any{
			"shamela_bm25": map[string]any{
				"repo":         "test/shamela-bm25",
				"resolve_base": srv.URL,
			},
		},
		"packs": []map[string]any{
			{
				"name":        "full-shamela",
				"source_type": "hf_zst_sqlite",
				"zst_parts": []map[string]any{
					{"filename": "bm25_shamela.db.zst.aa", "size": len(partA), "sha256": shaHex(partA)},
					{"filename": "bm25_shamela.db.zst.ab", "size": len(partB), "sha256": shaHex(partB)},
				},
			},
		},
	}
	mRaw, _ := json.Marshal(customManifest)
	if err := os.WriteFile(manifestPath, mRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	outDB := filepath.Join(t.TempDir(), "reconstructed.db")
	res, err := pack.Pull(context.Background(), pack.PullOptions{
		PackName:     "full-shamela",
		OutDBPath:    outDB,
		ManifestPath: manifestPath,
		CacheDir:     filepath.Join(t.TempDir(), "cache"),
	})
	if err != nil {
		t.Fatalf("streaming zst pull: %v", err)
	}
	if res.BooksLoaded != 6 || res.QuranLoaded != 8 {
		t.Fatalf("unexpected zst pull result: %+v", res)
	}

	st, err := store.Open(outDB, store.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatalf("open reconstructed db: %v", err)
	}
	defer st.Close()
	sr, err := st.SearchPages(context.Background(), store.SearchRequest{Query: "الطهارة"})
	if err != nil || sr.Count == 0 {
		t.Fatalf("search reconstructed db err=%v count=%d", err, sr.Count)
	}
}
