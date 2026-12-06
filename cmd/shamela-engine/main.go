package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
	"github.com/ridloabelian/shamela-engine/internal/httpapi"
	"github.com/ridloabelian/shamela-engine/internal/hybrid"
	"github.com/ridloabelian/shamela-engine/internal/mcpserver"
	"github.com/ridloabelian/shamela-engine/internal/pack"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

var version = "v0.2.0"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return fmt.Errorf("missing command")
	}

	switch args[0] {
	case "help", "-h", "--help":
		printUsage(stdout)
		return nil
	case "version", "--version", "-v":
		_, err := fmt.Fprintf(stdout, "shamela-engine %s\n", version)
		return err
	case "pack":
		return runPack(ctx, args[1:], stdout, stderr)
	case "search":
		return runSearch(ctx, args[1:], stdout, stderr)
	case "page":
		return runPage(ctx, args[1:], stdout, stderr)
	case "quran":
		return runQuran(ctx, args[1:], stdout, stderr)
	case "books":
		return runBooks(ctx, args[1:], stdout, stderr)
	case "authors":
		return runAuthors(ctx, args[1:], stdout, stderr)
	case "categories":
		return runCategories(ctx, args[1:], stdout, stderr)
	case "health":
		return runHealth(ctx, args[1:], stdout, stderr)
	case "cite":
		return runCite(ctx, args[1:], stdout, stderr)
	case "mcp":
		return runMCP(ctx, args[1:], stdout, stderr)
	case "serve":
		return runServe(ctx, args[1:], stderr)
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `shamela-engine - Headless Cross-Platform Shamela Search Engine & MCP Server

Usage:
  shamela-engine pack list [--manifest path] [--json]
  shamela-engine pack pull [<pack>] [--books id1,id2] [--out path] [--with-quran] [--resume] [--cache-dir path] [--manifest path] [--json]
  shamela-engine search <query> [--db path] [--book N] [--author N] [--category S] [--madhhab S]
                                [--death-min N] [--death-max N] [--with-quran] [--no-stem]
                                [--hybrid] [--vector-index path] [--qdrant-url url] [--embed-url url]
                                [--limit N] [--offset N] [--json]
  shamela-engine page <book_id> <page> [--vol N] [--context N] [--db path] [--json]
  shamela-engine quran <surah:ayah | surah ayah | surah:start-end> [--uri quran:S:A] [--end N] [--context N] [--db path] [--json]
  shamela-engine books [--q S] [--author N] [--category S] [--madhhab S] [--death-min N] [--death-max N] [--century N] [--limit N] [--offset N] [--db path] [--json]
  shamela-engine authors [--q S] [--death-min N] [--death-max N] [--limit N] [--offset N] [--db path] [--json]
  shamela-engine categories [--db path] [--json]
  shamela-engine health [--db path] [--json]
  shamela-engine cite <book_id> <page> [--vol N] [--style arabic|academic|markdown] [--db path] [--json]
  shamela-engine mcp [--db path] [--transport stdio|http] [--listen 127.0.0.1:8091] [--endpoint /mcp] [--hybrid ...]
  shamela-engine serve [--db path] [--listen :8090] [--with-mcp] [--mcp-endpoint /mcp] [--cors-origin origin] [--hybrid ...]
  shamela-engine version
`)
}

func defaultDBPath() string {
	if v := strings.TrimSpace(os.Getenv("SHAMELA_DB")); v != "" {
		return v
	}
	return "shamela.db"
}

type hybridFlags struct {
	enabled          bool
	vectorIndexPath  string
	qdrantURL        string
	qdrantCollection string
	qdrantAPIKey     string
	embedURL         string
	embedModel       string
	embedAPIKey      string
	rrfK             float64
	candidateLimit   int
}

