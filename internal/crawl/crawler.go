package crawl

import (
	"crypto/sha1"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ismailhanBaylyev/tap/internal/index"
)

const userAgent = "TapBot/1.0 (+https://github.com/ismailhanBaylyev/tap)"

type CrawlerConfig struct {
	MaxPages   int
	MaxDepth   int
	Workers    int
	DelayMs    int
	SameHost   bool
	UseRobots  bool // respect robots.txt
	UseSitemap bool // take URLs from sitemap.xml
}

type Crawler struct {
	idx    *index.Index
	cfg    CrawlerConfig
	client *http.Client
	robots *RobotsCache

	mu      sync.Mutex
	running bool
}

func NewCrawler(idx *index.Index, cfg CrawlerConfig) *Crawler {
	client := &http.Client{
		Timeout: 15 * time.Second,
	}
	return &Crawler{
		idx:    idx,
		cfg:    cfg,
		client: client,
		robots: NewRobotsCache(client, userAgent),
	}
}

type crawlTask struct {
	url   string
	depth int
}

// SetLimits changes the limits of the one-shot crawl (used by the /crawl API).
func (c *Crawler) SetLimits(pages, depth int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return
	}
	if pages > 0 {
		c.cfg.MaxPages = pages
	}
	if depth >= 0 {
		c.cfg.MaxDepth = depth
	}
}

// IsRunning reports whether a crawl is in progress.
func (c *Crawler) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// Crawl walks pages starting from seeds and returns how many were indexed.
// Only one crawl can run at a time.
func (c *Crawler) Crawl(seeds []string) int {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return 0
	}
	c.running = true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
	}()

	var (
		visited   = make(map[string]bool)
		visitedMu sync.Mutex
		indexed   int
		countMu   sync.Mutex
		queue     = make(chan crawlTask, 10000)
		wg        sync.WaitGroup
		pending   sync.WaitGroup // tasks that are queued or in progress
	)

	allowedHosts := make(map[string]bool)
	for _, s := range seeds {
		if u, err := url.Parse(s); err == nil {
			allowedHosts[u.Host] = true
		}
	}

	enqueue := func(raw string, depth int) {
		visitedMu.Lock()
		if visited[raw] {
			visitedMu.Unlock()
			return
		}
		visited[raw] = true
		visitedMu.Unlock()

		// Paths forbidden by robots.txt never enter the queue.
		if c.cfg.UseRobots {
			if u, err := url.Parse(raw); err == nil {
				if !c.robots.Get(raw).Allowed(u.Path) {
					log.Printf("robots.txt disallows: %s", raw)
					return
				}
			}
		}

		pending.Add(1)
		select {
		case queue <- crawlTask{raw, depth}:
		default:
			pending.Done() // the queue is full: skip the URL
		}
	}

	worker := func() {
		defer wg.Done()
		for task := range queue {
			func() {
				defer pending.Done()

				countMu.Lock()
				if indexed >= c.cfg.MaxPages {
					countMu.Unlock()
					return
				}
				countMu.Unlock()

				fr, err := FetchPage(c.client, task.url)
				if err != nil {
					log.Printf("skip %s: %v", task.url, err)
					return
				}
				if fr.Status != http.StatusOK {
					log.Printf("skip %s: HTTP %d", task.url, fr.Status)
					return
				}
				if fr.NoIndex {
					log.Printf("noindex: %s", task.url)
					return
				}
				title, text, links := fr.Title, fr.Text, fr.Links

				countMu.Lock()
				if indexed >= c.cfg.MaxPages {
					countMu.Unlock()
					return
				}
				indexed++
				n := indexed
				countMu.Unlock()

				if err := c.idx.AddDocument(task.url, title, text, fr.Desc, fr.Hash, 0); err != nil {
					log.Printf("index %s: %v", task.url, err)
				} else {
					log.Printf("[%d/%d] %s (%s)", n, c.cfg.MaxPages, task.url, title)
				}

				if task.depth < c.cfg.MaxDepth {
					for _, link := range links {
						u, err := url.Parse(link)
						if err != nil {
							continue
						}
						if c.cfg.SameHost && !allowedHosts[u.Host] {
							continue
						}
						enqueue(link, task.depth+1)
					}
				}

				time.Sleep(time.Duration(c.cfg.DelayMs) * time.Millisecond)
			}()
		}
	}

	for i := 0; i < c.cfg.Workers; i++ {
		wg.Add(1)
		go worker()
	}

	for _, s := range seeds {
		enqueue(normalizeURL(s), 0)
	}

	// Add pages from the sitemap of every seed host.
	if c.cfg.UseSitemap {
		for _, s := range seeds {
			for _, pageURL := range c.discoverSitemapURLs(s) {
				if c.cfg.SameHost {
					if u, err := url.Parse(pageURL); err != nil || !allowedHosts[u.Host] {
						continue
					}
				}
				enqueue(pageURL, 0)
			}
		}
	}

	// Close the queue once every queued task is done.
	pending.Wait()
	close(queue)
	wg.Wait()

	return indexed
}

