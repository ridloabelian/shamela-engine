package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ridloabelian/shamela-engine/internal/arabic"
	"github.com/ridloabelian/shamela-engine/internal/canonical"
)

// PageRecord represents a single rendered Shamela book page with its canonical URI.
type PageRecord struct {
	CanonicalURI string `json:"canonical_uri"`
	PointID      string `json:"point_id,omitempty"`
	BookID       int    `json:"book_id"`
	ShamelaID    int    `json:"shamela_id,omitempty"`
	Title        string `json:"title,omitempty"`
	Author       string `json:"author,omitempty"`
	DeathAH      int    `json:"death_ah,omitempty"`
	Vol          int    `json:"vol"`
	Page         int    `json:"page"`
	SequenceNum  int    `json:"sequence_num,omitempty"`
	Body         string `json:"body"`
	Footnotes    string `json:"footnotes,omitempty"`
}

// PageContextResponse bundles a target page along with surrounding context pages and TOC trail.
type PageContextResponse struct {
	CanonicalURI  string       `json:"canonical_uri"`
	Page          PageRecord   `json:"page"`
	PrevPages     []PageRecord `json:"prev_pages"`
	NextPages     []PageRecord `json:"next_pages"`
	TOCBreadcrumb []string     `json:"toc_breadcrumb"`
}

// TOCEntry represents a table-of-contents node inside a Shamela book.
type TOCEntry struct {
	TitleID   int    `json:"title_id"`
	PageID    int    `json:"page_id,omitempty"`
	ParentID  *int   `json:"parent_id,omitempty"`
	TitleText string `json:"title_text"`
	Vol       int    `json:"vol,omitempty"`
	Page      int    `json:"page,omitempty"`
	URI       string `json:"canonical_uri,omitempty"`
}

// BookMetaResponse returns bibliographic metadata and optional TOC entries.
type BookMetaResponse struct {
	Book       BookSummary `json:"book"`
	BetakaText string      `json:"betaka_text,omitempty"`
	TOC        []TOCEntry  `json:"toc,omitempty"`
}

// CiteRequest describes a citation formatting request.
type CiteRequest struct {
	URI    string `json:"uri,omitempty"`
	BookID int    `json:"book_id,omitempty"`
	Vol    int    `json:"vol,omitempty"`
	Page   int    `json:"page,omitempty"`
	Surah  int    `json:"surah,omitempty"`
	Ayah   int    `json:"ayah,omitempty"`
	Style  string `json:"style,omitempty"` // arabic (default), academic, markdown
}

// CiteResponse contains the formatted citation string and canonical URI.
type CiteResponse struct {
	CanonicalURI string `json:"canonical_uri"`
	Style        string `json:"style"`
	Citation     string `json:"citation"`
	Title        string `json:"title,omitempty"`
	Author       string `json:"author,omitempty"`
	DeathAH      int    `json:"death_ah,omitempty"`
	Vol          int    `json:"vol,omitempty"`
	Page         int    `json:"page,omitempty"`
	Surah        int    `json:"surah,omitempty"`
	Ayah         int    `json:"ayah,omitempty"`
}

// QuranVerseRecord represents a single Quran verse with its canonical URI.
type QuranVerseRecord struct {
	CanonicalURI string `json:"canonical_uri"`
	ID           int    `json:"id,omitempty"`
	Surah        int    `json:"surah"`
	Ayah         int    `json:"ayah"`
	SurahNameAr  string `json:"surah_name_ar"`
	Body         string `json:"body"`
	Uthmani      string `json:"uthmani,omitempty"`
}

// QuranVerseContextResponse bundles a target Quran verse with surrounding ayahs.
type QuranVerseContextResponse struct {
	CanonicalURI string             `json:"canonical_uri"`
	Verse        QuranVerseRecord   `json:"verse"`
	PrevVerses   []QuranVerseRecord `json:"prev_verses"`
	NextVerses   []QuranVerseRecord `json:"next_verses"`
}

// HealthReport summarizes database health, active schema mode, and corpus counts.
type HealthReport struct {
	Status     string     `json:"status"`
	DBPath     string     `json:"db_path"`
	DBSizeMB   float64    `json:"db_size_mb"`
	SchemaMode SchemaMode `json:"schema_mode"`
	Books      int        `json:"books"`
	Pages      int        `json:"pages"`
	Authors    int        `json:"authors"`
	Categories int        `json:"categories"`
	QuranCount int        `json:"quran_verses"`
	FTS5Ready  bool       `json:"fts5_ready"`
}

