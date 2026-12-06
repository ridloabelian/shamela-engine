package pack

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
	"github.com/ridloabelian/shamela-engine/internal/store"
)

const (
	SourceHFShamela4JSONL = "hf_shamela4_jsonl"
	SourceHFZstSQLite     = "hf_zst_sqlite"
	maxJSONLLineBytes     = 16 * 1024 * 1024
)

// PullOptions configures pack downloading and local SQLite ingestion.
type PullOptions struct {
	PackName     string
	BookIDs      []int
	OutDBPath    string
	ManifestPath string
	WithQuran    bool
	Resume       bool
	CacheDir     string
	HFToken      string
	HFAPIBase    string
	UserAgent    string
	HTTPClient   *http.Client
	Progress     io.Writer
}

// PullResult summarizes a completed pack pull operation.
type PullResult struct {
	Pack         string `json:"pack"`
	SourceType   string `json:"source_type"`
	OutDBPath    string `json:"out_db_path"`
	BooksLoaded  int    `json:"books_loaded"`
	BooksSkipped int    `json:"books_skipped"`
	PagesLoaded  int    `json:"pages_loaded"`
	QuranLoaded  int    `json:"quran_loaded"`
	QuranSkipped bool   `json:"quran_skipped,omitempty"`
	BytesCopied  int64  `json:"bytes_copied"`
}

// Pull downloads a pack defined in the manifest and constructs or updates OutDBPath.
func Pull(ctx context.Context, opts PullOptions) (PullResult, error) {
	if strings.TrimSpace(opts.OutDBPath) == "" {
		return PullResult{}, fmt.Errorf("output database path is required")
	}
	manifest, err := LoadManifest(opts.ManifestPath)
	if err != nil {
		return PullResult{}, err
	}
	if opts.Progress == nil {
		opts.Progress = io.Discard
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 10 * time.Minute}
	}
	if opts.HFToken == "" {
		opts.HFToken = strings.TrimSpace(os.Getenv("HF_TOKEN"))
	}
	if strings.TrimSpace(opts.UserAgent) == "" {
		opts.UserAgent = "shamela-engine"
	}

	if len(opts.BookIDs) > 0 {
		pk, err := buildSelectiveBookPack(ctx, manifest, opts)
		if err != nil {
			return PullResult{}, err
		}
		return pullShamela4JSONL(ctx, manifest, pk, opts)
	}

	pk, err := manifest.Get(opts.PackName)
	if err != nil {
		return PullResult{}, err
	}

	switch pk.SourceType {
	case SourceHFShamela4JSONL:
		return pullShamela4JSONL(ctx, manifest, pk, opts)
	case SourceHFZstSQLite:
		return pullFullZstSQLite(ctx, manifest, pk, opts)
	default:
		return PullResult{}, fmt.Errorf("unsupported pack source_type %q", pk.SourceType)
	}
}

