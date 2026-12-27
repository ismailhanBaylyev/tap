package crawl

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ismailhanBaylyev/tap/internal/index"
)

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func found(ix *index.Index, q string) bool {
	_, n := ix.Search(q, 0, 10)
	return n > 0
}

func site(gone *atomic.Bool, hits *sync.Map) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Store(r.URL.Path, true)
		}
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/robots.txt":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "User-agent: *\nDisallow: /private")
		case "/sitemap.xml":
			fmt.Fprintf(w, "<urlset><url><loc>http://%s/orphan</loc></url></urlset>", r.Host)
		case "/", "":
			fmt.Fprint(w, `<title>Home</title>welcome <a href="/a">a</a> <a href="/private/x">x</a> <a href="/hidden">h</a>`)
		case "/a":
			if gone != nil && gone.Load() {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, "<title>A</title>alphaword")
		case "/hidden":
			w.Header().Set("X-Robots-Tag", "noindex")
			fmt.Fprint(w, "secretword")
		case "/orphan":
			fmt.Fprint(w, "orphanword")
		case "/private/x":
			fmt.Fprint(w, "privateword")
		default:
			http.NotFound(w, r)
		}
	})
}

func TestOneShotCrawl(t *testing.T) {
	var hits sync.Map
	srv := httptest.NewServer(site(nil, &hits))
	defer srv.Close()
	ix := openIndex(t, filepath.Join(t.TempDir(), "index.db"))
	defer ix.Close()

	c := NewCrawler(ix, CrawlerConfig{MaxPages: 20, MaxDepth: 3, Workers: 4, SameHost: true, UseRobots: true, UseSitemap: true})
	if n := c.Crawl([]string{srv.URL}); n != 3 {
		t.Errorf("indexed %d pages, want 3", n)
	}
	for word, want := range map[string]bool{"welcome": true, "alphaword": true, "orphanword": true, "secretword": false, "privateword": false} {
		if got := found(ix, word); got != want {
			t.Errorf("found(%q) = %v, want %v", word, got, want)
		}
	}
	if _, ok := hits.Load("/private/x"); ok {
		t.Error("a path forbidden by robots.txt was requested")
	}
}

// The daemon finds pages through links, drops a page once it answers 404, and
// can be resized and paused while it works.
func TestDaemonKeepsIndexFresh(t *testing.T) {
	var gone atomic.Bool
	srv := httptest.NewServer(site(&gone, nil))
	defer srv.Close()
	ix := openIndex(t, filepath.Join(t.TempDir(), "index.db"))
	defer ix.Close()

	d, err := NewDaemon(ix, DaemonConfig{Workers: 2, DomainLimit: 50, MaxDepth: 3, ProbeLimit: 5, RecrawlBase: time.Second, AllZones: true})
	if err != nil {
		t.Fatal(err)
	}
	d.Seed([]string{srv.URL})
	done := make(chan struct{})
	go func() { d.Run(); close(done) }()

	waitFor(t, "page /a in the index", func() bool { return found(ix, "alphaword") })
	d.UpdateSettings(6, 0, 0, -1, 0)
	if n := d.WorkerCount(); n != 6 {
		t.Errorf("WorkerCount = %d, want 6", n)
	}
	_, _, _ = d.Domains(), d.QueuePeek(10), d.Snapshot()

	gone.Store(true)
	waitFor(t, "page /a removed after 404", func() bool { return !found(ix, "alphaword") })
	if found(ix, "secretword") || found(ix, "privateword") {
		t.Error("noindex or disallowed content is in the index")
	}

	d.SetPaused(true)
	d.Stop()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon did not stop")
	}
}

func TestDotComNeedsTurkmenContent(t *testing.T) {
	pages := map[string]string{
		"english.com": "This is an ordinary English page about gardening",
		"turkmen.com": "Türkmenistanyň täze ýyl habarlary bilen welaýat boýunça baýramçylyk boldy",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if strings.HasSuffix(r.URL.Path, "robots.txt") {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, pages[r.Host])
	}))
	defer srv.Close()
	ix := openIndex(t, filepath.Join(t.TempDir(), "index.db"))
	defer ix.Close()

	d, err := NewDaemon(ix, DaemonConfig{Workers: 1, DomainLimit: 50, MaxDepth: 3, ProbeLimit: 1, RecrawlBase: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	// Send every host to the test server.
	d.client.Transport = &http.Transport{Proxy: nil, DialContext: dialTo(srv.Listener.Addr().String())}
	for _, h := range []string{"english.com", "turkmen.com", "site.org"} {
		d.Seed([]string{"http://" + h})
	}
	if n := d.frontier.Len(); n != 2 {
		t.Fatalf("queue has %d tasks, want 2: .org is outside the zones", n)
	}
	tasks, _ := d.frontier.Pop(10, nowUnix())
	for _, x := range tasks {
		d.process(x)
	}
	d.process(Task{URL: "http://english.com/next"})
	if s := d.domains.Get("turkmen.com").Status; s != dsConfirmed {
		t.Errorf("turkmen.com is %q, want confirmed", s)
	}
	if s := d.domains.Get("english.com").Status; s != dsRejected {
		t.Errorf("english.com is %q, want rejected", s)
	}
	if ix.DocCount() != 1 {
		t.Errorf("DocCount = %d, want 1", ix.DocCount())
	}
}