// GetPage fetches a target page and surrounding context pages (page-N..page+N) plus TOC trail.
func (s *Store) GetPage(ctx context.Context, bookID, vol, pageNum, contextWindow int) (PageContextResponse, error) {
	if bookID <= 0 {
		return PageContextResponse{}, fmt.Errorf("book_id must be positive")
	}
	if pageNum <= 0 {
		pageNum = 1
	}
	if contextWindow < 0 {
		contextWindow = 0
	}
	if contextWindow > 10 {
		contextWindow = 10
	}

	if s.mode == SchemaBM25Chunks {
		return s.getPageBM25Chunks(ctx, bookID, vol, pageNum, contextWindow)
	}

	actualBookID, err := s.ResolveBookID(ctx, bookID)
	if err != nil {
		return PageContextResponse{}, err
	}

	var meta BookSummary
	var death int
	err = s.db.QueryRowContext(ctx,
		`SELECT book_id, COALESCE(shamela_id,0), title_ar, COALESCE(main_author_name_ar,''), COALESCE(main_author_death_hijri,0)
		 FROM books WHERE book_id = ?`, actualBookID,
	).Scan(&meta.BookID, &meta.ShamelaID, &meta.Title, &meta.Author, &death)
	if errors.Is(err, sql.ErrNoRows) {
		return PageContextResponse{}, fmt.Errorf("book %d: %w", bookID, ErrNotFound)
	}
	if err != nil {
		return PageContextResponse{}, err
	}
	if isValidHijriYear(death) {
		meta.DeathAH = death
	}

	var target PageRecord
	var pageID sql.NullInt64
	var footnotes sql.NullString

	fetchTarget := func(whereVol bool) error {
		q := `SELECT page_id, book_id, vol, page_num, sequence_num, COALESCE(point_id,''), body, footnotes
		      FROM pages WHERE book_id = ?`
		args := []any{actualBookID}
		if whereVol && vol > 0 {
			q += " AND vol = ?"
			args = append(args, vol)
		}
		q += " AND page_num = ? ORDER BY sequence_num ASC LIMIT 1"
		args = append(args, pageNum)
		return s.db.QueryRowContext(ctx, q, args...).Scan(
			&pageID, &target.BookID, &target.Vol, &target.Page,
			&target.SequenceNum, &target.PointID, &target.Body, &footnotes,
		)
	}

	err = fetchTarget(vol > 0)
	if errors.Is(err, sql.ErrNoRows) && vol <= 0 {
		// Default vol=1 failed? Already tried without vol; handled below.
	} else if errors.Is(err, sql.ErrNoRows) && vol > 0 {
		// Do not silently return a different volume when caller explicitly asked for a specific vol.
		return PageContextResponse{}, fmt.Errorf("book %d vol %d page %d: %w", actualBookID, vol, pageNum, ErrNotFound)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return PageContextResponse{}, fmt.Errorf("book %d page %d: %w", actualBookID, pageNum, ErrNotFound)
	}
	if err != nil {
		return PageContextResponse{}, err
	}

	target.ShamelaID = meta.ShamelaID
	target.Title = meta.Title
	target.Author = meta.Author
	target.DeathAH = meta.DeathAH
	target.Footnotes = footnotes.String
	target.CanonicalURI = canonical.FormatShamelaURI(target.BookID, target.Vol, target.Page)

	prevPages := make([]PageRecord, 0)
	nextPages := make([]PageRecord, 0)

	if contextWindow > 0 {
		prevRows, err := s.db.QueryContext(ctx,
			`SELECT book_id, vol, page_num, sequence_num, COALESCE(point_id,''), body, COALESCE(footnotes,'')
			 FROM pages WHERE book_id = ? AND sequence_num < ?
			 ORDER BY sequence_num DESC LIMIT ?`,
			actualBookID, target.SequenceNum, contextWindow,
		)
		if err != nil {
			return PageContextResponse{}, err
		}
		for prevRows.Next() {
			var pr PageRecord
			if err := prevRows.Scan(&pr.BookID, &pr.Vol, &pr.Page, &pr.SequenceNum, &pr.PointID, &pr.Body, &pr.Footnotes); err != nil {
				_ = prevRows.Close()
				return PageContextResponse{}, err
			}
			pr.ShamelaID = meta.ShamelaID
			pr.Title = meta.Title
			pr.Author = meta.Author
			pr.DeathAH = meta.DeathAH
			pr.CanonicalURI = canonical.FormatShamelaURI(pr.BookID, pr.Vol, pr.Page)
			prevPages = append(prevPages, pr)
		}
		if err := prevRows.Close(); err != nil {
			return PageContextResponse{}, err
		}
		// Reverse descending rows into chronological reading order.
		for i, j := 0, len(prevPages)-1; i < j; i, j = i+1, j-1 {
			prevPages[i], prevPages[j] = prevPages[j], prevPages[i]
		}

		nextRows, err := s.db.QueryContext(ctx,
			`SELECT book_id, vol, page_num, sequence_num, COALESCE(point_id,''), body, COALESCE(footnotes,'')
			 FROM pages WHERE book_id = ? AND sequence_num > ?
			 ORDER BY sequence_num ASC LIMIT ?`,
			actualBookID, target.SequenceNum, contextWindow,
		)
		if err != nil {
			return PageContextResponse{}, err
		}
		for nextRows.Next() {
			var nr PageRecord
			if err := nextRows.Scan(&nr.BookID, &nr.Vol, &nr.Page, &nr.SequenceNum, &nr.PointID, &nr.Body, &nr.Footnotes); err != nil {
				_ = nextRows.Close()
				return PageContextResponse{}, err
			}
			nr.ShamelaID = meta.ShamelaID
			nr.Title = meta.Title
			nr.Author = meta.Author
			nr.DeathAH = meta.DeathAH
			nr.CanonicalURI = canonical.FormatShamelaURI(nr.BookID, nr.Vol, nr.Page)
			nextPages = append(nextPages, nr)
		}
		if err := nextRows.Close(); err != nil {
			return PageContextResponse{}, err
		}
	}

	breadcrumb, err := s.tocBreadcrumb(ctx, actualBookID, target.SequenceNum)
	if err != nil {
		return PageContextResponse{}, err
	}

	return PageContextResponse{
		CanonicalURI:  target.CanonicalURI,
		Page:          target,
		PrevPages:     prevPages,
		NextPages:     nextPages,
		TOCBreadcrumb: breadcrumb,
	}, nil
}

