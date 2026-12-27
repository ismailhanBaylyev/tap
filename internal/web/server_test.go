package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ismailhanBaylyev/tap/internal/crawl"
	"github.com/ismailhanBaylyev/tap/internal/index"
)

func newServer(t *testing.T, pass string) http.Handler {
	t.Helper()
	ix, err := index.OpenIndex(filepath.Join(t.TempDir(), "index.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	if err := ix.AddDocument("https://example.tm/1", "<b>Cotton</b>", "cotton market", "", "", 0); err != nil {
		t.Fatal(err)
	}
	return NewServer(ix, crawl.NewCrawler(ix, crawl.CrawlerConfig{}), nil, pass).Routes()
}

func get(h http.Handler, url, pass string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", url, nil)
	if pass != "" {
		r.SetBasicAuth("admin", pass)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestSearchJSON(t *testing.T) {
	var out struct {
		Total   int
		Results []index.SearchResult
	}
	w := get(newServer(t, ""), "/search?q=cotton", "")
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || out.Results[0].URL != "https://example.tm/1" {
		t.Errorf("unexpected response %+v", out)
	}
}

func TestSearchHTMLEscapesCrawledContent(t *testing.T) {
	w := get(newServer(t, ""), "/search?q=cotton&format=html", "")
	if b := w.Body.String(); strings.Contains(b, "<b>Cotton</b>") || !strings.Contains(b, "&lt;b&gt;Cotton") {
		t.Error("the page title is not escaped")
	}
}

func TestAdminAndCrawlNeedPassword(t *testing.T) {
	h := newServer(t, "secret")
	for _, url := range []string{"/admin", "/admin/data.json", "/crawl"} {
		for pass, want := range map[string]bool{"": false, "wrong": false, "secret": true} {
			if got := get(h, url, pass).Code != http.StatusUnauthorized; got != want {
				t.Errorf("%s with password %q: allowed = %v, want %v", url, pass, got, want)
			}
		}
	}
	if get(h, "/search?q=x", "").Code != http.StatusOK {
		t.Error("search must stay public")
	}
}
