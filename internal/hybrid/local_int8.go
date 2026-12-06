package hybrid

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"sync"

	"github.com/ridloabelian/shamela-engine/internal/canonical"
)

const svecMagic = "SVEC"
const svecVersion uint32 = 1

// SVECRecord is an uncompressed float32 vector entry written into a quantized .svec index.
type SVECRecord struct {
	PointID      string
	CanonicalURI string
	BookID       int32
	Vol          int32
	Page         int32
	DeathAH      int32
	Title        string
	Author       string
	Vector       []float32
}

type int8Entry struct {
	pointID string
	uri     string
	bookID  int
	vol     int
	page    int
	deathAH int
	title   string
	author  string
	invNorm float32
}

// LocalInt8Backend provides zero-dependency in-process cosine search over an
// int8 scalar-quantized `.svec` file repacked from Maktabati/shamela-vectors.
type LocalInt8Backend struct {
	mu      sync.RWMutex
	path    string
	dim     int
	slab    []int8
	entries []int8Entry
}

func (l *LocalInt8Backend) Name() string {
	return "local_int8:" + l.path
}

// WriteSVEC writes float32 embeddings as an int8 scalar-quantized binary `.svec` index.
func WriteSVEC(path string, dim int, records []SVECRecord) error {
	if dim <= 0 {
		return fmt.Errorf("dim must be positive")
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 256*1024)
	if _, err := w.WriteString(svecMagic); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, svecVersion); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, uint32(dim)); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, uint64(len(records))); err != nil {
		return err
	}

	qbuf := make([]int8, dim)
	rawBytes := make([]byte, dim)
	for i, rec := range records {
		if len(rec.Vector) != dim {
			return fmt.Errorf("record %d vector dim=%d, want %d", i, len(rec.Vector), dim)
		}
		var maxAbs float32
		for _, v := range rec.Vector {
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				return fmt.Errorf("record %d contains non-finite vector component", i)
			}
			av := float32(math.Abs(float64(v)))
			if av > maxAbs {
				maxAbs = av
			}
		}
		scale := maxAbs / 127.0
		if scale == 0 {
			scale = 1.0
		}
		for j, v := range rec.Vector {
			q := int(math.Round(float64(v / scale)))
			if q > 127 {
				q = 127
			} else if q < -127 {
				q = -127
			}
			qbuf[j] = int8(q)
		}

		if err := writeStr16(w, rec.PointID); err != nil {
			return err
		}
		uri := rec.CanonicalURI
		if uri == "" {
			uri = canonical.FormatShamelaURI(int(rec.BookID), int(rec.Vol), int(rec.Page))
		}
		if err := writeStr16(w, uri); err != nil {
			return err
		}
		for _, iv := range []int32{rec.BookID, rec.Vol, rec.Page, rec.DeathAH} {
			if err := binary.Write(w, binary.LittleEndian, iv); err != nil {
				return err
			}
		}
		if err := writeStr16(w, rec.Title); err != nil {
			return err
		}
		if err := writeStr16(w, rec.Author); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, scale); err != nil {
			return err
		}
		for j, q := range qbuf {
			rawBytes[j] = byte(q)
		}
		if _, err := w.Write(rawBytes); err != nil {
			return err
		}
	}

	if err := w.Flush(); err != nil {
		return err
	}
	return f.Sync()
}