func (s *Store) tocBreadcrumb(ctx context.Context, bookID, seq int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.title_id, t.parent_id, t.title_text, COALESCE(p.sequence_num, 0)
		 FROM toc t
		 LEFT JOIN pages p ON p.book_id = t.book_id AND p.page_id = t.page_id
		 WHERE t.book_id = ?
		 ORDER BY COALESCE(p.sequence_num, 0) ASC, t.title_id ASC`, bookID,
	)
	if err != nil {
		return []string{}, err
	}
	defer rows.Close()

	type node struct {
		id       int
		parentID *int
		text     string
		seq      int
	}
	byID := make(map[int]node)
	var ordered []node
	for rows.Next() {
		var n node
		var pid sql.NullInt64
		if err := rows.Scan(&n.id, &pid, &n.text, &n.seq); err != nil {
			return nil, err
		}
		if pid.Valid {
			v := int(pid.Int64)
			n.parentID = &v
		}
		byID[n.id] = n
		ordered = append(ordered, n)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var matched *node
	for i := range ordered {
		if ordered[i].seq > 0 && ordered[i].seq <= seq {
			matched = &ordered[i]
		}
	}
	if matched == nil {
		return []string{}, nil
	}

	var trail []string
	seen := make(map[int]bool)
	cur := matched
	for cur != nil && !seen[cur.id] {
		seen[cur.id] = true
		trail = append(trail, cur.text)
		if cur.parentID == nil {
			break
		}
		next, ok := byID[*cur.parentID]
		if !ok {
			break
		}
		cur = &next
	}
	for i, j := 0, len(trail)-1; i < j; i, j = i+1, j-1 {
		trail[i], trail[j] = trail[j], trail[i]
	}
	return trail, nil
}

func (s *Store) getPageBM25Chunks(ctx context.Context, bookID, vol, pageNum, contextWindow int) (PageContextResponse, error) {
	if vol <= 0 {
		vol = 1
	}
	targetRef := fmt.Sprintf("V%02dP%03d", vol, pageNum)

	var pageRefs []string
	var placeholders []string
	args := []any{bookID}
	for offset := -contextWindow; offset <= contextWindow; offset++ {
		pg := pageNum + offset
		if pg < 1 {
			continue
		}
		ref := fmt.Sprintf("V%02dP%03d", vol, pg)
		pageRefs = append(pageRefs, ref)
		placeholders = append(placeholders, "?")
		args = append(args, ref)
	}

	querySQL := fmt.Sprintf(
		`SELECT page, COALESCE(point_id,''), COALESCE(title,''), COALESCE(author,''), text_norm
		 FROM chunks WHERE CAST(book_id AS INTEGER) = ? AND page IN (%s) ORDER BY rowid ASC`,
		strings.Join(placeholders, ","),
	)
	rows, err := s.db.QueryContext(ctx, querySQL, args...)
	if err != nil {
		return PageContextResponse{}, err
	}
	defer rows.Close()

	type chunkGroup struct {
		pointID string
		title   string
		author  string
		bodies  []string
	}
	grouped := make(map[string]*chunkGroup, len(pageRefs))
	for rows.Next() {
		var pgRef, pid, t, a, txt string
		if err := rows.Scan(&pgRef, &pid, &t, &a, &txt); err != nil {
			return PageContextResponse{}, err
		}
		g, ok := grouped[pgRef]
		if !ok {
			g = &chunkGroup{pointID: pid, title: t, author: a}
			grouped[pgRef] = g
		}
		g.bodies = append(g.bodies, txt)
	}
	if err := rows.Err(); err != nil {
		return PageContextResponse{}, err
	}

	targetGrp, ok := grouped[targetRef]
	if !ok || len(targetGrp.bodies) == 0 {
		return PageContextResponse{}, fmt.Errorf("book %d vol %d page %d: %w", bookID, vol, pageNum, ErrNotFound)
	}

	uri := canonical.FormatShamelaURI(bookID, vol, pageNum)
	target := PageRecord{
		CanonicalURI: uri,
		PointID:      targetGrp.pointID,
		BookID:       bookID,
		Title:        targetGrp.title,
		Author:       targetGrp.author,
		Vol:          vol,
		Page:         pageNum,
		Body:         strings.Join(targetGrp.bodies, "\n"),
	}

	prevPages := make([]PageRecord, 0)
	nextPages := make([]PageRecord, 0)
	for offset := -contextWindow; offset <= contextWindow; offset++ {
		if offset == 0 || pageNum+offset < 1 {
			continue
		}
		adjRef := fmt.Sprintf("V%02dP%03d", vol, pageNum+offset)
		adjGrp, exists := grouped[adjRef]
		if !exists || len(adjGrp.bodies) == 0 {
			continue
		}
		rec := PageRecord{
			CanonicalURI: canonical.FormatShamelaURI(bookID, vol, pageNum+offset),
			PointID:      adjGrp.pointID,
			BookID:       bookID,
			Title:        target.Title,
			Author:       target.Author,
			Vol:          vol,
			Page:         pageNum + offset,
			Body:         strings.Join(adjGrp.bodies, "\n"),
		}
		if offset < 0 {
			prevPages = append(prevPages, rec)
		} else {
			nextPages = append(nextPages, rec)
		}
	}

	return PageContextResponse{
		CanonicalURI:  uri,
		Page:          target,
		PrevPages:     prevPages,
		NextPages:     nextPages,
		TOCBreadcrumb: []string{},
	}, nil
}

// GetPagesRange fetches a contiguous range of pages [startPage..endPage] (clamped to 50 pages).
func (s *Store) GetPagesRange(ctx context.Context, bookID, vol, startPage, endPage int) ([]PageRecord, error) {
	if bookID <= 0 {
		return nil, fmt.Errorf("book_id must be positive")
	}
	if startPage <= 0 {
		startPage = 1
	}
	if endPage < startPage {
		endPage = startPage
	}
	if endPage-startPage+1 > 50 {
		endPage = startPage + 49
	}
	if vol <= 0 {
		vol = 1
	}

	if s.mode == SchemaBM25Chunks {
		var out []PageRecord
		for p := startPage; p <= endPage; p++ {
			resp, err := s.getPageBM25Chunks(ctx, bookID, vol, p, 0)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			out = append(out, resp.Page)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("book %d vol %d pages %d-%d: %w", bookID, vol, startPage, endPage, ErrNotFound)
		}
		return out, nil
	}

	actualBookID, err := s.ResolveBookID(ctx, bookID)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT p.book_id, COALESCE(b.shamela_id,0), b.title_ar, COALESCE(b.main_author_name_ar,''), COALESCE(b.main_author_death_hijri,0),
		        p.vol, p.page_num, p.sequence_num, COALESCE(p.point_id,''), p.body, COALESCE(p.footnotes,'')
		 FROM pages p
		 JOIN books b ON b.book_id = p.book_id
		 WHERE p.book_id = ? AND p.vol = ? AND p.page_num BETWEEN ? AND ?
		 ORDER BY p.sequence_num ASC`,
		actualBookID, vol, startPage, endPage,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PageRecord, 0)
	for rows.Next() {
		var r PageRecord
		var death int
		if err := rows.Scan(&r.BookID, &r.ShamelaID, &r.Title, &r.Author, &death, &r.Vol, &r.Page, &r.SequenceNum, &r.PointID, &r.Body, &r.Footnotes); err != nil {
			return nil, err
		}
		if isValidHijriYear(death) {
			r.DeathAH = death
		}
		r.CanonicalURI = canonical.FormatShamelaURI(r.BookID, r.Vol, r.Page)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("book %d vol %d pages %d-%d: %w", actualBookID, vol, startPage, endPage, ErrNotFound)
	}
	return out, nil
}