// discoverSitemapURLs looks for sitemaps: first the Sitemap: lines of robots.txt,
// then the default /sitemap.xml. It returns page URLs.
func (c *Crawler) discoverSitemapURLs(seed string) []string {
	u, err := url.Parse(seed)
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host

	var sitemaps []string
	if p := c.robots.Get(seed); p != nil && len(p.sitemaps) > 0 {
		sitemaps = p.sitemaps
	} else {
		sitemaps = []string{origin + "/sitemap.xml"}
	}

	var pages []string
	for _, sm := range sitemaps {
		urls := FetchSitemap(c.client, userAgent, sm, c.cfg.MaxPages)
		if len(urls) > 0 {
			log.Printf("sitemap %s: %d URLs", sm, len(urls))
		}
		pages = append(pages, urls...)
		if len(pages) >= c.cfg.MaxPages {
			break
		}
	}
	return pages
}

var reSpaces = regexp.MustCompile(`\s+`)

func cleanText(s string) string {
	s = reSpaces.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// FetchResult is a downloaded and parsed page.
type FetchResult struct {
	Status   int // HTTP status (404 and 410 mean the page is gone)
	Title    string
	Text     string
	Links    []string // absolute and normalized
	NoIndex  bool     // meta robots noindex or X-Robots-Tag: noindex
	NoFollow bool     // nofollow: do not follow links
	Hash     string   // sha1 of the text, used by the re-crawl scheduler
	Desc     string   // meta description / og:description
}

// FetchPage downloads and parses a page. It returns an error only for network and
// parsing problems. HTTP statuses such as 404 are reported in FetchResult.Status,
// so the caller can remove the page from the index.
func FetchPage(client *http.Client, pageURL string) (*FetchResult, error) {
	req, err := http.NewRequest("GET", pageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "text/html")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	fr := &FetchResult{Status: resp.StatusCode}
	robotsHeader := strings.ToLower(resp.Header.Get("X-Robots-Tag"))
	if strings.Contains(robotsHeader, "noindex") {
		fr.NoIndex = true
	}
	if strings.Contains(robotsHeader, "nofollow") {
		fr.NoFollow = true
	}

	if resp.StatusCode != http.StatusOK {
		return fr, nil
	}
	ct := resp.Header.Get("Content-Type")
	if ct != "" && !strings.Contains(ct, "text/html") && !strings.Contains(ct, "text/plain") {
		return nil, &skipError{"not HTML: " + ct}
	}

	// A real HTML parser copes with broken markup and decodes windows-1251 and
	// other charsets.
	limited := io.LimitReader(resp.Body, 2<<20) // 2 MB at most
	title, text, hrefs, robotsMeta, desc, err := ExtractHTML(limited, ct)
	if err != nil {
		return nil, err
	}
	if strings.Contains(robotsMeta, "noindex") {
		fr.NoIndex = true
	}
	if strings.Contains(robotsMeta, "nofollow") {
		fr.NoFollow = true
	}
	if title == "" {
		title = pageURL
	}
	fr.Title = title
	fr.Text = text
	fr.Desc = desc
	sum := sha1.Sum([]byte(text))
	fr.Hash = hex.EncodeToString(sum[:])

	// Turn links into absolute URLs.
	base, _ := url.Parse(pageURL)
	for _, href := range hrefs {
		if strings.HasPrefix(href, "javascript:") || strings.HasPrefix(href, "mailto:") {
			continue
		}
		u, err := url.Parse(href)
		if err != nil {
			continue
		}
		abs := base.ResolveReference(u)
		if abs.Scheme != "http" && abs.Scheme != "https" {
			continue
		}
		fr.Links = append(fr.Links, normalizeURL(abs.String()))
	}

	return fr, nil
}

// normalizeURL drops the fragment and the trailing slash.
func normalizeURL(s string) string {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSuffix(s, "/")
}

type skipError struct{ msg string }

func (e *skipError) Error() string { return e.msg }