func buildSelectiveBookPack(ctx context.Context, manifest *Manifest, opts PullOptions) (*Pack, error) {
	seen := make(map[int]bool, len(opts.BookIDs))
	wantIDs := make([]int, 0, len(opts.BookIDs))
	for _, id := range opts.BookIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			wantIDs = append(wantIDs, id)
		}
	}
	if len(wantIDs) == 0 {
		return nil, fmt.Errorf("specify at least one positive book ID")
	}

	var basePack *Pack
	packName := strings.TrimSpace(opts.PackName)
	if packName != "" {
		var err error
		basePack, err = manifest.Get(packName)
		if err != nil {
			return nil, err
		}
		if basePack.SourceType != SourceHFShamela4JSONL {
			return nil, fmt.Errorf("--books is only supported for JSONL packs or ad-hoc pulls, not %s", basePack.SourceType)
		}
	}

	resolved := make(map[int]BookSpec, len(wantIDs))
	var missing []int
	for _, id := range wantIDs {
		if basePack != nil {
			if b, ok := findBookInSlice(basePack.Books, id); ok {
				resolved[id] = b
				continue
			}
		}
		if b, ok := manifest.FindBookByID(id); ok {
			resolved[id] = b
			continue
		}
		missing = append(missing, id)
	}

	ds := manifest.Datasets["shamela4"]
	repo := strings.TrimSpace(ds.Repo)
	if repo == "" {
		repo = "AuthenticIlm/Shamela4_Full_DB"
	}

	if len(missing) > 0 {
		fmt.Fprintf(opts.Progress, "resolving %d book(s) from %s catalog...\n", len(missing), repo)
		hfBooks, err := resolveHFBooks(ctx, opts, repo, missing)
		if err != nil {
			return nil, err
		}
		for id, b := range hfBooks {
			resolved[id] = b
		}
	}

	var unresolved []int
	books := make([]BookSpec, 0, len(wantIDs))
	for _, id := range wantIDs {
		b, ok := resolved[id]
		if !ok {
			unresolved = append(unresolved, id)
			continue
		}
		books = append(books, b)
	}
	if len(unresolved) > 0 {
		return nil, fmt.Errorf("could not find book ID(s) %v in manifest or %s", unresolved, repo)
	}

	label := packName
	if label == "" {
		label = "custom-books"
	}
	return &Pack{
		Name:       label,
		SourceType: SourceHFShamela4JSONL,
		SourceRepo: repo,
		Books:      books,
	}, nil
}

func findBookInSlice(books []BookSpec, id int) (BookSpec, bool) {
	for _, b := range books {
		if b.BookID == id || (b.ShamelaID > 0 && b.ShamelaID == id) {
			return b, true
		}
	}
	return BookSpec{}, false
}

type hfTreeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

func resolveHFBooks(ctx context.Context, opts PullOptions, repo string, missingIDs []int) (map[int]BookSpec, error) {
	apiBase := strings.TrimRight(strings.TrimSpace(opts.HFAPIBase), "/")
	if apiBase == "" {
		apiBase = "https://huggingface.co/api/datasets"
	}
	rootURL := fmt.Sprintf("%s/%s/tree/main", apiBase, repo)
	rootEntries, err := fetchHFTreeAll(ctx, opts, rootURL)
	if err != nil {
		return nil, fmt.Errorf("list dataset root %s: %w", repo, err)
	}

	var dirs []string
	for _, e := range rootEntries {
		if e.Type == "directory" && e.Path != "" && e.Path != "_meta" {
			dirs = append(dirs, e.Path)
		}
	}
	if len(dirs) == 0 {
		return nil, nil
	}

	remaining := make(map[int]bool, len(missingIDs))
	for _, id := range missingIDs {
		remaining[id] = true
	}
	found := make(map[int]BookSpec, len(missingIDs))

	resolveCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	dirCh := make(chan string, len(dirs))
	for _, d := range dirs {
		dirCh <- d
	}
	close(dirCh)

	workers := min(6, len(dirs))
	var (
		mu       sync.Mutex
		wg       sync.WaitGroup
		firstErr error
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for d := range dirCh {
				if resolveCtx.Err() != nil {
					return
				}
				catURL := buildHFFileURL(fmt.Sprintf("%s/%s/tree/main", apiBase, repo), d)
				entries, err := fetchHFTreeAll(resolveCtx, opts, catURL)
				if err != nil {
					if resolveCtx.Err() == nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = fmt.Errorf("list category %s: %w", d, err)
						}
						mu.Unlock()
					}
					continue
				}
				mu.Lock()
				for _, e := range entries {
					if e.Type != "directory" || e.Path == "" {
						continue
					}
					base := path.Base(e.Path)
					idStr, slug, ok := strings.Cut(base, "__")
					if !ok {
						continue
					}
					id, convErr := strconv.Atoi(idStr)
					if convErr != nil || !remaining[id] {
						continue
					}
					found[id] = BookSpec{
						BookID:  id,
						HFPath:  e.Path,
						TitleAr: strings.ReplaceAll(slug, "-", " "),
					}
					delete(remaining, id)
				}
				done := len(remaining) == 0
				mu.Unlock()
				if done {
					cancel()
					return
				}
			}
		}()
	}
	wg.Wait()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(found) < len(missingIDs) && firstErr != nil {
		return nil, firstErr
	}
	return found, nil
}

