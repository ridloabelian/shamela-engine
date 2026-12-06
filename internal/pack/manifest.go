// Package pack manages shamela-engine corpus pack manifests and streaming
// downloads/ingestion from Hugging Face datasets.
package pack

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/ridloabelian/shamela-engine/packs"
)

// DatasetRef describes an upstream Hugging Face dataset repository.
type DatasetRef struct {
	Repo          string `json:"repo"`
	License       string `json:"license"`
	ResolveBase   string `json:"resolve_base"`
	QuranMetaPath string `json:"quran_meta_path,omitempty"`
}

// BookSpec identifies one Shamela book inside a curated pack.
type BookSpec struct {
	BookID     int    `json:"book_id"`
	ShamelaID  int    `json:"shamela_id"`
	TitleAr    string `json:"title_ar"`
	AuthorAr   string `json:"author_ar"`
	DeathHijri int    `json:"death_hijri"`
	CategoryID int    `json:"category_id"`
	CategoryAr string `json:"category_ar"`
	Madhhab    string `json:"madhhab"`
	Pages      int    `json:"pages"`
	Bytes      int64  `json:"bytes"`
	HFPath     string `json:"hf_path"`
}

// ZstPart describes one split zstd part of Maktabati/shamela-bm25.
type ZstPart struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

// Pack describes a downloadable corpus pack in packs/manifest.json.
type Pack struct {
	Name                      string     `json:"name"`
	Title                     string     `json:"title"`
	Description               string     `json:"description"`
	SourceType                string     `json:"source_type"` // "hf_shamela4_jsonl" or "hf_zst_sqlite"
	SourceRepo                string     `json:"source_repo"`
	License                   string     `json:"license"`
	BookCount                 int        `json:"book_count"`
	TotalPages                int        `json:"total_pages,omitempty"`
	ChunkCount                int        `json:"chunk_count,omitempty"`
	DownloadBytes             int64      `json:"download_bytes"`
	UncompressedBytesEstimate int64      `json:"uncompressed_bytes_estimate,omitempty"`
	Books                     []BookSpec `json:"books,omitempty"`
	ZstParts                  []ZstPart  `json:"zst_parts,omitempty"`
}

// Manifest is the top-level packs/manifest.json structure.
type Manifest struct {
	Version     string                `json:"version"`
	GeneratedAt string                `json:"generated_at"`
	Datasets    map[string]DatasetRef `json:"datasets"`
	Packs       []Pack                `json:"packs"`
}

// LoadManifest reads a custom manifest file or falls back to the embedded default.
func LoadManifest(path string) (*Manifest, error) {
	raw := packs.DefaultManifestJSON
	if strings.TrimSpace(path) != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read manifest %s: %w", path, err)
		}
		raw = b
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse pack manifest: %w", err)
	}
	if len(m.Packs) == 0 {
		return nil, fmt.Errorf("pack manifest contains zero packs")
	}
	return &m, nil
}

// Get returns a pack definition by name.
func (m *Manifest) Get(name string) (*Pack, error) {
	target := strings.TrimSpace(strings.ToLower(name))
	for i := range m.Packs {
		if strings.ToLower(m.Packs[i].Name) == target {
			return &m.Packs[i], nil
		}
	}
	return nil, fmt.Errorf("unknown pack %q (available: %s)", name, strings.Join(m.Names(), ", "))
}

// Names returns all pack names in manifest order.
func (m *Manifest) Names() []string {
	out := make([]string, 0, len(m.Packs))
	for _, p := range m.Packs {
		out = append(out, p.Name)
	}
	return out
}

// FindBookByID searches all curated JSONL packs in the manifest for a matching
// book_id or shamela_id.
func (m *Manifest) FindBookByID(id int) (BookSpec, bool) {
	if id <= 0 {
		return BookSpec{}, false
	}
	for _, p := range m.Packs {
		if p.SourceType != SourceHFShamela4JSONL {
			continue
		}
		for _, b := range p.Books {
			if b.BookID == id || (b.ShamelaID > 0 && b.ShamelaID == id) {
				return b, true
			}
		}
	}
	return BookSpec{}, false
}
