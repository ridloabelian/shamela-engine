package arabic

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "strip harakat and normalize hamza ta-marbutah alif-maqsurah",
			in:   "الصَّلَاةُ عَلَى النَّبِيِّ ﷺ بِغَيْرِ وُضُوءٍ وَإِلَى أُمَّةٍ",
			want: "الصلاه علي النبي ﷺ بغير وضوء والي امه",
		},
		{
			name: "tatweel and whitespace collapse",
			in:   "  الـفِـقْـهُ   الْإِسْـلَامِـيُّ   ",
			want: "الفقه الاسلامي",
		},
		{
			name: "alif wasla and madda",
			in:   "ٱلْحَمْدُ لِلَّهِ آيَةٌ",
			want: "الحمد لله ايه",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Normalize(tc.in); got != tc.want {
				t.Fatalf("Normalize(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestStemWord(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"الصَّلَاة", "صلا"},
		{"صلاة", "صلا"},
		{"وبالوضوء", "وضوء"},
		{"الوضوء", "وضوء"},
		{"والمسلمون", "مسلم"},
		{"للمسلمين", "مسلم"},
		{"العبادات", "عباد"},
		{"تكتب", "كتب"},
		{"كتب", "كتب"},
		{"الله", "الله"}, // Must never over-stem to "له"
		{"123", "123"},
	}

	for _, tc := range cases {
		if got := StemWord(tc.in); got != tc.want {
			t.Errorf("StemWord(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildFTSQuery(t *testing.T) {
	opts := QueryOptions{
		UseStem:    true,
		NormColumn: "text_norm",
		StemColumn: "text_stemmed",
	}

	t.Run("simple stemmed query", func(t *testing.T) {
		q, err := BuildFTSQuery("الصلاة الوضوء", opts)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !strings.Contains(q, `text_norm:"الصلاه"`) || !strings.Contains(q, `text_stemmed:"صلا"`) || !strings.Contains(q, " AND ") {
			t.Fatalf("unexpected query: %s", q)
		}
	})

	t.Run("exact phrase", func(t *testing.T) {
		q, err := BuildFTSQuery(`"بغير وضوء"`, opts)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if q != `text_norm:"بغير وضوء"` {
			t.Fatalf("got %q", q)
		}
	})

	t.Run("boolean OR and NOT", func(t *testing.T) {
		q, err := BuildFTSQuery("(الزكاة OR الصدقة) NOT الكفارة", QueryOptions{NormColumn: "text_norm"})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := `( text_norm:"الزكاه" OR text_norm:"الصدقه" ) NOT text_norm:"الكفاره"`
		if q != want {
			t.Fatalf("got %q, want %q", q, want)
		}
	})

	t.Run("proximity tilde and NEAR", func(t *testing.T) {
		q1, err := BuildFTSQuery(`"الصلاة الوضوء"~5`, opts)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if q1 != `text_norm:NEAR("الصلاه" "الوضوء", 5)` {
			t.Fatalf("got %q", q1)
		}

		q2, err := BuildFTSQuery(`NEAR(الصلاة الوضوء, 7)`, opts)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if q2 != `text_norm:NEAR("الصلاه" "الوضوء", 7)` {
			t.Fatalf("got %q", q2)
		}
	})

	t.Run("single column bm25 mode", func(t *testing.T) {
		q, err := BuildFTSQuery("المسلمون", QueryOptions{UseStem: true, NormColumn: "text_norm"})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if q != `(text_norm:"المسلمون" OR text_norm:"مسلم")` {
			t.Fatalf("got %q", q)
		}
	})

	t.Run("empty or punctuation only fails cleanly", func(t *testing.T) {
		for _, bad := range []string{"", "   ", "?!***", "AND OR NOT", "()"} {
			if _, err := BuildFTSQuery(bad, opts); err == nil {
				t.Fatalf("expected error for %q", bad)
			}
		}
	})
}

func BenchmarkNormalizeAndStem(b *testing.B) {
	sample := "بَابُ الطَّهَارَةِ وَالصَّلَاةِ وَالْوُضُوءِ لِلْمُسْلِمِينَ وَالْمُسْلِمَاتِ"
	for b.Loop() {
		_ = StemText(sample)
	}
}