func registerHybridFlags(fs *flag.FlagSet, hf *hybridFlags) {
	fs.BoolVar(&hf.enabled, "hybrid", false, "Enable BM25 + dense vector Reciprocal Rank Fusion")
	fs.StringVar(&hf.vectorIndexPath, "vector-index", os.Getenv("SHAMELA_VECTOR_INDEX"), "Path to local int8 .svec vector index")
	fs.StringVar(&hf.qdrantURL, "qdrant-url", os.Getenv("SHAMELA_QDRANT_URL"), "Qdrant HTTP base URL (e.g. http://127.0.0.1:6333)")
	fs.StringVar(&hf.qdrantCollection, "qdrant-collection", envOr("SHAMELA_QDRANT_COLLECTION", "shamela"), "Qdrant collection name")
	fs.StringVar(&hf.qdrantAPIKey, "qdrant-api-key", os.Getenv("SHAMELA_QDRANT_API_KEY"), "Qdrant API key")
	fs.StringVar(&hf.embedURL, "embed-url", os.Getenv("SHAMELA_EMBED_URL"), "Embedding API URL (/embed, /v1/embeddings, or /api/embeddings)")
	fs.StringVar(&hf.embedModel, "embed-model", envOr("SHAMELA_EMBED_MODEL", "intfloat/multilingual-e5-base"), "Embedding model name")
	fs.StringVar(&hf.embedAPIKey, "embed-api-key", os.Getenv("SHAMELA_EMBED_API_KEY"), "Embedding API bearer token")
	fs.Float64Var(&hf.rrfK, "rrf-k", hybrid.DefaultRRFK, "RRF smoothing constant k")
	fs.IntVar(&hf.candidateLimit, "hybrid-candidates", 150, "Per-retriever candidate depth before RRF fusion")
}

func buildSearcher(st *store.Store, hf hybridFlags) (*hybrid.Searcher, error) {
	s := &hybrid.Searcher{
		Store: st,
		Config: hybrid.Config{
			Enabled:        hf.enabled,
			RRFK:           hf.rrfK,
			CandidateLimit: hf.candidateLimit,
		},
	}
	if !hf.enabled {
		return s, nil
	}
	if strings.TrimSpace(hf.embedURL) == "" {
		return nil, fmt.Errorf("--hybrid requires --embed-url (or SHAMELA_EMBED_URL)")
	}
	s.Embedder = hybrid.NewHTTPEmbedder(hf.embedURL, hf.embedModel, hf.embedAPIKey, strings.Contains(strings.ToLower(hf.embedModel), "e5"))

	switch {
	case strings.TrimSpace(hf.vectorIndexPath) != "":
		b, err := hybrid.OpenLocalInt8(hf.vectorIndexPath)
		if err != nil {
			return nil, fmt.Errorf("open vector index: %w", err)
		}
		s.Backend = b
	case strings.TrimSpace(hf.qdrantURL) != "":
		s.Backend = hybrid.NewQdrantBackend(hf.qdrantURL, hf.qdrantCollection, hf.qdrantAPIKey)
	default:
		return nil, fmt.Errorf("--hybrid requires --vector-index or --qdrant-url")
	}
	return s, nil
}