func fetchHFTreeAll(ctx context.Context, opts PullOptions, startURL string) ([]hfTreeEntry, error) {
	var all []hfTreeEntry
	curURL := startURL
	for curURL != "" {
		entries, nextURL, err := fetchHFTreePage(ctx, opts, curURL)
		if err != nil {
			return nil, err
		}
		all = append(all, entries...)
		curURL = nextURL
	}
	return all, nil
}

func fetchHFTreePage(ctx context.Context, opts PullOptions, rawURL string) ([]hfTreeEntry, string, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, "", ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		resp, retryable, err := openURLStreamOnce(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, rawURL)
		if err != nil {
			lastErr = err
			if !retryable {
				break
			}
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
		reqURL := resp.Request.URL
		linkHdr := resp.Header.Get("Link")
		_ = resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		var entries []hfTreeEntry
		if err := json.Unmarshal(body, &entries); err != nil {
			return nil, "", fmt.Errorf("decode HF tree %s: %w", rawURL, err)
		}
		nextURL := ""
		if nextRef := parseNextLink(linkHdr); nextRef != "" && reqURL != nil {
			if parsed, err := reqURL.Parse(nextRef); err == nil {
				nextURL = parsed.String()
			}
		}
		return entries, nextURL, nil
	}
	return nil, "", lastErr
}

func parseNextLink(header string) string {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if !strings.Contains(part, `rel="next"`) {
			continue
		}
		start := strings.IndexByte(part, '<')
		end := strings.IndexByte(part, '>')
		if start != -1 && end > start+1 {
			return part[start+1 : end]
		}
	}
	return ""
}

type bookManifest struct {
	BookID int `json:"book_id"`
	Files  []struct {
		Path   string `json:"path"`
		SHA256 string `json:"sha256"`
		Bytes  int64  `json:"bytes"`
		Rows   int    `json:"rows"`
	} `json:"files"`
}

type rawPageRow struct {
	PageID      int    `json:"page_id"`
	BookID      int    `json:"book_id"`
	Part        any    `json:"part"`
	PageNum     int    `json:"page_num"`
	SequenceNum int    `json:"sequence_num"`
	Body        string `json:"body"`
	Footnotes   any    `json:"footnotes"`
}

type rawTOCRow struct {
	TitleID        int    `json:"title_id"`
	BookID         int    `json:"book_id"`
	PageID         int    `json:"page_id"`
	ParentID       *int   `json:"parent_id"`
	ShamelaTitleID int    `json:"shamela_title_id"`
	TitleText      string `json:"title_text"`
}

type rawQuranRow struct {
	ID    int    `json:"id"`
	Body  string `json:"body"`
	Majma string `json:"majma"`
	Amiri string `json:"amiri"`
}

