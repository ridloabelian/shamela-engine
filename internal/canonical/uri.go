// Package canonical defines and parses canonical URIs and references across
// Al-Maktaba al-Shamela and Al-Qur'an corpora.
package canonical

import (
	"fmt"
	"strconv"
	"strings"
)

// Kind identifies the corpus namespace of a canonical URI.
type Kind string

const (
	KindShamela Kind = "shamela"
	KindQuran   Kind = "quran"
)

// Ref represents a parsed canonical URI.
type Ref struct {
	Kind   Kind   `json:"kind"`
	URI    string `json:"uri"`
	BookID int    `json:"book_id,omitempty"`
	Vol    int    `json:"vol,omitempty"`
	Page   int    `json:"page,omitempty"`
	Surah  int    `json:"surah,omitempty"`
	Ayah   int    `json:"ayah,omitempty"`
}

// FormatShamelaURI returns the canonical URI "shamela:<book_id>:<vol>:<page>".
// Non-positive volume or page values are normalized to 1.
func FormatShamelaURI(bookID, vol, page int) string {
	if vol <= 0 {
		vol = 1
	}
	if page <= 0 {
		page = 1
	}
	return fmt.Sprintf("shamela:%d:%d:%d", bookID, vol, page)
}

// FormatQuranURI returns the canonical URI "quran:<surah>:<ayah>".
func FormatQuranURI(surah, ayah int) string {
	return fmt.Sprintf("quran:%d:%d", surah, ayah)
}

// ParseURI parses either "shamela:<book_id>:<vol>:<page>" or "quran:<surah>:<ayah>".
func ParseURI(raw string) (Ref, error) {
	s := strings.TrimSpace(raw)
	parts := strings.Split(s, ":")
	if len(parts) < 3 {
		return Ref{}, fmt.Errorf("invalid canonical URI %q", raw)
	}
	switch Kind(parts[0]) {
	case KindShamela:
		if len(parts) != 4 {
			return Ref{}, fmt.Errorf("invalid shamela URI %q: expected shamela:<book_id>:<vol>:<page>", raw)
		}
		bookID, err1 := strconv.Atoi(parts[1])
		vol, err2 := strconv.Atoi(parts[2])
		page, err3 := strconv.Atoi(parts[3])
		if err1 != nil || err2 != nil || err3 != nil || bookID <= 0 || vol <= 0 || page <= 0 {
			return Ref{}, fmt.Errorf("invalid shamela URI components in %q", raw)
		}
		return Ref{
			Kind:   KindShamela,
			URI:    FormatShamelaURI(bookID, vol, page),
			BookID: bookID,
			Vol:    vol,
			Page:   page,
		}, nil
	case KindQuran:
		if len(parts) != 3 {
			return Ref{}, fmt.Errorf("invalid quran URI %q: expected quran:<surah>:<ayah>", raw)
		}
		surah, err1 := strconv.Atoi(parts[1])
		ayah, err2 := strconv.Atoi(parts[2])
		if err1 != nil || err2 != nil || surah < 1 || surah > 114 || ayah < 1 || ayah > surahMeta[surah-1].Ayahs {
			return Ref{}, fmt.Errorf("invalid quran URI coordinates in %q", raw)
		}
		return Ref{
			Kind:  KindQuran,
			URI:   FormatQuranURI(surah, ayah),
			Surah: surah,
			Ayah:  ayah,
		}, nil
	default:
		return Ref{}, fmt.Errorf("unsupported canonical URI scheme in %q", raw)
	}
}

// ParseBM25PageRef parses Maktabati/shamela-bm25 page strings such as "V02P045"
// (for books) or "2:255" (for Quran verses when bookID == 0).
func ParseBM25PageRef(bookID int, pageRef string) (vol int, page int, canonicalURI string, isQuran bool) {
	s := strings.TrimSpace(pageRef)
	if bookID == 0 || strings.Contains(s, ":") {
		if colonParts := strings.Split(s, ":"); len(colonParts) == 2 {
			surah, err1 := strconv.Atoi(strings.TrimSpace(colonParts[0]))
			ayah, err2 := strconv.Atoi(strings.TrimSpace(colonParts[1]))
			if err1 == nil && err2 == nil && surah >= 1 && surah <= 114 && ayah >= 1 {
				return surah, ayah, FormatQuranURI(surah, ayah), true
			}
		}
	}

	upper := strings.ToUpper(s)
	if strings.HasPrefix(upper, "V") {
		if pIdx := strings.IndexByte(upper, 'P'); pIdx > 1 {
			v, errV := strconv.Atoi(upper[1:pIdx])
			p, errP := strconv.Atoi(upper[pIdx+1:])
			if errV == nil && errP == nil {
				if v <= 0 {
					v = 1
				}
				if p <= 0 {
					p = 1
				}
				return v, p, FormatShamelaURI(bookID, v, p), false
			}
		}
	}

	if p, err := strconv.Atoi(normalizeDigits(s)); err == nil && p > 0 {
		return 1, p, FormatShamelaURI(bookID, 1, p), false
	}

	return 1, 1, FormatShamelaURI(bookID, 1, 1), false
}

