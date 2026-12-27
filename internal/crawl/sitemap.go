package crawl

import (
	"compress/gzip"
	"encoding/xml"
	"io"
	"net/http"
	"strings"
)

// sitemapXML covers both formats: <urlset> and <sitemapindex>.
type sitemapXML struct {
	XMLName  xml.Name     `xml:""`
	URLs     []sitemapLoc `xml:"url"`     // urlset
	Sitemaps []sitemapLoc `xml:"sitemap"` // sitemapindex
}

type sitemapLoc struct {
	Loc string `xml:"loc"`
}

// FetchSitemap downloads a sitemap and returns its page URLs, at most limit.
// For a sitemapindex it also loads nested sitemaps, one level deep.
func FetchSitemap(client *http.Client, agent, sitemapURL string, limit int) []string {
	return fetchSitemapDepth(client, agent, sitemapURL, limit, 0)
}

func fetchSitemapDepth(client *http.Client, agent, sitemapURL string, limit, depth int) []string {
	if limit <= 0 || depth > 1 {
		return nil
	}
	req, err := http.NewRequest("GET", sitemapURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", agent)
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}

	var reader io.Reader = io.LimitReader(resp.Body, 10<<20)
	// sitemap.xml.gz support.
	if strings.HasSuffix(sitemapURL, ".gz") ||
		strings.Contains(resp.Header.Get("Content-Type"), "gzip") {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return nil
		}
		defer gz.Close()
		reader = gz
	}

	var sm sitemapXML
	if err := xml.NewDecoder(reader).Decode(&sm); err != nil {
		return nil
	}

	var out []string
	for _, u := range sm.URLs {
		if len(out) >= limit {
			return out
		}
		if loc := strings.TrimSpace(u.Loc); loc != "" {
			out = append(out, normalizeURL(loc))
		}
	}
	// Nested sitemaps of a sitemapindex.
	for _, s := range sm.Sitemaps {
		if len(out) >= limit {
			break
		}
		if loc := strings.TrimSpace(s.Loc); loc != "" {
			out = append(out, fetchSitemapDepth(client, agent, loc, limit-len(out), depth+1)...)
		}
	}
	return out
}
