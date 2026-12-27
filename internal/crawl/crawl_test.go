package crawl

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/text/encoding/charmap"

	"github.com/ismailhanBaylyev/tap/internal/index"
)

func openIndex(t *testing.T, path string) *index.Index {
	t.Helper()
	ix, err := index.OpenIndex(path, true)
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func TestRobots(t *testing.T) {
	p := parseRobots(`
User-agent: *
Disallow: /

User-agent: TapBot
Disallow: /blog      # comment
Allow: /blog/public
Sitemap: https://example.tm/map.xml
`, userAgent)
	for path, want := range map[string]bool{
		"/": true, "/blog": false, "/blog/x": false, "/blog/public/1": true,
	} {
		if got := p.Allowed(path); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", path, got, want)
		}
	}
	if !reflect.DeepEqual(p.sitemaps, []string{"https://example.tm/map.xml"}) {
		t.Errorf("sitemaps = %v", p.sitemaps)
	}
	if parseRobots("User-agent: *\nDisallow: /", userAgent).Allowed("/x") {
		t.Error("the * group must apply when there is no group for us")
	}
	if !parseRobots("User-agent: *\nDisallow:", userAgent).Allowed("/x") {
		t.Error("an empty Disallow allows everything")
	}
}

func TestZones(t *testing.T) {
	for host, want := range map[string]zoneClass{
		"site.tm": zoneAlways, "a.b.site.com.tm:8080": zoneAlways, "SITE.COM": zoneLang,
		"site.org": zoneSkip, "10.0.0.1": zoneSkip, "localhost": zoneSkip,
	} {
		if got := classifyHost(host, false); got != want {
			t.Errorf("classifyHost(%q) = %v, want %v", host, got, want)
		}
	}
	for host, want := range map[string]string{
		"news.example.com": "example.com", "a.b.site.com.tm": "site.com.tm",
		"www.turkmen.tm": "turkmen.tm", "site.tm:80": "site.tm",
	} {
		if got := registrableDomain(host); got != want {
			t.Errorf("registrableDomain(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestDetectTurkmen(t *testing.T) {
	for text, want := range map[string]bool{
		"Türkmenistanyň Prezidenti täze ýyl bilen halkymyzy gutlady, welaýatlarda baýramçylyk boldy": true,
		"Türkmenistan is a country in Central Asia":                                                  false,
		"Yeni yılda ülkemizde büyük kutlamalar için hazırlıklar başladı":                             false,
		"Новости Ашхабада и всей страны":                                                             false,
		"": false,
	} {
		if got := DetectTurkmen(text); got != want {
			t.Errorf("DetectTurkmen(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestExtractHTML(t *testing.T) {
	title, text, links, robots, desc, err := ExtractHTML(strings.NewReader(`
<title>News</title><meta name=robots content="NOINDEX">
<meta name="description" content="About us"><nav>Menu</nav>
<h1>Head</h1><p>Body <a href="/a">link</a><script>var x="code"</script>`), "text/html")
	if err != nil {
		t.Fatal(err)
	}
	if title != "News" || desc != "About us" || !strings.Contains(robots, "noindex") {
		t.Errorf("title=%q desc=%q robots=%q", title, desc, robots)
	}
	if text != "Head Body link" {
		t.Errorf("text = %q", text)
	}
	if !reflect.DeepEqual(links, []string{"/a"}) {
		t.Errorf("links = %v", links)
	}
}

func TestExtractDecodesWindows1251(t *testing.T) {
	raw, err := charmap.Windows1251.NewEncoder().String(`<meta charset="windows-1251"><title>Новости</title>Ашхабад`)
	if err != nil {
		t.Fatal(err)
	}
	title, text, _, _, _, err := ExtractHTML(strings.NewReader(raw), "text/html")
	if err != nil || title != "Новости" || text != "Ашхабад" {
		t.Fatalf("title=%q text=%q err=%v", title, text, err)
	}
}

func TestExtractRecoversFromUnclosedTitle(t *testing.T) {
	title, text, links, _, _, err := ExtractHTML(strings.NewReader(
		`<title>Shop<p>Goods <a href="/cart">cart</a><script>bad()</script>`), "text/html")
	if err != nil {
		t.Fatal(err)
	}
	if title != "Shop" || !strings.Contains(text, "Goods") || strings.Contains(text, "bad") {
		t.Errorf("title=%q text=%q", title, text)
	}
	if !reflect.DeepEqual(links, []string{"/cart"}) {
		t.Errorf("links = %v", links)
	}
}

func popURLs(t *testing.T, f *Frontier, limit int, now int64) []string {
	t.Helper()
	ts, err := f.Pop(limit, now)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, x := range ts {
		out = append(out, x.URL)
	}
	return out
}

func TestFrontier(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	ix := openIndex(t, path)
	f, err := NewFrontier(ix.DB())
	if err != nil {
		t.Fatal(err)
	}
	enq := func(url string, recrawl bool, pri byte, when int64) {
		if err := f.Enqueue(Task{URL: url, Recrawl: recrawl}, pri, when); err != nil {
			t.Fatal(err)
		}
	}
	enq("again", true, priRecrawl, 100)
	enq("later", true, priRecrawl, 900)
	enq("page", false, priNewPage, 0)
	enq("page", false, priNewPage, 0) // duplicate
	enq("domain", false, priNewDomain, 0)

	// The queue must survive a restart.
	ix.Close()
	ix = openIndex(t, path)
	defer ix.Close()
	if f, err = NewFrontier(ix.DB()); err != nil {
		t.Fatal(err)
	}
	if got := popURLs(t, f, 10, 500); !reflect.DeepEqual(got, []string{"domain", "page", "again"}) {
		t.Errorf("first pop = %v", got)
	}
	if got := popURLs(t, f, 10, 500); len(got) != 0 {
		t.Errorf("a delayed task came too early: %v", got)
	}
	if got := popURLs(t, f, 10, 1000); !reflect.DeepEqual(got, []string{"later"}) {
		t.Errorf("last pop = %v", got)
	}
}