// ParsePart converts Shamela4_Full_DB's flexible "part" JSON field (string, int,
// float64, null, or Arabic-Indic digits) into a 1-based volume integer.
func ParsePart(raw any) int {
	switch v := raw.(type) {
	case nil:
		return 1
	case float64:
		if int(v) > 0 {
			return int(v)
		}
		return 1
	case int:
		if v > 0 {
			return v
		}
		return 1
	case int64:
		if v > 0 {
			return int(v)
		}
		return 1
	case string:
		cleaned := strings.TrimSpace(normalizeDigits(v))
		if cleaned == "" || strings.EqualFold(cleaned, "null") {
			return 1
		}
		if n, err := strconv.Atoi(cleaned); err == nil && n > 0 {
			return n
		}
		// Extract leading digits if the volume string includes labels like "ج1".
		var digits strings.Builder
		for _, r := range cleaned {
			if r >= '0' && r <= '9' {
				digits.WriteRune(r)
			} else if digits.Len() > 0 {
				break
			}
		}
		if digits.Len() > 0 {
			if n, err := strconv.Atoi(digits.String()); err == nil && n > 0 {
				return n
			}
		}
		return 1
	default:
		return 1
	}
}

func normalizeDigits(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '٠' && r <= '٩':
			b.WriteRune('0' + (r - '٠'))
		case r >= '۰' && r <= '۹':
			b.WriteRune('0' + (r - '۰'))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

type surahInfo struct {
	NameAr string
	Ayahs  int
}

// Standard Kufic/Hafs 114-surah verse counts (sum = 6,236), aligned with
// AuthenticIlm/Shamela4_Full_DB _meta/quran_verses.jsonl sequential IDs 1..6236.
var surahMeta = [114]surahInfo{
	{"الفاتحة", 7}, {"البقرة", 286}, {"آل عمران", 200}, {"النساء", 176},
	{"المائدة", 120}, {"الأنعام", 165}, {"الأعراف", 206}, {"الأنفال", 75},
	{"التوبة", 129}, {"يونس", 109}, {"هود", 123}, {"يوسف", 111},
	{"الرعد", 43}, {"إبراهيم", 52}, {"الحجر", 99}, {"النحل", 128},
	{"الإسراء", 111}, {"الكهف", 110}, {"مريم", 98}, {"طه", 135},
	{"الأنبياء", 112}, {"الحج", 78}, {"المؤمنون", 118}, {"النور", 64},
	{"الفرقان", 77}, {"الشعراء", 227}, {"النمل", 93}, {"القصص", 88},
	{"العنكبوت", 69}, {"الروم", 60}, {"لقمان", 34}, {"السجدة", 30},
	{"الأحزاب", 73}, {"سبأ", 54}, {"فاطر", 45}, {"يس", 83},
	{"الصافات", 182}, {"ص", 88}, {"الزمر", 75}, {"غافر", 85},
	{"فصلت", 54}, {"الشورى", 53}, {"الزخرف", 89}, {"الدخان", 59},
	{"الجاثية", 37}, {"الأحقاف", 35}, {"محمد", 38}, {"الفتح", 29},
	{"الحجرات", 18}, {"ق", 45}, {"الذاريات", 60}, {"الطور", 49},
	{"النجم", 62}, {"القمر", 55}, {"الرحمن", 78}, {"الواقعة", 96},
	{"الحديد", 29}, {"المجادلة", 22}, {"الحشر", 24}, {"الممتحنة", 13},
	{"الصف", 14}, {"الجمعة", 11}, {"المنافقون", 11}, {"التغابن", 18},
	{"الطلاق", 12}, {"التحريم", 12}, {"الملك", 30}, {"القلم", 52},
	{"الحاقة", 52}, {"المعارج", 44}, {"نوح", 28}, {"الجن", 28},
	{"المزمل", 20}, {"المدثر", 56}, {"القيامة", 40}, {"الإنسان", 31},
	{"المرسلات", 50}, {"النبأ", 40}, {"النازعات", 46}, {"عبس", 42},
	{"التكوير", 29}, {"الانفطار", 19}, {"المطففين", 36}, {"الانشقاق", 25},
	{"البروج", 22}, {"الطارق", 17}, {"الأعلى", 19}, {"الغاشية", 26},
	{"الفجر", 30}, {"البلد", 20}, {"الشمس", 15}, {"الليل", 21},
	{"الضحى", 11}, {"الشرح", 8}, {"التين", 8}, {"العلق", 19},
	{"القدر", 5}, {"البينة", 8}, {"الزلزلة", 8}, {"العاديات", 11},
	{"القارعة", 11}, {"التكاثر", 8}, {"العصر", 3}, {"الهمزة", 9},
	{"الفيل", 5}, {"قريش", 4}, {"الماعون", 7}, {"الكوثر", 3},
	{"الكافرون", 6}, {"النصر", 3}, {"المسد", 5}, {"الإخلاص", 4},
	{"الفلق", 5}, {"الناس", 6},
}

// QuranVerseIDToSurahAyah converts a 1-based global Hafs verse ID (1..6236) to
// (surah, ayah, surahNameAr, true).
func QuranVerseIDToSurahAyah(id int) (surah int, ayah int, surahNameAr string, ok bool) {
	if id < 1 || id > 6236 {
		return 0, 0, "", false
	}
	rem := id
	for i, s := range surahMeta {
		if rem <= s.Ayahs {
			return i + 1, rem, s.NameAr, true
		}
		rem -= s.Ayahs
	}
	return 0, 0, "", false
}

// SurahInfo returns the Arabic name and verse count for surah (1..114).
func SurahInfo(surah int) (nameAr string, ayahs int, ok bool) {
	if surah < 1 || surah > 114 {
		return "", 0, false
	}
	s := surahMeta[surah-1]
	return s.NameAr, s.Ayahs, true
}