func pullShamela4JSONL(ctx context.Context, manifest *Manifest, pk *Pack, opts PullOptions) (PullResult, error) {
	ds, ok := manifest.Datasets["shamela4"]
	if !ok || ds.ResolveBase == "" {
		return PullResult{}, fmt.Errorf("manifest missing datasets.shamela4.resolve_base")
	}
	baseURL := strings.TrimRight(ds.ResolveBase, "/")

	st, err := store.Open(opts.OutDBPath, store.OpenOptions{CreateIfMissing: true})
	if err != nil {
		return PullResult{}, err
	}
	defer st.Close()

	res := PullResult{
		Pack:       pk.Name,
		SourceType: pk.SourceType,
		OutDBPath:  st.Path(),
	}

	for i, b := range pk.Books {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if opts.Resume {
			exists, err := st.HasBook(ctx, b.BookID)
			if err != nil {
				return res, err
			}
			if exists {
				res.BooksSkipped++
				fmt.Fprintf(opts.Progress, "[%d/%d] skip existing book %d (%s)\n", i+1, len(pk.Books), b.BookID, b.TitleAr)
				continue
			}
		}

		fmt.Fprintf(opts.Progress, "[%d/%d] fetching book %d (%s)...\n", i+1, len(pk.Books), b.BookID, b.TitleAr)

		// Download manifest.json (optional checksums), book_metadata.json, toc.jsonl, and stream pages.jsonl.
		var expectedSHA = make(map[string]string)
		if mfBytes, err := fetchURLBytes(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, buildHFFileURL(baseURL, b.HFPath, "manifest.json")); err == nil {
			res.BytesCopied += int64(len(mfBytes))
			var mf bookManifest
			if json.Unmarshal(mfBytes, &mf) == nil {
				for _, f := range mf.Files {
					if f.SHA256 != "" {
						expectedSHA[f.Path] = strings.ToLower(f.SHA256)
					}
				}
			}
		}

		metaBytes, err := fetchURLBytes(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, buildHFFileURL(baseURL, b.HFPath, "book_metadata.json"))
		if err != nil {
			return res, fmt.Errorf("book %d metadata: %w", b.BookID, err)
		}
		res.BytesCopied += int64(len(metaBytes))
		if err := verifySHA256Bytes("book_metadata.json", metaBytes, expectedSHA["book_metadata.json"]); err != nil {
			return res, fmt.Errorf("book %d: %w", b.BookID, err)
		}
		var bookMeta store.BookInput
		if err := json.Unmarshal(metaBytes, &bookMeta); err != nil {
			return res, fmt.Errorf("decode book %d metadata: %w", b.BookID, err)
		}
		if bookMeta.BookID == 0 {
			bookMeta.BookID = b.BookID
		}
		if b.Madhhab != "" {
			bookMeta.Madhhab = b.Madhhab
		}

		var tocs []store.TOCInput
		tocBytes, tocErr := fetchURLBytes(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, buildHFFileURL(baseURL, b.HFPath, "toc.jsonl"))
		if tocErr == nil {
			res.BytesCopied += int64(len(tocBytes))
			if err := verifySHA256Bytes("toc.jsonl", tocBytes, expectedSHA["toc.jsonl"]); err != nil {
				return res, fmt.Errorf("book %d: %w", b.BookID, err)
			}
			tocs, err = parseTOCJSONL(tocBytes)
			if err != nil {
				return res, fmt.Errorf("book %d toc.jsonl: %w", b.BookID, err)
			}
		}

		pagesLoaded, pageBytes, err := ingestBookPagesStream(ctx, st, opts, baseURL, b, bookMeta, tocs, expectedSHA["pages.jsonl"])
		res.BytesCopied += pageBytes
		if err != nil {
			return res, err
		}
		res.BooksLoaded++
		res.PagesLoaded += pagesLoaded
	}

	if opts.WithQuran && ds.QuranMetaPath != "" {
		if opts.Resume {
			existingQuran, err := st.QuranVerseCount(ctx)
			if err != nil {
				return res, fmt.Errorf("check existing quran verses: %w", err)
			}
			if existingQuran > 0 {
				res.QuranSkipped = true
				fmt.Fprintf(opts.Progress, "skip existing Quran verses (%d)\n", existingQuran)
				return res, nil
			}
		}
		fmt.Fprintf(opts.Progress, "fetching Quran verses (%s)...\n", ds.QuranMetaPath)
		qBytes, err := fetchURLBytes(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, buildHFFileURL(baseURL, ds.QuranMetaPath))
		if err != nil {
			return res, fmt.Errorf("fetch quran verses: %w", err)
		}
		res.BytesCopied += int64(len(qBytes))
		verses, err := parseQuranJSONL(qBytes)
		if err != nil {
			return res, fmt.Errorf("parse quran verses: %w", err)
		}
		if err := st.UpsertQuranVerses(ctx, verses); err != nil {
			return res, fmt.Errorf("ingest quran verses: %w", err)
		}
		res.QuranLoaded = len(verses)
	}

	return res, nil
}

