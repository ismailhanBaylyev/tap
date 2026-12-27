package web

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/ismailhanBaylyev/tap/internal/crawl"
	"github.com/ismailhanBaylyev/tap/views"
)

// handleAdmin serves GET /admin: the panel page from views/.
func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	data, err := views.FS.ReadFile("admin/index.html")
	if err != nil {
		http.Error(w, "admin page not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

// handleAdminData serves GET /admin/data.json: everything the panel needs in one
// response. Filtering, search and pagination happen in the browser.
func (s *Server) handleAdminData(w http.ResponseWriter, r *http.Request) {
	var stats crawl.DaemonStats
	var queue []crawl.Task
	var domains []crawl.DomainInfo
	daemonOn := s.daemon != nil
	if daemonOn {
		stats = s.daemon.Snapshot()
		queue = s.daemon.QueuePeek(200)
		domains = s.daemon.Domains()
		sort.Slice(domains, func(i, j int) bool { return domains[i].Pages > domains[j].Pages })
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"daemon_on": daemonOn,
		"stats":     stats,
		"docs":      s.idx.DocCount(),
		"terms":     s.idx.TermCount(),
		"domains":   domains,
		"queue":     queue,
		"recent":    s.idx.RecentDocs(200),
	})
}

// handleAdminControl serves POST /admin/control  action=pause|resume
func (s *Server) handleAdminControl(w http.ResponseWriter, r *http.Request) {
	if s.daemon == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the daemon is not running (start with -daemon)"})
		return
	}
	switch r.FormValue("action") {
	case "pause":
		s.daemon.SetPaused(true)
	case "resume":
		s.daemon.SetPaused(false)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "action: pause|resume"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"paused": s.daemon.Paused()})
}

// handleAdminSettings serves POST /admin/settings
// workers=&domainlimit=&probe=&delay=&recrawl_h=
func (s *Server) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	if s.daemon == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the daemon is not running (start with -daemon)"})
		return
	}
	wk, _ := strconv.Atoi(r.FormValue("workers"))
	dl, _ := strconv.Atoi(r.FormValue("domainlimit"))
	pr, _ := strconv.Atoi(r.FormValue("probe"))
	dm, err := strconv.Atoi(r.FormValue("delay"))
	if err != nil {
		dm = -1
	}
	var rc time.Duration
	if h, err := strconv.ParseFloat(r.FormValue("recrawl_h"), 64); err == nil && h > 0 {
		rc = time.Duration(h * float64(time.Hour))
	}
	s.daemon.UpdateSettings(wk, dl, pr, dm, rc)
	writeJSON(w, http.StatusOK, map[string]any{"stats": s.daemon.Snapshot()})
}