func runPack(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("pack subcommand required: list or pull")
	}
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("pack list", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var manifestPath string
		var jsonOut bool
		fs.StringVar(&manifestPath, "manifest", "", "Optional custom packs/manifest.json path")
		fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
		if err := fs.Parse(reorderArgs(args[1:], map[string]bool{"json": true})); err != nil {
			return err
		}
		m, err := pack.LoadManifest(manifestPath)
		if err != nil {
			return err
		}
		if jsonOut {
			return writeJSONOut(stdout, m.Packs)
		}
		for _, p := range m.Packs {
			sizeMB := float64(p.DownloadBytes) / (1024 * 1024)
			fmt.Fprintf(stdout, "%-15s  books=%-5d  download=%7.2f MiB  source=%s  (%s)\n",
				p.Name, p.BookCount, sizeMB, p.SourceRepo, p.Title)
		}
		return nil

	case "pull":
		fs := flag.NewFlagSet("pack pull", flag.ContinueOnError)
		fs.SetOutput(stderr)
		var outPath, manifestPath, cacheDir, booksCSV string
		var withQuran, resume, jsonOut bool
		fs.StringVar(&outPath, "out", defaultDBPath(), "Target SQLite database file path")
		fs.StringVar(&manifestPath, "manifest", "", "Optional custom packs/manifest.json path")
		fs.StringVar(&cacheDir, "cache-dir", "", "Optional directory to cache split .zst parts")
		fs.StringVar(&booksCSV, "books", "", "Optional comma-separated Shamela book IDs to pull selectively")
		fs.BoolVar(&withQuran, "with-quran", false, "Also pull standalone 6,236 Quran verses (_meta/quran_verses.jsonl)")
		fs.BoolVar(&resume, "resume", true, "Skip already-ingested books or verified cached parts")
		fs.BoolVar(&jsonOut, "json", false, "Emit JSON summary output")
		boolFlags := map[string]bool{"with-quran": true, "resume": true, "json": true}
		if err := fs.Parse(reorderArgs(args[1:], boolFlags)); err != nil {
			return err
		}
		bookIDs, err := parseIntCSV(booksCSV)
		if err != nil {
			return fmt.Errorf("invalid --books list: %w", err)
		}
		if len(bookIDs) == 0 && fs.NArg() < 1 {
			return fmt.Errorf("usage: shamela-engine pack pull [<pack>] [--books id1,id2] [--out shamela.db]")
		}
		var packName string
		if fs.NArg() > 0 {
			packName = fs.Arg(0)
		}
		prog := stdout
		if jsonOut {
			prog = stderr
		}
		res, err := pack.Pull(ctx, pack.PullOptions{
			PackName:     packName,
			BookIDs:      bookIDs,
			OutDBPath:    outPath,
			ManifestPath: manifestPath,
			WithQuran:    withQuran,
			Resume:       resume,
			CacheDir:     cacheDir,
			UserAgent:    "shamela-engine/" + version,
			Progress:     prog,
		})
		if err != nil {
			return err
		}
		if jsonOut {
			return writeJSONOut(stdout, res)
		}
		fmt.Fprintf(stdout, "pack %q ready at %s (books=%d skipped=%d pages=%d quran=%d quran_skipped=%v)\n",
			res.Pack, res.OutDBPath, res.BooksLoaded, res.BooksSkipped, res.PagesLoaded, res.QuranLoaded, res.QuranSkipped)
		return nil

	default:
		return fmt.Errorf("unknown pack subcommand %q (expected list or pull)", args[0])
	}
}

func runSearch(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, category, madhhab string
	var bookID, authorID, deathMin, deathMax, limit, offset int
	var withQuran, noStem, jsonOut bool
	var hf hybridFlags

	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.IntVar(&bookID, "book", 0, "Filter by book_id (or shamela_id)")
	fs.IntVar(&authorID, "author", 0, "Filter by author_id")
	fs.StringVar(&category, "category", "", "Filter by category name or ID")
	fs.StringVar(&madhhab, "madhhab", "", "Filter by madhhab/discipline (hanafi, maliki, shafii, hanbali, tafsir, hadith, aqeedah)")
	fs.IntVar(&deathMin, "death-min", 0, "Minimum author death year AH")
	fs.IntVar(&deathMax, "death-max", 0, "Maximum author death year AH")
	fs.BoolVar(&withQuran, "with-quran", false, "Include Quran verses in search results")
	fs.BoolVar(&noStem, "no-stem", false, "Disable Arabic light morphological stemming")
	fs.IntVar(&limit, "limit", 20, "Maximum hits to return")
	fs.IntVar(&offset, "offset", 0, "Pagination offset")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	registerHybridFlags(fs, &hf)

	boolFlags := map[string]bool{"with-quran": true, "no-stem": true, "json": true, "hybrid": true}
	if err := fs.Parse(reorderArgs(args, boolFlags)); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return fmt.Errorf("usage: shamela-engine search <query> [flags]")
	}
	query := strings.Join(fs.Args(), " ")

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	searcher, err := buildSearcher(st, hf)
	if err != nil {
		return err
	}
	stem := !noStem
	resp, err := searcher.Search(ctx, store.SearchRequest{
		Query:        query,
		BookID:       bookID,
		AuthorID:     authorID,
		Category:     category,
		Madhhab:      madhhab,
		DeathAHMin:   deathMin,
		DeathAHMax:   deathMax,
		IncludeQuran: withQuran,
		Limit:        limit,
		Offset:       offset,
		Stem:         &stem,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, resp)
	}
	fmt.Fprintf(stdout, "Query: %s  (hits=%d, hybrid=%v, schema=%s)\n", resp.Query, resp.Count, resp.HybridUsed, resp.SchemaMode)
	for i, h := range resp.Hits {
		fmt.Fprintf(stdout, "[%d] %s | %s (%s) | score=%.4f\n    %s\n",
			i+1, h.CanonicalURI, h.Title, h.Author, h.RRFScore, h.Snippet)
	}
	return nil
}