type byteCountWriter int64

func (w *byteCountWriter) Write(p []byte) (int, error) {
	*w += byteCountWriter(len(p))
	return len(p), nil
}

func ingestBookPagesStream(
	ctx context.Context,
	st *store.Store,
	opts PullOptions,
	baseURL string,
	b BookSpec,
	bookMeta store.BookInput,
	tocs []store.TOCInput,
	expectedPagesSHA string,
) (int, int64, error) {
	pagesURL := buildHFFileURL(baseURL, b.HFPath, "pages.jsonl")
	resp, err := openURLStream(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, pagesURL)
	if err != nil {
		return 0, 0, fmt.Errorf("book %d pages.jsonl: %w", b.BookID, err)
	}
	defer resp.Body.Close()

	var bytesRead byteCountWriter
	hasher := sha256.New()
	reader := io.TeeReader(resp.Body, io.MultiWriter(hasher, &bytesRead))

	pagesLoaded, err := st.UpsertBookStream(ctx, bookMeta, tocs, func(emit func(store.PageInput) error) error {
		sc := bufio.NewScanner(reader)
		sc.Buffer(make([]byte, 64*1024), maxJSONLLineBytes)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var r rawPageRow
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				return fmt.Errorf("book %d pages.jsonl: %w", b.BookID, err)
			}
			fn := ""
			if s, ok := r.Footnotes.(string); ok {
				fn = s
			}
			bid := r.BookID
			if bid <= 0 {
				bid = bookMeta.BookID
			}
			if err := emit(store.PageInput{
				PageID:      r.PageID,
				BookID:      bid,
				Vol:         canonical.ParsePart(r.Part),
				PageNum:     r.PageNum,
				SequenceNum: r.SequenceNum,
				Body:        r.Body,
				Footnotes:   fn,
			}); err != nil {
				return fmt.Errorf("ingest book %d: %w", b.BookID, err)
			}
		}
		if err := sc.Err(); err != nil {
			return fmt.Errorf("book %d pages.jsonl: %w", b.BookID, err)
		}
		if expectedPagesSHA != "" {
			got := hex.EncodeToString(hasher.Sum(nil))
			if !strings.EqualFold(got, expectedPagesSHA) {
				return fmt.Errorf("book %d: pages.jsonl sha256 mismatch: got %s, expected %s", b.BookID, got, expectedPagesSHA)
			}
		}
		return nil
	})
	return pagesLoaded, int64(bytesRead), err
}