// OpenLocalInt8 loads a `.svec` file into memory for sub-10ms local cosine search.
func OpenLocalInt8(path string) (*LocalInt8Backend, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := fi.Size()

	r := bufio.NewReaderSize(f, 256*1024)
	var magic [4]byte
	if _, err := io.ReadFull(r, magic[:]); err != nil {
		return nil, fmt.Errorf("read svec magic: %w", err)
	}
	if string(magic[:]) != svecMagic {
		return nil, fmt.Errorf("invalid svec magic %q", string(magic[:]))
	}
	var ver, dim uint32
	var count uint64
	if err := binary.Read(r, binary.LittleEndian, &ver); err != nil {
		return nil, err
	}
	if ver != svecVersion {
		return nil, fmt.Errorf("unsupported svec version %d", ver)
	}
	if err := binary.Read(r, binary.LittleEndian, &dim); err != nil {
		return nil, err
	}
	if dim == 0 || dim > 4096 {
		return nil, fmt.Errorf("invalid svec dim %d", dim)
	}
	if err := binary.Read(r, binary.LittleEndian, &count); err != nil {
		return nil, err
	}

	if count > 0 {
		minRecBytes := uint64(28) + uint64(dim)
		if fileSize <= 20 || count > uint64(fileSize-20)/minRecBytes || uint64(dim) > uint64(math.MaxInt)/count {
			return nil, fmt.Errorf("invalid svec record count %d for file size %d", count, fileSize)
		}
	}

	dimInt := int(dim)
	entries := make([]int8Entry, 0, int(count))
	slab := make([]int8, int(count)*dimInt)
	rawBytes := make([]byte, dimInt)
	for i := uint64(0); i < count; i++ {
		pid, err := readStr16(r)
		if err != nil {
			return nil, err
		}
		uri, err := readStr16(r)
		if err != nil {
			return nil, err
		}
		var bookID, vol, page, deathAH int32
		if err := binary.Read(r, binary.LittleEndian, &bookID); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &vol); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &page); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &deathAH); err != nil {
			return nil, err
		}
		title, err := readStr16(r)
		if err != nil {
			return nil, err
		}
		author, err := readStr16(r)
		if err != nil {
			return nil, err
		}
		var scale float32
		if err := binary.Read(r, binary.LittleEndian, &scale); err != nil {
			return nil, err
		}
		if _, err := io.ReadFull(r, rawBytes); err != nil {
			return nil, err
		}
		off := int(i) * dimInt
		dst := slab[off : off+dimInt]
		var vNormSq float64
		for j, b := range rawBytes {
			q := int8(b)
			dst[j] = q
			fv := float64(q)
			vNormSq += fv * fv
		}
		var invNorm float32
		if vNormSq > 0 {
			invNorm = float32(1.0 / math.Sqrt(vNormSq))
		}
		entries = append(entries, int8Entry{
			pointID: pid,
			uri:     uri,
			bookID:  int(bookID),
			vol:     int(vol),
			page:    int(page),
			deathAH: int(deathAH),
			title:   title,
			author:  author,
			invNorm: invNorm,
		})
	}

	return &LocalInt8Backend{
		path:    path,
		dim:     dimInt,
		slab:    slab,
		entries: entries,
	}, nil
}

type scoredIdx struct {
	idx   int
	score float64
	uri   string
}

func worseScoredIdx(a, b scoredIdx) bool {
	if a.score != b.score {
		return a.score < b.score
	}
	return a.uri > b.uri
}

func siftUpScored(h []scoredIdx, i int) {
	for i > 0 {
		p := (i - 1) / 2
		if !worseScoredIdx(h[i], h[p]) {
			break
		}
		h[i], h[p] = h[p], h[i]
		i = p
	}
}

func siftDownScored(h []scoredIdx, i int) {
	n := len(h)
	for {
		left := 2*i + 1
		if left >= n {
			break
		}
		smallest := left
		if right := left + 1; right < n && worseScoredIdx(h[right], h[left]) {
			smallest = right
		}
		if !worseScoredIdx(h[smallest], h[i]) {
			break
		}
		h[i], h[smallest] = h[smallest], h[i]
		i = smallest
	}
}

