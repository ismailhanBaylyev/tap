// Package web is the HTTP layer: search, API and admin panel.
// All markup lives in views/ and is embedded into the binary.
package web

import (
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/ismailhanBaylyev/tap/internal/crawl"
	"github.com/ismailhanBaylyev/tap/internal/index"
	"github.com/ismailhanBaylyev/tap/views"
)

const pageSize = 10

type Server struct {
	idx       *index.Index
	crawler   *crawl.Crawler
	daemon    *crawl.Daemon // nil when started without -daemon
	adminPass string        // basic auth for the panel and /crawl; empty means no password
	homeTmpl  *template.Template
}

func NewServer(idx *index.Index, crawler *crawl.Crawler, daemon *crawl.Daemon, adminPass string) *Server {
	tmpl := template.Must(template.New("index.html").Funcs(template.FuncMap{
		"add": func(a, b int) int { return a + b },
		"sub": func(a, b int) int { return a - b },
	}).ParseFS(views.FS, "home/index.html"))
	return &Server{idx: idx, crawler: crawler, daemon: daemon, adminPass: adminPass, homeTmpl: tmpl}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleHome)
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServerFS(views.FS)))
	mux.HandleFunc("GET /search", s.handleSearch)
	mux.HandleFunc("GET /crawl", s.auth(s.handleCrawl))
	mux.HandleFunc("GET /stats", s.handleStats)
	mux.HandleFunc("GET /admin", s.auth(s.handleAdmin))
	mux.HandleFunc("GET /admin/data.json", s.auth(s.handleAdminData))
	mux.HandleFunc("POST /admin/control", s.auth(s.handleAdminControl))
	mux.HandleFunc("POST /admin/settings", s.auth(s.handleAdminSettings))
	return mux
}

// auth wraps a handler with optional basic auth (the -adminpass flag).
func (s *Server) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.adminPass != "" {
			_, pass, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(s.adminPass)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Tap admin"`)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		}
		h(w, r)
	}
}

// GET /search?q=query&page=1 returns JSON, or HTML with format=html
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 50 {
		limit = pageSize
	}
	results, total := s.idx.Search(q, (page-1)*limit, limit)
	if results == nil {
		results = []index.SearchResult{}
	}

	if r.URL.Query().Get("format") == "html" {
		s.renderResults(w, q, page, limit, total, results)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query":   q,
		"page":    page,
		"total":   total,
		"count":   len(results),
		"results": results,
	})
}

// GET /crawl?url=https://...&pages=20&depth=2
func (s *Server) handleCrawl(w http.ResponseWriter, r *http.Request) {
	u := r.URL.Query().Get("url")
	if u == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the url parameter is required"})
		return
	}
	if s.daemon != nil {
		s.daemon.Seed(splitCSV(u))
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "added to the daemon queue"})
		return
	}
	if s.crawler.IsRunning() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a crawl is already running"})
		return
	}
	pages, _ := strconv.Atoi(r.URL.Query().Get("pages"))
	depth := -1
	if d, err := strconv.Atoi(r.URL.Query().Get("depth")); err == nil {
		depth = d
	}
	s.crawler.SetLimits(pages, depth)
	go func() {
		n := s.crawler.Crawl(splitCSV(u))
		log.Printf("crawl of %s finished: +%d pages", u, n)
	}()
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "crawl started in the background"})
}

// GET /stats
func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"documents":     s.idx.DocCount(),
		"unique_terms":  s.idx.TermCount(),
		"crawl_running": s.crawler != nil && s.crawler.IsRunning(),
	}
	if s.daemon != nil {
		out["daemon"] = s.daemon.Snapshot()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.renderResults(w, "", 1, pageSize, 0, nil)
}

func (s *Server) renderResults(w http.ResponseWriter, query string, page, limit, total int, results []index.SearchResult) {
	pages := (total + limit - 1) / limit
	var nums []int
	for p := page - 3; p <= page+3; p++ {
		if p >= 1 && p <= pages {
			nums = append(nums, p)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = s.homeTmpl.Execute(w, map[string]any{
		"Query":    query,
		"QueryEsc": template.URLQueryEscaper(query),
		"Page":     page,
		"Pages":    pages,
		"Total":    total,
		"Results":  results,
		"PageNums": nums,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