func pullFullZstSQLite(ctx context.Context, manifest *Manifest, pk *Pack, opts PullOptions) (PullResult, error) {
	ds, ok := manifest.Datasets["shamela_bm25"]
	if !ok || ds.ResolveBase == "" {
		return PullResult{}, fmt.Errorf("manifest missing datasets.shamela_bm25.resolve_base")
	}
	if len(pk.ZstParts) == 0 {
		return PullResult{}, fmt.Errorf("pack %q has no zst_parts", pk.Name)
	}
	baseURL := strings.TrimRight(ds.ResolveBase, "/")

	absOut, err := filepath.Abs(opts.OutDBPath)
	if err != nil {
		absOut = opts.OutDBPath
	}
	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return PullResult{}, fmt.Errorf("create output directory: %w", err)
	}
	if opts.CacheDir != "" {
		if err := os.MkdirAll(opts.CacheDir, 0o755); err != nil {
			return PullResult{}, fmt.Errorf("create cache directory: %w", err)
		}
	}

	tmpPath := absOut + ".tmp"
	outFile, err := os.Create(tmpPath)
	if err != nil {
		return PullResult{}, fmt.Errorf("create temp database %s: %w", tmpPath, err)
	}
	cleanupTmp := true
	defer func() {
		_ = outFile.Close()
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	pr, pw := io.Pipe()
	var (
		wg        sync.WaitGroup
		streamErr error
		bytesIn   int64
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i, part := range pk.ZstParts {
			if err := ctx.Err(); err != nil {
				streamErr = err
				_ = pw.CloseWithError(err)
				return
			}
			fmt.Fprintf(opts.Progress, "[%d/%d] streaming %s (%d bytes)...\n", i+1, len(pk.ZstParts), part.Filename, part.Size)
			n, err := streamZstPart(ctx, opts, baseURL, part, pw)
			bytesIn += n
			if err != nil {
				streamErr = fmt.Errorf("part %s: %w", part.Filename, err)
				_ = pw.CloseWithError(streamErr)
				return
			}
		}
		_ = pw.Close()
	}()

	zr, err := zstd.NewReader(pr)
	if err != nil {
		_ = pr.Close()
		wg.Wait()
		return PullResult{}, fmt.Errorf("init zstd reader: %w", err)
	}
	decompressedBytes, copyErr := io.Copy(outFile, zr)
	zr.Close()
	_ = pr.Close()
	wg.Wait()

	if streamErr != nil {
		return PullResult{}, streamErr
	}
	if copyErr != nil {
		return PullResult{}, fmt.Errorf("decompress zstd stream: %w", copyErr)
	}
	if err := outFile.Sync(); err != nil {
		return PullResult{}, err
	}
	if err := outFile.Close(); err != nil {
		return PullResult{}, err
	}
	if err := os.Rename(tmpPath, absOut); err != nil {
		return PullResult{}, fmt.Errorf("finalize database %s: %w", absOut, err)
	}
	cleanupTmp = false

	// Validate the reconstructed SQLite FTS5 database before reporting success.
	st, err := store.Open(absOut, store.OpenOptions{ReadOnly: true})
	if err != nil {
		return PullResult{}, fmt.Errorf("verify reconstructed database: %w", err)
	}
	defer st.Close()
	health, err := st.Health(ctx)
	if err != nil {
		return PullResult{}, fmt.Errorf("health check reconstructed database: %w", err)
	}

	return PullResult{
		Pack:        pk.Name,
		SourceType:  pk.SourceType,
		OutDBPath:   absOut,
		BooksLoaded: health.Books,
		PagesLoaded: health.Pages,
		QuranLoaded: health.QuranCount,
		BytesCopied: bytesIn + decompressedBytes,
	}, nil
}

func streamZstPart(ctx context.Context, opts PullOptions, baseURL string, part ZstPart, dst io.Writer) (int64, error) {
	// Reuse verified cached part if CacheDir + Resume are configured.
	var cachePath string
	if opts.CacheDir != "" {
		cachePath = filepath.Join(opts.CacheDir, part.Filename)
		if opts.Resume {
			if ok, n := fileMatchesSHA256(cachePath, part.Size, part.SHA256); ok {
				f, err := os.Open(cachePath)
				if err == nil {
					defer f.Close()
					written, err := io.Copy(dst, f)
					return written, err
				}
			} else {
				_ = n
			}
		}
	}

	partURL := buildHFFileURL(baseURL, part.Filename)
	resp, err := openURLStream(ctx, opts.HTTPClient, opts.HFToken, opts.UserAgent, partURL)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	h := sha256.New()
	writers := []io.Writer{dst, h}
	var cacheFile *os.File
	if cachePath != "" {
		cacheFile, err = os.Create(cachePath + ".part")
		if err == nil {
			writers = append(writers, cacheFile)
		}
	}

	written, err := io.Copy(io.MultiWriter(writers...), resp.Body)
	if cacheFile != nil {
		_ = cacheFile.Close()
	}
	if err != nil {
		if cachePath != "" {
			_ = os.Remove(cachePath + ".part")
		}
		return written, err
	}
	if part.Size > 0 && written != part.Size {
		if cachePath != "" {
			_ = os.Remove(cachePath + ".part")
		}
		return written, fmt.Errorf("size mismatch: got %d bytes, expected %d", written, part.Size)
	}
	if part.SHA256 != "" {
		gotSum := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(gotSum, part.SHA256) {
			if cachePath != "" {
				_ = os.Remove(cachePath + ".part")
			}
			return written, fmt.Errorf("sha256 mismatch: got %s, expected %s", gotSum, part.SHA256)
		}
	}
	if cacheFile != nil {
		_ = os.Rename(cachePath+".part", cachePath)
	}
	return written, nil
}