func runPage(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("page", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath string
	var vol, ctxWin int
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.IntVar(&vol, "vol", 0, "1-based volume number")
	fs.IntVar(&ctxWin, "context", 1, "Surrounding context pages before/after")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("usage: shamela-engine page <book_id> <page> [--vol N] [--context N]")
	}
	bookID, err1 := strconv.Atoi(fs.Arg(0))
	pageNum, err2 := strconv.Atoi(fs.Arg(1))
	if err1 != nil || err2 != nil {
		return fmt.Errorf("book_id and page must be integers")
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := st.GetPage(ctx, bookID, vol, pageNum, ctxWin)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "URI: %s | %s (%s)\n", res.CanonicalURI, res.Page.Title, res.Page.Author)
	if len(res.TOCBreadcrumb) > 0 {
		fmt.Fprintf(stdout, "TOC: %s\n", strings.Join(res.TOCBreadcrumb, " > "))
	}
	for _, p := range res.PrevPages {
		fmt.Fprintf(stdout, "\n--- [prev %s] ---\n%s\n", p.CanonicalURI, p.Body)
	}
	fmt.Fprintf(stdout, "\n=== [%s] ===\n%s\n", res.CanonicalURI, res.Page.Body)
	for _, p := range res.NextPages {
		fmt.Fprintf(stdout, "\n--- [next %s] ---\n%s\n", p.CanonicalURI, p.Body)
	}
	return nil
}

