package index

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
)

func open(t testing.TB, stem bool) *Index {
	t.Helper()
	ix, err := OpenIndex(filepath.Join(t.TempDir(), "index.db"), stem)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func add(t testing.TB, ix *Index, url, title, text string) {
	t.Helper()
	if err := ix.AddDocument(url, title, text, "", "", 0); err != nil {
		t.Fatal(err)
	}
}

func urls(rs []SearchResult) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.URL)
	}
	return out
}

func TestTokenize(t *testing.T) {
	got := Tokenize("Täze HABARLAR, 2026-njy ýyl! Привет")
	want := []string{"täze", "habarlar", "2026", "njy", "ýyl", "привет"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestSearchFindsOtherWordForms(t *testing.T) {
	ix := open(t, true)
	add(t, ix, "ru", "Заметка", "несколько горутин работают параллельно")
	add(t, ix, "en", "Note", "several goroutines are running")
	for q, want := range map[string]string{"горутины": "ru", "goroutine": "en"} {
		if rs, _ := ix.Search(q, 0, 10); len(rs) != 1 || rs[0].URL != want {
			t.Errorf("%q: got %v, want [%s]", q, urls(rs), want)
		}
	}
}

func TestStemmingModeIsStoredInTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	ix, err := OpenIndex(path, false)
	if err != nil {
		t.Fatal(err)
	}
	ix.Close()
	if ix, err = OpenIndex(path, true); err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.StemmedMode() {
		t.Fatal("the mode saved in the file must win over the flag")
	}
}

func TestBM25Ranking(t *testing.T) {
	ix := open(t, false)
	add(t, ix, "short", "", "cotton market")
	add(t, ix, "long", "", "cotton "+strings.Repeat("filler ", 300))
	add(t, ix, "both", "", "cotton market prices "+strings.Repeat("filler ", 20))
	add(t, ix, "none", "", "weather report")

	if rs, total := ix.Search("cotton", 0, 10); total != 3 || rs[2].URL != "long" {
		t.Errorf("a long page must not win by size: %v (total %d)", urls(rs), total)
	}
	if rs, _ := ix.Search("market prices", 0, 10); rs[0].URL != "both" {
		t.Errorf("the page with every query term must be first: %v", urls(rs))
	}
}

func TestPagination(t *testing.T) {
	ix := open(t, false)
	for i := 0; i < 25; i++ {
		add(t, ix, fmt.Sprint("p", i), "", "cotton"+strings.Repeat(" x", i))
	}
	seen := map[string]bool{}
	for off := 0; off < 30; off += 10 {
		rs, total := ix.Search("cotton", off, 10)
		if total != 25 {
			t.Fatalf("total = %d, want 25", total)
		}
		for _, u := range urls(rs) {
			if seen[u] {
				t.Errorf("%s is on two pages", u)
			}
			seen[u] = true
		}
	}
	if len(seen) != 25 {
		t.Errorf("saw %d results, want 25", len(seen))
	}
}

func TestReindexReplacesOldVersion(t *testing.T) {
	ix := open(t, false)
	add(t, ix, "u", "", "old words")
	add(t, ix, "u", "", "new content")
	if n := ix.DocCount(); n != 1 {
		t.Fatalf("DocCount = %d, want 1", n)
	}
	if rs, _ := ix.Search("old", 0, 10); len(rs) != 0 {
		t.Error("the old version is still searchable")
	}
	if rs, _ := ix.Search("new", 0, 10); len(rs) != 1 {
		t.Error("the new version is not searchable")
	}
}

func TestRemoveLeavesNothingBehind(t *testing.T) {
	ix := open(t, false)
	add(t, ix, "u", "title", "some words here")
	if err := ix.Remove("u"); err != nil {
		t.Fatal(err)
	}
	_ = ix.DB().View(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bDocs, bByURL, bPostings, bDocTerms, bDocLen} {
			if k, _ := tx.Bucket(b).Cursor().First(); k != nil {
				t.Errorf("bucket %s still has key %q", b, k)
			}
		}
		return nil
	})
	if ix.DocCount() != 0 {
		t.Error("the document counter was not reset")
	}
}

func TestSnippetIsValidUTF8(t *testing.T) {
	text := strings.Repeat("ýüžňşö ", 40) + "gözleg " + strings.Repeat("ýüžňşö ", 40)
	s := makeSnippet(text, "", []string{"gözleg"})
	if !utf8.ValidString(s) || !strings.Contains(s, "gözleg") {
		t.Fatalf("bad snippet %q", s)
	}
	if got := makeSnippet("some text", "description", []string{"absent"}); got != "description" {
		t.Errorf("got %q, want the meta description", got)
	}
}

func fill(b *testing.B, n int) *Index {
	ix := open(b, true)
	for i := 0; i < n; i++ {
		var sb strings.Builder
		for w := 0; w < 300; w++ {
			fmt.Fprintf(&sb, "w%d ", (i*31+w*w*7)%5000)
		}
		add(b, ix, fmt.Sprint("https://example.tm/", i), "page", sb.String())
	}
	return ix
}

func BenchmarkSearch(b *testing.B) {
	ix := fill(b, 1000)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ix.Search("w7 w100 w2048", 0, 10)
	}
}