// GetBookMeta returns bibliographic metadata and optional TOC for bookID (or shamela_id).
func (s *Store) GetBookMeta(ctx context.Context, bookID int, includeTOC bool) (BookMetaResponse, error) {
	if bookID <= 0 {
		return BookMetaResponse{}, fmt.Errorf("book_id must be positive")
	}

	if s.mode == SchemaBM25Chunks {
		var b BookSummary
		err := s.db.QueryRowContext(ctx,
			`SELECT CAST(book_id AS INTEGER), COALESCE(MAX(title),''), COALESCE(MAX(author),''), COALESCE(MAX(category_ar),''), COUNT(*)
			 FROM chunks WHERE CAST(book_id AS INTEGER) = ? GROUP BY book_id`, bookID,
		).Scan(&b.BookID, &b.Title, &b.Author, &b.Category, &b.PageCount)
		if errors.Is(err, sql.ErrNoRows) {
			return BookMetaResponse{}, fmt.Errorf("book %d: %w", bookID, ErrNotFound)
		}
		if err != nil {
			return BookMetaResponse{}, err
		}
		b.Madhhab = InferMadhhabFromCategory(0, b.Category)
		b.CanonicalURI = canonical.FormatShamelaURI(b.BookID, 1, 1)
		return BookMetaResponse{Book: b, TOC: []TOCEntry{}}, nil
	}

	actualBookID, err := s.ResolveBookID(ctx, bookID)
	if err != nil {
		return BookMetaResponse{}, err
	}

	var b BookSummary
	var death int
	var betaka sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT book_id, COALESCE(shamela_id,0), title_ar, COALESCE(category_id,0), COALESCE(category_name_ar,''),
		        COALESCE(madhhab,''), COALESCE(main_author_id,0), COALESCE(main_author_name_ar,''),
		        COALESCE(main_author_death_hijri,0), page_count, volume_count, betaka_text
		 FROM books WHERE book_id = ?`, actualBookID,
	).Scan(
		&b.BookID, &b.ShamelaID, &b.Title, &b.CategoryID, &b.Category,
		&b.Madhhab, &b.AuthorID, &b.Author, &death, &b.PageCount, &b.VolumeCount, &betaka,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return BookMetaResponse{}, fmt.Errorf("book %d: %w", bookID, ErrNotFound)
	}
	if err != nil {
		return BookMetaResponse{}, err
	}
	if isValidHijriYear(death) {
		b.DeathAH = death
	}
	b.CanonicalURI = canonical.FormatShamelaURI(b.BookID, 1, 1)

	resp := BookMetaResponse{
		Book:       b,
		BetakaText: betaka.String,
	}

	if includeTOC {
		rows, err := s.db.QueryContext(ctx,
			`SELECT t.title_id, COALESCE(t.page_id,0), t.parent_id, t.title_text, COALESCE(p.vol, 1), COALESCE(p.page_num, 1)
			 FROM toc t
			 LEFT JOIN pages p ON p.book_id = t.book_id AND p.page_id = t.page_id
			 WHERE t.book_id = ?
			 ORDER BY COALESCE(p.sequence_num, 0) ASC, t.title_id ASC`, actualBookID,
		)
		if err != nil {
			return BookMetaResponse{}, err
		}
		defer rows.Close()

		tocs := make([]TOCEntry, 0)
		for rows.Next() {
			var te TOCEntry
			var pid sql.NullInt64
			if err := rows.Scan(&te.TitleID, &te.PageID, &pid, &te.TitleText, &te.Vol, &te.Page); err != nil {
				return BookMetaResponse{}, err
			}
			if pid.Valid {
				v := int(pid.Int64)
				te.ParentID = &v
			}
			te.URI = canonical.FormatShamelaURI(actualBookID, te.Vol, te.Page)
			tocs = append(tocs, te)
		}
		if err := rows.Err(); err != nil {
			return BookMetaResponse{}, err
		}
		resp.TOC = tocs
	}

	return resp, nil
}

// FormatCitation formats a scholarly citation with a canonical URI for either a
// Shamela book page or a Quran verse.
func (s *Store) FormatCitation(ctx context.Context, req CiteRequest) (CiteResponse, error) {
	style := strings.ToLower(strings.TrimSpace(req.Style))
	if style == "" {
		style = "arabic"
	}

	var ref canonical.Ref
	if strings.TrimSpace(req.URI) != "" {
		parsed, err := canonical.ParseURI(req.URI)
		if err != nil {
			return CiteResponse{}, err
		}
		ref = parsed
	} else if req.Surah > 0 && req.Ayah > 0 {
		parsed, err := canonical.ParseURI(canonical.FormatQuranURI(req.Surah, req.Ayah))
		if err != nil {
			return CiteResponse{}, err
		}
		ref = parsed
	} else if req.BookID > 0 {
		vol := req.Vol
		if vol <= 0 {
			vol = 1
		}
		page := req.Page
		if page <= 0 {
			page = 1
		}
		ref = canonical.Ref{
			Kind:   canonical.KindShamela,
			URI:    canonical.FormatShamelaURI(req.BookID, vol, page),
			BookID: req.BookID,
			Vol:    vol,
			Page:   page,
		}
	} else {
		return CiteResponse{}, fmt.Errorf("provide uri, (book_id, page), or (surah, ayah)")
	}

	if ref.Kind == canonical.KindQuran {
		surahName, _, _ := canonical.SurahInfo(ref.Surah)
		if s.mode == SchemaNative {
			var dbName string
			err := s.db.QueryRowContext(ctx, `SELECT surah_name_ar FROM quran_verses WHERE surah = ? AND ayah = ?`, ref.Surah, ref.Ayah).Scan(&dbName)
			if err == nil && dbName != "" {
				surahName = dbName
			}
		}
		var cit string
		switch style {
		case "academic":
			cit = fmt.Sprintf("Al-Qur'an al-Karim, Surah %s (%d:%d) [%s]", surahName, ref.Surah, ref.Ayah, ref.URI)
		case "markdown":
			cit = fmt.Sprintf("**القرآن الكريم**، سورة %s (%d:%d) — `%s`", surahName, ref.Surah, ref.Ayah, ref.URI)
		default:
			style = "arabic"
			cit = fmt.Sprintf("القرآن الكريم، سورة %s، الآية %d (%d:%d) [%s]", surahName, ref.Ayah, ref.Surah, ref.Ayah, ref.URI)
		}
		return CiteResponse{
			CanonicalURI: ref.URI,
			Style:        style,
			Citation:     cit,
			Title:        fmt.Sprintf("سورة %s", surahName),
			Surah:        ref.Surah,
			Ayah:         ref.Ayah,
		}, nil
	}

	meta, err := s.GetBookMeta(ctx, ref.BookID, false)
	var title, author string
	var death int
	actualID := ref.BookID
	if err == nil {
		actualID = meta.Book.BookID
		title = meta.Book.Title
		author = meta.Book.Author
		death = meta.Book.DeathAH
	} else if !errors.Is(err, ErrNotFound) {
		return CiteResponse{}, err
	} else {
		title = fmt.Sprintf("كتاب رقم %d", ref.BookID)
	}
	uri := canonical.FormatShamelaURI(actualID, ref.Vol, ref.Page)

	var cit string
	switch style {
	case "academic":
		authorPart := author
		if authorPart != "" && death > 0 {
			authorPart = fmt.Sprintf("%s (d. %d AH)", author, death)
		}
		if authorPart != "" {
			cit = fmt.Sprintf("%s, %s, vol. %d, p. %d [%s]", authorPart, title, ref.Vol, ref.Page, uri)
		} else {
			cit = fmt.Sprintf("%s, vol. %d, p. %d [%s]", title, ref.Vol, ref.Page, uri)
		}
	case "markdown":
		if author != "" && death > 0 {
			cit = fmt.Sprintf("%s (ت %d هـ)، *%s*، ج %d ص %d — `%s`", author, death, title, ref.Vol, ref.Page, uri)
		} else if author != "" {
			cit = fmt.Sprintf("%s، *%s*، ج %d ص %d — `%s`", author, title, ref.Vol, ref.Page, uri)
		} else {
			cit = fmt.Sprintf("*%s*، ج %d ص %d — `%s`", title, ref.Vol, ref.Page, uri)
		}
	default:
		style = "arabic"
		if author != "" && death > 0 {
			cit = fmt.Sprintf("%s (ت %d هـ)، %s، ج %d ص %d [%s]", author, death, title, ref.Vol, ref.Page, uri)
		} else if author != "" {
			cit = fmt.Sprintf("%s، %s، ج %d ص %d [%s]", author, title, ref.Vol, ref.Page, uri)
		} else {
			cit = fmt.Sprintf("%s، ج %d ص %d [%s]", title, ref.Vol, ref.Page, uri)
		}
	}

	return CiteResponse{
		CanonicalURI: uri,
		Style:        style,
		Citation:     cit,
		Title:        title,
		Author:       author,
		DeathAH:      death,
		Vol:          ref.Vol,
		Page:         ref.Page,
	}, nil
}

// Health inspects database integrity, FTS5 readiness, file size, and row counts.
func (s *Store) Health(ctx context.Context) (HealthReport, error) {
	rep := HealthReport{
		Status:     "ok",
		DBPath:     s.path,
		SchemaMode: s.mode,
	}

	var sizeBytes int64
	var modTime time.Time
	hasStat := false
	if fi, err := os.Stat(s.path); err == nil {
		sizeBytes = fi.Size()
		modTime = fi.ModTime()
		hasStat = true
		rep.DBSizeMB = float64(sizeBytes) / (1024 * 1024)
	}

	if err := s.populateHealthCounts(ctx, &rep, hasStat, sizeBytes, modTime); err != nil {
		return HealthReport{}, err
	}

	var probe int
	var probeErr error
	if s.mode == SchemaBM25Chunks {
		probeErr = s.db.QueryRowContext(ctx, `SELECT 1 FROM chunks WHERE text_norm MATCH '"ا"' LIMIT 1`).Scan(&probe)
	} else {
		probeErr = s.db.QueryRowContext(ctx, `SELECT 1 FROM pages_fts WHERE pages_fts MATCH '"ا"' LIMIT 1`).Scan(&probe)
	}
	if probeErr == nil || errors.Is(probeErr, sql.ErrNoRows) {
		rep.FTS5Ready = true
	} else {
		rep.FTS5Ready = false
		rep.Status = "degraded"
	}

	return rep, nil
}

func (s *Store) populateHealthCounts(ctx context.Context, rep *HealthReport, hasStat bool, sizeBytes int64, modTime time.Time) error {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()

	if hasStat && s.healthCache.valid && s.healthCache.sizeBytes == sizeBytes && s.healthCache.modTime.Equal(modTime) {
		rep.Books = s.healthCache.books
		rep.Pages = s.healthCache.pages
		rep.Authors = s.healthCache.authors
		rep.Categories = s.healthCache.categories
		rep.QuranCount = s.healthCache.quranCount
		return nil
	}

	var books, pages, authors, categories, quranCount int
	if s.mode == SchemaBM25Chunks {
		err := s.db.QueryRowContext(ctx, `
			SELECT
				COUNT(*),
				COUNT(DISTINCT CASE WHEN CAST(book_id AS INTEGER) > 0 THEN CAST(book_id AS INTEGER) END),
				COALESCE(SUM(CASE WHEN CAST(book_id AS INTEGER) = 0 THEN 1 ELSE 0 END), 0),
				COUNT(DISTINCT CASE WHEN CAST(book_id AS INTEGER) > 0 THEN COALESCE(category_ar, '') END)
			FROM chunks`).Scan(&pages, &books, &quranCount, &categories)
		if err != nil {
			return fmt.Errorf("health count chunks: %w", err)
		}
	} else {
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM books`).Scan(&books); err != nil {
			return fmt.Errorf("health count books: %w", err)
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pages`).Scan(&pages); err != nil {
			return fmt.Errorf("health count pages: %w", err)
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM authors`).Scan(&authors); err != nil {
			return fmt.Errorf("health count authors: %w", err)
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM categories`).Scan(&categories); err != nil {
			return fmt.Errorf("health count categories: %w", err)
		}
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM quran_verses`).Scan(&quranCount); err != nil {
			return fmt.Errorf("health count quran_verses: %w", err)
		}
	}

	rep.Books = books
	rep.Pages = pages
	rep.Authors = authors
	rep.Categories = categories
	rep.QuranCount = quranCount

	if hasStat {
		s.healthCache = healthCountsCache{
			valid:      true,
			sizeBytes:  sizeBytes,
			modTime:    modTime,
			books:      books,
			pages:      pages,
			authors:    authors,
			categories: categories,
			quranCount: quranCount,
		}
	}
	return nil
}