func runQuran(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("quran", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, uri string
	var endAyah, ctxWin int
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.StringVar(&uri, "uri", "", "Optional canonical Quran URI (quran:<surah>:<ayah>)")
	fs.IntVar(&endAyah, "end", 0, "Optional ending ayah number for a verse range")
	fs.IntVar(&ctxWin, "context", 1, "Surrounding context ayahs before/after")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	var surah, ayah int
	switch {
	case strings.TrimSpace(uri) != "":
		ref, err := canonical.ParseURI(uri)
		if err != nil {
			return err
		}
		if ref.Kind != canonical.KindQuran {
			return fmt.Errorf("expected quran URI, got %q", uri)
		}
		surah, ayah = ref.Surah, ref.Ayah
	case fs.NArg() == 0:
		return fmt.Errorf("usage: shamela-engine quran <surah:ayah | surah ayah | surah:start-end> [--end N] [--context N]")
	case strings.Contains(fs.Arg(0), ":"):
		parts := strings.SplitN(fs.Arg(0), ":", 2)
		sNum, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			return fmt.Errorf("invalid surah in %q", fs.Arg(0))
		}
		surah = sNum
		right := strings.TrimSpace(parts[1])
		if strings.Contains(right, "-") {
			bounds := strings.SplitN(right, "-", 2)
			aStart, err1 := strconv.Atoi(strings.TrimSpace(bounds[0]))
			aEnd, err2 := strconv.Atoi(strings.TrimSpace(bounds[1]))
			if err1 != nil || err2 != nil {
				return fmt.Errorf("invalid ayah range in %q", fs.Arg(0))
			}
			ayah = aStart
			if endAyah == 0 {
				endAyah = aEnd
			}
		} else {
			aNum, err := strconv.Atoi(right)
			if err != nil {
				return fmt.Errorf("invalid ayah in %q", fs.Arg(0))
			}
			ayah = aNum
		}
	case fs.NArg() >= 2:
		sNum, err1 := strconv.Atoi(fs.Arg(0))
		aNum, err2 := strconv.Atoi(fs.Arg(1))
		if err1 != nil || err2 != nil {
			return fmt.Errorf("surah and ayah must be integers")
		}
		surah, ayah = sNum, aNum
	default:
		sNum, err := strconv.Atoi(fs.Arg(0))
		if err != nil {
			return fmt.Errorf("surah must be an integer")
		}
		surah, ayah = sNum, 1
		if endAyah == 0 {
			endAyah = 10
		}
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	if endAyah > 0 {
		surahName, _, ok := canonical.SurahInfo(surah)
		if !ok {
			return fmt.Errorf("invalid surah %d (expected 1..114)", surah)
		}
		verses, err := st.GetQuranRange(ctx, surah, ayah, endAyah)
		if err != nil {
			return err
		}
		if jsonOut {
			return writeJSONOut(stdout, map[string]any{
				"surah":         surah,
				"surah_name_ar": surahName,
				"count":         len(verses),
				"verses":        verses,
			})
		}
		fmt.Fprintf(stdout, "سورة %s (%d:%d-%d)\n", surahName, surah, verses[0].Ayah, verses[len(verses)-1].Ayah)
		for _, v := range verses {
			text := v.Uthmani
			if text == "" {
				text = v.Body
			}
			fmt.Fprintf(stdout, "[%s] %s\n", v.CanonicalURI, text)
		}
		return nil
	}

	res, err := st.GetQuranVerse(ctx, surah, ayah, ctxWin)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, res)
	}
	fmt.Fprintf(stdout, "URI: %s | سورة %s (%d:%d)\n", res.CanonicalURI, res.Verse.SurahNameAr, res.Verse.Surah, res.Verse.Ayah)
	for _, v := range res.PrevVerses {
		fmt.Fprintf(stdout, "\n--- [prev %s] ---\n%s\n", v.CanonicalURI, quranDisplayText(v))
	}
	fmt.Fprintf(stdout, "\n=== [%s] ===\n%s\n", res.CanonicalURI, quranDisplayText(res.Verse))
	for _, v := range res.NextVerses {
		fmt.Fprintf(stdout, "\n--- [next %s] ---\n%s\n", v.CanonicalURI, quranDisplayText(v))
	}
	return nil
}

func quranDisplayText(v store.QuranVerseRecord) string {
	if v.Uthmani != "" {
		return v.Uthmani
	}
	return v.Body
}

func runBooks(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("books", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, query, category, madhhab string
	var authorID, deathMin, deathMax, century, limit, offset int
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.StringVar(&query, "q", "", "Filter by title or author substring")
	fs.IntVar(&authorID, "author", 0, "Filter by author_id")
	fs.StringVar(&category, "category", "", "Filter by category name or ID")
	fs.StringVar(&madhhab, "madhhab", "", "Filter by madhhab/discipline")
	fs.IntVar(&deathMin, "death-min", 0, "Minimum author death year AH")
	fs.IntVar(&deathMax, "death-max", 0, "Maximum author death year AH")
	fs.IntVar(&century, "century", 0, "Filter by Hijri century (e.g. 4 for 301-400 AH)")
	fs.IntVar(&limit, "limit", 20, "Maximum books to return")
	fs.IntVar(&offset, "offset", 0, "Pagination offset")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	books, err := st.SearchBooks(ctx, store.BookFilter{
		Query:      query,
		AuthorID:   authorID,
		Category:   category,
		Madhhab:    madhhab,
		DeathAHMin: deathMin,
		DeathAHMax: deathMax,
		CenturyAH:  century,
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, map[string]any{"count": len(books), "books": books})
	}
	for _, b := range books {
		fmt.Fprintf(stdout, "[%d] %s | %s | %s (ت %d هـ) | madhhab=%s\n",
			b.BookID, b.CanonicalURI, b.Title, b.Author, b.DeathAH, b.Madhhab)
	}
	return nil
}

func runAuthors(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("authors", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, query string
	var deathMin, deathMax, limit, offset int
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.StringVar(&query, "q", "", "Filter by author name")
	fs.IntVar(&deathMin, "death-min", 0, "Minimum Hijri death year")
	fs.IntVar(&deathMax, "death-max", 0, "Maximum Hijri death year")
	fs.IntVar(&limit, "limit", 20, "Maximum authors to return")
	fs.IntVar(&offset, "offset", 0, "Pagination offset")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	authors, err := st.SearchAuthors(ctx, store.AuthorFilter{
		Query:      query,
		DeathAHMin: deathMin,
		DeathAHMax: deathMax,
		Limit:      limit,
		Offset:     offset,
	})
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, map[string]any{"count": len(authors), "authors": authors})
	}
	for _, a := range authors {
		fmt.Fprintf(stdout, "[%d] %s (ت %d هـ) | books=%d\n",
			a.AuthorID, a.Name, a.DeathAH, a.BookCount)
	}
	return nil
}