func (l *LocalInt8Backend) SearchVector(ctx context.Context, vec []float32, filter VectorFilter, limit int) ([]VectorHit, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()

	if len(vec) != l.dim {
		return nil, fmt.Errorf("query dim=%d, index dim=%d", len(vec), l.dim)
	}
	if limit <= 0 {
		limit = 150
	}

	var qNormSq float64
	for _, v := range vec {
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return nil, fmt.Errorf("query vector contains non-finite value")
		}
		qNormSq += float64(v) * float64(v)
	}
	if qNormSq == 0 {
		return nil, fmt.Errorf("query vector has zero norm")
	}
	qNorm := math.Sqrt(qNormSq)

	dim := l.dim
	qUnit := make([]float32, dim)
	for j, v := range vec {
		qUnit[j] = float32(float64(v) / qNorm)
	}

	hasBookFilter := len(filter.AllowedBookIDs) > 0
	hasDeathFilter := filter.DeathAHMin > 0 || filter.DeathAHMax > 0
	heapCap := limit
	if heapCap > len(l.entries) {
		heapCap = len(l.entries)
	}
	topHeap := make([]scoredIdx, 0, heapCap)

	for i := range l.entries {
		if i&1023 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		e := &l.entries[i]
		if e.invNorm == 0 {
			continue
		}
		if filter.BookID > 0 && e.bookID != filter.BookID {
			continue
		}
		if hasBookFilter && !filter.AllowedBookIDs[e.bookID] {
			continue
		}
		if hasDeathFilter {
			if e.deathAH <= 0 || e.deathAH >= 90000 {
				continue
			}
			if filter.DeathAHMin > 0 && e.deathAH < filter.DeathAHMin {
				continue
			}
			if filter.DeathAHMax > 0 && e.deathAH > filter.DeathAHMax {
				continue
			}
		}

		off := i * dim
		v := l.slab[off : off+dim]
		var d0, d1, d2, d3 float32
		j := 0
		for ; j+3 < dim; j += 4 {
			d0 += float32(v[j]) * qUnit[j]
			d1 += float32(v[j+1]) * qUnit[j+1]
			d2 += float32(v[j+2]) * qUnit[j+2]
			d3 += float32(v[j+3]) * qUnit[j+3]
		}
		dot := d0 + d1 + d2 + d3
		for ; j < dim; j++ {
			dot += float32(v[j]) * qUnit[j]
		}
		cos := float64(dot) * float64(e.invNorm)

		cand := scoredIdx{idx: i, score: cos, uri: e.uri}
		if len(topHeap) < limit {
			topHeap = append(topHeap, cand)
			siftUpScored(topHeap, len(topHeap)-1)
		} else if worseScoredIdx(topHeap[0], cand) {
			topHeap[0] = cand
			siftDownScored(topHeap, 0)
		}
	}

	sort.Slice(topHeap, func(i, j int) bool {
		if topHeap[i].score != topHeap[j].score {
			return topHeap[i].score > topHeap[j].score
		}
		return topHeap[i].uri < topHeap[j].uri
	})

	hits := make([]VectorHit, 0, len(topHeap))
	for _, item := range topHeap {
		e := &l.entries[item.idx]
		hits = append(hits, VectorHit{
			PointID:      e.pointID,
			CanonicalURI: e.uri,
			BookID:       e.bookID,
			Vol:          e.vol,
			Page:         e.page,
			DeathAH:      e.deathAH,
			Title:        e.title,
			Author:       e.author,
			Score:        item.score,
		})
	}
	return hits, nil
}

func writeStr16(w io.Writer, s string) error {
	if len(s) > math.MaxUint16 {
		s = s[:math.MaxUint16]
	}
	if err := binary.Write(w, binary.LittleEndian, uint16(len(s))); err != nil {
		return err
	}
	_, err := io.WriteString(w, s)
	return err
}

func readStr16(r io.Reader) (string, error) {
	var l uint16
	if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
		return "", err
	}
	if l == 0 {
		return "", nil
	}
	b := make([]byte, l)
	if _, err := io.ReadFull(r, b); err != nil {
		return "", err
	}
	return string(b), nil
}
