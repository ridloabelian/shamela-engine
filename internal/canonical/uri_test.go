package canonical

import "testing"

func TestFormatAndParseURI(t *testing.T) {
	t.Run("shamela round trip", func(t *testing.T) {
		got := FormatShamelaURI(1655, 2, 143)
		if got != "shamela:1655:2:143" {
			t.Fatalf("FormatShamelaURI = %q, want shamela:1655:2:143", got)
		}
		ref, err := ParseURI(got)
		if err != nil {
			t.Fatalf("ParseURI(%q) err: %v", got, err)
		}
		if ref.Kind != KindShamela || ref.BookID != 1655 || ref.Vol != 2 || ref.Page != 143 {
			t.Fatalf("unexpected Ref: %+v", ref)
		}
	})

	t.Run("shamela normalizes non-positive vol/page", func(t *testing.T) {
		if got := FormatShamelaURI(4241, 0, -2); got != "shamela:4241:1:1" {
			t.Fatalf("got %q, want shamela:4241:1:1", got)
		}
	})

	t.Run("quran round trip", func(t *testing.T) {
		got := FormatQuranURI(2, 255)
		if got != "quran:2:255" {
			t.Fatalf("got %q", got)
		}
		ref, err := ParseURI(got)
		if err != nil {
			t.Fatalf("ParseURI(%q) err: %v", got, err)
		}
		if ref.Kind != KindQuran || ref.Surah != 2 || ref.Ayah != 255 {
			t.Fatalf("unexpected Ref: %+v", ref)
		}
	})

	t.Run("invalid URIs", func(t *testing.T) {
		for _, raw := range []string{"", "shamela:1:2", "shamela:0:1:1", "quran:115:1", "quran:1:8", "http://example.com"} {
			if _, err := ParseURI(raw); err == nil {
				t.Fatalf("expected error for %q", raw)
			}
		}
	})
}

func TestParseBM25PageRef(t *testing.T) {
	vol, page, uri, isQuran := ParseBM25PageRef(1655, "V02P143")
	if isQuran || vol != 2 || page != 143 || uri != "shamela:1655:2:143" {
		t.Fatalf("got vol=%d page=%d uri=%q isQuran=%v", vol, page, uri, isQuran)
	}

	s, a, quri, isQ := ParseBM25PageRef(0, "2:255")
	if !isQ || s != 2 || a != 255 || quri != "quran:2:255" {
		t.Fatalf("got surah=%d ayah=%d uri=%q isQuran=%v", s, a, quri, isQ)
	}
}

func TestParsePart(t *testing.T) {
	cases := []struct {
		in   any
		want int
	}{
		{nil, 1},
		{"", 1},
		{"null", 1},
		{"1", 1},
		{"03", 3},
		{"٢", 2},
		{"ج 4", 4},
		{5, 5},
		{float64(7), 7},
		{0, 1},
	}
	for _, tc := range cases {
		if got := ParsePart(tc.in); got != tc.want {
			t.Errorf("ParsePart(%#v) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestQuranTableTotalsAndBoundaries(t *testing.T) {
	total := 0
	for i := 1; i <= 114; i++ {
		_, ayahs, ok := SurahInfo(i)
		if !ok || ayahs <= 0 {
			t.Fatalf("surah %d missing", i)
		}
		total += ayahs
	}
	if total != 6236 {
		t.Fatalf("sum of surah ayahs = %d, want 6236", total)
	}

	checks := []struct {
		id    int
		surah int
		ayah  int
	}{
		{1, 1, 1},
		{7, 1, 7},
		{8, 2, 1},
		{262, 2, 255}, // Ayat al-Kursi: 7 + 255 = 262
		{6236, 114, 6},
	}
	for _, c := range checks {
		s, a, _, ok := QuranVerseIDToSurahAyah(c.id)
		if !ok || s != c.surah || a != c.ayah {
			t.Fatalf("id %d -> (%d,%d,ok=%v), want (%d,%d,true)", c.id, s, a, ok, c.surah, c.ayah)
		}
	}
	if _, _, _, ok := QuranVerseIDToSurahAyah(0); ok {
		t.Fatal("expected id 0 invalid")
	}
	if _, _, _, ok := QuranVerseIDToSurahAyah(6237); ok {
		t.Fatal("expected id 6237 invalid")
	}
}