func runCategories(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("categories", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath string
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	cats, err := st.ListCategories(ctx)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, map[string]any{"count": len(cats), "categories": cats})
	}
	for _, c := range cats {
		fmt.Fprintf(stdout, "[%d] %s | madhhab=%s | books=%d\n",
			c.CategoryID, c.Name, c.Madhhab, c.BookCount)
	}
	return nil
}

func runHealth(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("health", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath string
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	h, err := st.Health(ctx)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, h)
	}
	fmt.Fprintf(stdout, "status=%s schema=%s size=%.2f MiB books=%d pages=%d authors=%d categories=%d quran=%d fts5_ready=%v\n",
		h.Status, h.SchemaMode, h.DBSizeMB, h.Books, h.Pages, h.Authors, h.Categories, h.QuranCount, h.FTS5Ready)
	return nil
}

func runCite(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("cite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, style, uri string
	var vol int
	var jsonOut bool
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.IntVar(&vol, "vol", 1, "1-based volume number")
	fs.StringVar(&style, "style", "arabic", "Citation style: arabic, academic, markdown")
	fs.StringVar(&uri, "uri", "", "Optional canonical URI (shamela:... or quran:...)")
	fs.BoolVar(&jsonOut, "json", false, "Emit JSON output")
	if err := fs.Parse(reorderArgs(args, map[string]bool{"json": true})); err != nil {
		return err
	}

	req := store.CiteRequest{URI: uri, Vol: vol, Style: style}
	if uri == "" {
		if fs.NArg() < 2 {
			return fmt.Errorf("usage: shamela-engine cite <book_id> <page> [--vol N] [--style arabic|academic|markdown]")
		}
		bid, err1 := strconv.Atoi(fs.Arg(0))
		pg, err2 := strconv.Atoi(fs.Arg(1))
		if err1 != nil || err2 != nil {
			return fmt.Errorf("book_id and page must be integers")
		}
		req.BookID = bid
		req.Page = pg
	}

	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := st.FormatCitation(ctx, req)
	if err != nil {
		return err
	}
	if jsonOut {
		return writeJSONOut(stdout, res)
	}
	_, err = fmt.Fprintln(stdout, res.Citation)
	return err
}

func runMCP(ctx context.Context, args []string, _ io.Writer, stderr io.Writer) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, transport, listenAddr, endpoint string
	var hf hybridFlags
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.StringVar(&transport, "transport", envOr("MCP_TRANSPORT", "stdio"), "MCP transport: stdio or http")
	fs.StringVar(&listenAddr, "listen", "127.0.0.1:8091", "Listen address when --transport=http")
	fs.StringVar(&endpoint, "endpoint", "/mcp", "Streamable HTTP MCP endpoint path")
	registerHybridFlags(fs, &hf)
	if err := fs.Parse(reorderArgs(args, map[string]bool{"hybrid": true})); err != nil {
		return err
	}

	// Never log operational messages to os.Stdout; stdio MCP owns stdout.
	slogger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	searcher, err := buildSearcher(st, hf)
	if err != nil {
		return err
	}

	srv := mcpserver.NewServer(mcpserver.Dependencies{
		Store:    st,
		Searcher: searcher,
		Version:  version,
	})

	switch strings.ToLower(strings.TrimSpace(transport)) {
	case "stdio":
		slogger.Info("starting shamela-engine mcp", "transport", "stdio", "schema_mode", st.Mode(), "version", version)
		err := srv.Run(ctx, &mcp.StdioTransport{})
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	case "http", "streamable-http":
		h := mcpserver.NewHTTPHandler(srv, endpoint)
		slogger.Info("starting shamela-engine mcp", "transport", "http", "listen", listenAddr, "endpoint", endpoint)
		return serveHTTPGracefully(ctx, listenAddr, h, 0)
	default:
		return fmt.Errorf("unsupported mcp transport %q (expected stdio or http)", transport)
	}
}