// HydrateHitsByURI fetches canonical metadata and excerpts from SQLite for a list
// of shamela:<book_id>:<vol>:<page> or quran:<surah>:<ayah> URIs (used to enrich
// dense-only vector search hits).
func (s *Store) HydrateHitsByURI(ctx context.Context, uris []string) (map[string]SearchHit, error) {
	out := make(map[string]SearchHit, len(uris))
	if len(uris) == 0 {
		return out, nil
	}

	seen := make(map[string]bool, len(uris))
	for _, rawURI := range uris {
		u := strings.TrimSpace(rawURI)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true

		ref, err := canonical.ParseURI(u)
		if err != nil {
			continue
		}

		switch ref.Kind {
		case canonical.KindShamela:
			hit, ok, err := s.hydrateShamelaURI(ctx, ref)
			if err != nil {
				return nil, err
			}
			if ok {
				out[u] = hit
			}
		case canonical.KindQuran:
			hit, ok, err := s.hydrateQuranURI(ctx, ref)
			if err != nil {
				return nil, err
			}
			if ok {
				out[u] = hit
			}
		}
	}
	return out, nil
}

func (s *Store) hydrateShamelaURI(ctx context.Context, ref canonical.Ref) (SearchHit, bool, error) {
	if s.mode == SchemaBM25Chunks {
		pageRef := fmt.Sprintf("V%02dP%03d", ref.Vol, ref.Page)
		var h SearchHit
		var textNorm string
		err := s.db.QueryRowContext(ctx, `
			SELECT COALESCE(point_id, ''), CAST(book_id AS INTEGER), COALESCE(title, ''), COALESCE(author, ''), COALESCE(category_ar, ''), text_norm
			FROM chunks
			WHERE CAST(book_id AS INTEGER) = ? AND page = ?
			ORDER BY rowid ASC LIMIT 1`,
			ref.BookID, pageRef,
		).Scan(&h.PointID, &h.BookID, &h.Title, &h.Author, &h.Category, &textNorm)
		if errors.Is(err, sql.ErrNoRows) {
			return SearchHit{}, false, nil
		}
		if err != nil {
			return SearchHit{}, false, err
		}
		h.Kind = "book"
		h.Vol = ref.Vol
		h.Page = ref.Page
		h.Madhhab = InferMadhhabFromCategory(0, h.Category)
		h.CanonicalURI = canonical.FormatShamelaURI(h.BookID, h.Vol, h.Page)
		h.Snippet = truncateExcerpt(textNorm, 240)
		return h, true, nil
	}

	actualBookID, err := s.ResolveBookID(ctx, ref.BookID)
	if err != nil {
		return SearchHit{}, false, err
	}

	var h SearchHit
	var deathAH int
	var body string
	err = s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE(p.point_id, ''),
			p.book_id,
			COALESCE(b.shamela_id, 0),
			b.title_ar,
			COALESCE(b.main_author_name_ar, ''),
			COALESCE(b.main_author_id, 0),
			COALESCE(b.main_author_death_hijri, 0),
			COALESCE(b.category_name_ar, ''),
			COALESCE(b.madhhab, ''),
			p.vol,
			p.page_num,
			p.body
		FROM pages p
		JOIN books b ON b.book_id = p.book_id
		WHERE p.book_id = ? AND p.vol = ? AND p.page_num = ?
		ORDER BY p.sequence_num ASC LIMIT 1`,
		actualBookID, ref.Vol, ref.Page,
	).Scan(
		&h.PointID, &h.BookID, &h.ShamelaID, &h.Title,
		&h.Author, &h.AuthorID, &deathAH, &h.Category, &h.Madhhab,
		&h.Vol, &h.Page, &body,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SearchHit{}, false, nil
	}
	if err != nil {
		return SearchHit{}, false, err
	}
	if isValidHijriYear(deathAH) {
		h.DeathAH = deathAH
	}
	h.Kind = "book"
	h.CanonicalURI = canonical.FormatShamelaURI(h.BookID, h.Vol, h.Page)
	h.Snippet = truncateExcerpt(body, 240)
	return h, true, nil
}

func (s *Store) hydrateQuranURI(ctx context.Context, ref canonical.Ref) (SearchHit, bool, error) {
	if s.mode == SchemaBM25Chunks {
		pageRef := fmt.Sprintf("%d:%d", ref.Surah, ref.Ayah)
		var pointID, surahName, textNorm string
		err := s.db.QueryRowContext(ctx, `
			SELECT COALESCE(point_id, ''), COALESCE(title, ''), text_norm
			FROM chunks
			WHERE CAST(book_id AS INTEGER) = 0 AND page = ?
			ORDER BY rowid ASC LIMIT 1`,
			pageRef,
		).Scan(&pointID, &surahName, &textNorm)
		if errors.Is(err, sql.ErrNoRows) {
			return SearchHit{}, false, nil
		}
		if err != nil {
			return SearchHit{}, false, err
		}
		if surahName == "" {
			if name, _, ok := canonical.SurahInfo(ref.Surah); ok {
				surahName = name
			}
		}
		return SearchHit{
			CanonicalURI: canonical.FormatQuranURI(ref.Surah, ref.Ayah),
			Kind:         "quran",
			PointID:      pointID,
			Title:        fmt.Sprintf("القرآن الكريم - سورة %s", surahName),
			Category:     "القرآن الكريم",
			Surah:        ref.Surah,
			Ayah:         ref.Ayah,
			Snippet:      truncateExcerpt(textNorm, 240),
		}, true, nil
	}

	var surah, ayah int
	var surahName, body string
	err := s.db.QueryRowContext(ctx, `
		SELECT surah, ayah, surah_name_ar, body
		FROM quran_verses
		WHERE surah = ? AND ayah = ?
		LIMIT 1`,
		ref.Surah, ref.Ayah,
	).Scan(&surah, &ayah, &surahName, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return SearchHit{}, false, nil
	}
	if err != nil {
		return SearchHit{}, false, err
	}
	return SearchHit{
		CanonicalURI: canonical.FormatQuranURI(surah, ayah),
		Kind:         "quran",
		Title:        fmt.Sprintf("القرآن الكريم - سورة %s", surahName),
		Category:     "القرآن الكريم",
		Surah:        surah,
		Ayah:         ayah,
		Snippet:      truncateExcerpt(body, 240),
	}, true, nil
}

func truncateExcerpt(text string, maxRunes int) string {
	cleaned := strings.Join(strings.Fields(arabic.StripHTML(text)), " ")
	if cleaned == "" || maxRunes <= 0 {
		return cleaned
	}
	runes := []rune(cleaned)
	if len(runes) <= maxRunes {
		return cleaned
	}
	cut := maxRunes
	for i := maxRunes; i > maxRunes/2; i-- {
		if runes[i] == ' ' {
			cut = i
			break
		}
	}
	return strings.TrimRight(string(runes[:cut]), " ") + "…"
}

// GetQuranVerse fetches a target Quran verse (surah:ayah) along with surrounding context verses.
func (s *Store) GetQuranVerse(ctx context.Context, surah, ayah, contextWindow int) (QuranVerseContextResponse, error) {
	surahName, maxAyahs, ok := canonical.SurahInfo(surah)
	if !ok || ayah < 1 || ayah > maxAyahs {
		return QuranVerseContextResponse{}, fmt.Errorf("invalid quran reference %d:%d", surah, ayah)
	}
	if contextWindow < 0 {
		contextWindow = 0
	}
	if contextWindow > 10 {
		contextWindow = 10
	}
	startAyah := max(1, ayah-contextWindow)
	endAyah := min(maxAyahs, ayah+contextWindow)

	verses, err := s.fetchQuranSlice(ctx, surah, surahName, startAyah, endAyah)
	if err != nil {
		return QuranVerseContextResponse{}, err
	}

	var target QuranVerseRecord
	foundTarget := false
	prevVerses := make([]QuranVerseRecord, 0)
	nextVerses := make([]QuranVerseRecord, 0)
	for _, v := range verses {
		switch {
		case v.Ayah < ayah:
			prevVerses = append(prevVerses, v)
		case v.Ayah == ayah:
			target = v
			foundTarget = true
		default:
			nextVerses = append(nextVerses, v)
		}
	}
	if !foundTarget {
		return QuranVerseContextResponse{}, fmt.Errorf("quran %d:%d: %w", surah, ayah, ErrNotFound)
	}

	return QuranVerseContextResponse{
		CanonicalURI: target.CanonicalURI,
		Verse:        target,
		PrevVerses:   prevVerses,
		NextVerses:   nextVerses,
	}, nil
}

// GetQuranRange fetches a contiguous range of Quran verses [startAyah..endAyah] (clamped to 50 verses).
func (s *Store) GetQuranRange(ctx context.Context, surah, startAyah, endAyah int) ([]QuranVerseRecord, error) {
	surahName, maxAyahs, ok := canonical.SurahInfo(surah)
	if !ok {
		return nil, fmt.Errorf("invalid surah %d", surah)
	}
	if startAyah <= 0 {
		startAyah = 1
	}
	if startAyah > maxAyahs {
		return nil, fmt.Errorf("start_ayah %d exceeds surah %d length (%d)", startAyah, surah, maxAyahs)
	}
	if endAyah <= 0 {
		endAyah = startAyah + 9
	}
	if endAyah < startAyah {
		endAyah = startAyah
	}
	if endAyah > startAyah+49 {
		endAyah = startAyah + 49
	}
	if endAyah > maxAyahs {
		endAyah = maxAyahs
	}

	verses, err := s.fetchQuranSlice(ctx, surah, surahName, startAyah, endAyah)
	if err != nil {
		return nil, err
	}
	if len(verses) == 0 {
		return nil, fmt.Errorf("quran %d:%d-%d: %w", surah, startAyah, endAyah, ErrNotFound)
	}
	return verses, nil
}

func (s *Store) fetchQuranSlice(ctx context.Context, surah int, surahName string, startAyah, endAyah int) ([]QuranVerseRecord, error) {
	if s.mode == SchemaBM25Chunks {
		count := endAyah - startAyah + 1
		placeholders := make([]string, 0, count)
		args := make([]any, 0, count)
		for a := startAyah; a <= endAyah; a++ {
			placeholders = append(placeholders, "?")
			args = append(args, fmt.Sprintf("%d:%d", surah, a))
		}
		querySQL := fmt.Sprintf(
			`SELECT page, COALESCE(title,''), text_norm FROM chunks
			 WHERE CAST(book_id AS INTEGER) = 0 AND page IN (%s) ORDER BY rowid ASC`,
			strings.Join(placeholders, ","),
		)
		rows, err := s.db.QueryContext(ctx, querySQL, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		type chunkVerse struct {
			name   string
			bodies []string
		}
		byRef := make(map[string]*chunkVerse, count)
		for rows.Next() {
			var pgRef, title, txt string
			if err := rows.Scan(&pgRef, &title, &txt); err != nil {
				return nil, err
			}
			cv, ok := byRef[pgRef]
			if !ok {
				cv = &chunkVerse{name: title}
				byRef[pgRef] = cv
			}
			cv.bodies = append(cv.bodies, txt)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}

		out := make([]QuranVerseRecord, 0, len(byRef))
		for a := startAyah; a <= endAyah; a++ {
			ref := fmt.Sprintf("%d:%d", surah, a)
			cv, ok := byRef[ref]
			if !ok || len(cv.bodies) == 0 {
				continue
			}
			name := cv.name
			if name == "" {
				name = surahName
			}
			out = append(out, QuranVerseRecord{
				CanonicalURI: canonical.FormatQuranURI(surah, a),
				Surah:        surah,
				Ayah:         a,
				SurahNameAr:  name,
				Body:         strings.Join(cv.bodies, " "),
			})
		}
		return out, nil
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, surah, ayah, surah_name_ar, body, COALESCE(uthmani, '')
		 FROM quran_verses
		 WHERE surah = ? AND ayah BETWEEN ? AND ?
		 ORDER BY ayah ASC`,
		surah, startAyah, endAyah,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]QuranVerseRecord, 0)
	for rows.Next() {
		var r QuranVerseRecord
		if err := rows.Scan(&r.ID, &r.Surah, &r.Ayah, &r.SurahNameAr, &r.Body, &r.Uthmani); err != nil {
			return nil, err
		}
		if r.SurahNameAr == "" {
			r.SurahNameAr = surahName
		}
		r.CanonicalURI = canonical.FormatQuranURI(r.Surah, r.Ayah)
		out = append(out, r)
	}
	return out, rows.Err()
}