func fileMatchesSHA256(path string, expectedSize int64, expectedSHA string) (bool, int64) {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false, 0
	}
	if expectedSize > 0 && fi.Size() != expectedSize {
		return false, fi.Size()
	}
	if expectedSHA == "" {
		return true, fi.Size()
	}
	f, err := os.Open(path)
	if err != nil {
		return false, 0
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, 0
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), expectedSHA), fi.Size()
}

func buildHFFileURL(base string, parts ...string) string {
	var segs []string
	for _, p := range parts {
		for _, s := range strings.Split(strings.Trim(p, "/"), "/") {
			if s != "" {
				segs = append(segs, url.PathEscape(s))
			}
		}
	}
	return strings.TrimRight(base, "/") + "/" + strings.Join(segs, "/")
}

func openURLStreamOnce(ctx context.Context, client *http.Client, token, userAgent, rawURL string) (*http.Response, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(userAgent) == "" {
		userAgent = "shamela-engine"
	}
	req.Header.Set("User-Agent", userAgent)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, true, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, false, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	retryable := resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusRequestTimeout ||
		resp.StatusCode >= 500
	return nil, retryable, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
}

func openURLStream(ctx context.Context, client *http.Client, token, userAgent, rawURL string) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		resp, retryable, err := openURLStreamOnce(ctx, client, token, userAgent, rawURL)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !retryable {
			break
		}
	}
	return nil, lastErr
}

func fetchURLBytes(ctx context.Context, client *http.Client, token, userAgent, rawURL string) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		resp, retryable, err := openURLStreamOnce(ctx, client, token, userAgent, rawURL)
		if err != nil {
			lastErr = err
			if !retryable {
				break
			}
			continue
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr == nil {
			return body, nil
		}
		lastErr = readErr
	}
	return nil, lastErr
}

func verifySHA256Bytes(label string, data []byte, expected string) error {
	if expected == "" {
		return nil
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if !strings.EqualFold(got, expected) {
		return fmt.Errorf("%s sha256 mismatch: got %s, expected %s", label, got, expected)
	}
	return nil
}

func parseTOCJSONL(raw []byte) ([]store.TOCInput, error) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), maxJSONLLineBytes)
	var out []store.TOCInput
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r rawTOCRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, err
		}
		out = append(out, store.TOCInput{
			TitleID:        r.TitleID,
			BookID:         r.BookID,
			PageID:         r.PageID,
			ParentID:       r.ParentID,
			ShamelaTitleID: r.ShamelaTitleID,
			TitleText:      r.TitleText,
		})
	}
	return out, sc.Err()
}

func parseQuranJSONL(raw []byte) ([]store.QuranVerseInput, error) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 64*1024), maxJSONLLineBytes)
	var out []store.QuranVerseInput
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var r rawQuranRow
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return nil, err
		}
		uthmani := r.Amiri
		if uthmani == "" {
			uthmani = r.Majma
		}
		out = append(out, store.QuranVerseInput{
			ID:      r.ID,
			Body:    r.Body,
			Uthmani: uthmani,
		})
	}
	return out, sc.Err()
}