func runServe(ctx context.Context, args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbPath, listenAddr, corsOrigin, mcpEndpoint string
	var withMCP bool
	var hf hybridFlags
	fs.StringVar(&dbPath, "db", defaultDBPath(), "Path to shamela-engine SQLite database")
	fs.StringVar(&listenAddr, "listen", ":8090", "HTTP listen address")
	fs.StringVar(&corsOrigin, "cors-origin", os.Getenv("SHAMELA_CORS_ORIGIN"), "CORS Access-Control-Allow-Origin value (e.g. *)")
	fs.BoolVar(&withMCP, "with-mcp", false, "Also mount Streamable HTTP MCP endpoint alongside REST API")
	fs.StringVar(&mcpEndpoint, "mcp-endpoint", "/mcp", "Streamable HTTP MCP endpoint path when --with-mcp is set")
	registerHybridFlags(fs, &hf)
	if err := fs.Parse(reorderArgs(args, map[string]bool{"hybrid": true, "with-mcp": true})); err != nil {
		return err
	}

	slogger := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	st, err := store.Open(dbPath, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer st.Close()

	searcher, err := buildSearcher(st, hf)
	if err != nil {
		return err
	}

	apiOpts := httpapi.Options{
		Store:      st,
		Searcher:   searcher,
		Version:    version,
		CORSOrigin: corsOrigin,
	}
	writeTimeout := 30 * time.Second
	if withMCP {
		mcpSrv := mcpserver.NewServer(mcpserver.Dependencies{
			Store:    st,
			Searcher: searcher,
			Version:  version,
		})
		apiOpts.MCPHandler = mcpserver.NewHTTPHandler(mcpSrv, mcpEndpoint)
		apiOpts.MCPEndpoint = mcpEndpoint
		writeTimeout = 0
	}

	handler := httpapi.NewHandler(apiOpts)
	slogger.Info("starting shamela-engine REST API",
		"listen", listenAddr,
		"schema_mode", st.Mode(),
		"hybrid", hf.enabled,
		"with_mcp", withMCP,
		"mcp_endpoint", mcpEndpoint,
		"cors_origin", corsOrigin,
		"version", version,
	)
	return serveHTTPGracefully(ctx, listenAddr, handler, writeTimeout)
}

func serveHTTPGracefully(ctx context.Context, addr string, handler http.Handler, writeTimeout time.Duration) error {
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	}
}

// reorderArgs moves flags ahead of positional arguments so CLI commands support
// both `search --db x "query"` and `search "query" --db x`.
func reorderArgs(args []string, boolFlags map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if strings.Contains(name, "=") {
				continue
			}
			if !boolFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func writeJSONOut(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func parseIntCSV(raw string) ([]int, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		v, err := strconv.Atoi(p)
		if err != nil || v <= 0 {
			return nil, fmt.Errorf("invalid positive integer %q", p)
		}
		out = append(out, v)
	}
	return out, nil
}
