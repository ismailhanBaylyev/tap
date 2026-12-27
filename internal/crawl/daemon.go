package crawl

import (
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/ismailhanBaylyev/tap/internal/index"
	"github.com/ismailhanBaylyev/tap/internal/store"
)

// DaemonConfig is the configuration of the autonomous mode.
type DaemonConfig struct {
	Workers     int
	DelayMs     int           // delay between requests to the same host
	DomainLimit int           // maximum pages per domain
	MaxDepth    int           // depth within a domain
	ProbeLimit  int           // pages of a .com domain to check for Turkmen
	RecrawlBase time.Duration // base re-crawl interval
	AllZones    bool          // test mode without the zone filter
}

// Daemon is an autonomous crawler: it finds new sites through links, follows the
// domain policy and keeps the index up to date.
type Daemon struct {
	idx      *index.Index
	frontier *Frontier
	domains  *DomainStore
	robots   *RobotsCache
	client   *http.Client

	cfgMu sync.RWMutex
	cfg   DaemonConfig

	paused atomic.Bool // set in the admin panel; survives a restart (meta bucket)

	// A resizable worker pool: the panel changes the number of workers without
	// a restart.
	tasks     chan Task
	poolMu    sync.Mutex
	workerWG  sync.WaitGroup
	stopSlots []chan struct{}

	hostMu  sync.Mutex
	lastHit map[string]time.Time // politeness: time of the last request to a host
	stopCh  chan struct{}
	stopped sync.Once
	statsMu sync.Mutex
	fetched int
	indexed int
	removed int
}

// getCfg returns a consistent copy of the settings, which the panel can change.
func (d *Daemon) getCfg() DaemonConfig {
	d.cfgMu.RLock()
	defer d.cfgMu.RUnlock()
	return d.cfg
}

// UpdateSettings applies settings from the admin panel and stores them in the
// database. workers > 0 resizes the pool right away.
func (d *Daemon) UpdateSettings(workers, domainLimit, probeLimit, delayMs int, recrawl time.Duration) {
	d.cfgMu.Lock()
	if workers > 0 {
		if workers > 256 {
			workers = 256 // a sane ceiling
		}
		d.cfg.Workers = workers
	}
	if domainLimit > 0 {
		d.cfg.DomainLimit = domainLimit
	}
	if probeLimit > 0 {
		d.cfg.ProbeLimit = probeLimit
	}
	if delayMs >= 0 {
		d.cfg.DelayMs = delayMs
	}
	if recrawl > 0 {
		d.cfg.RecrawlBase = recrawl
	}
	cfg := d.cfg
	d.cfgMu.Unlock()
	d.resizePool(cfg.Workers)
	_ = d.idx.DB().Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(store.BMeta)
		_ = store.MetaPutU64(meta, "s_workers", uint64(cfg.Workers))
		_ = store.MetaPutU64(meta, "s_domainlimit", uint64(cfg.DomainLimit))
		_ = store.MetaPutU64(meta, "s_probe", uint64(cfg.ProbeLimit))
		_ = store.MetaPutU64(meta, "s_delay", uint64(cfg.DelayMs))
		return store.MetaPutU64(meta, "s_recrawl", uint64(cfg.RecrawlBase.Seconds()))
	})
	log.Printf("settings updated: workers=%d domainlimit=%d probe=%d delay=%dms recrawl=%s",
		cfg.Workers, cfg.DomainLimit, cfg.ProbeLimit, cfg.DelayMs, cfg.RecrawlBase)
}

// resizePool brings the number of workers to n. Extra workers finish their current
// page and stop, missing ones are started.
func (d *Daemon) resizePool(n int) {
	d.poolMu.Lock()
	defer d.poolMu.Unlock()
	for len(d.stopSlots) < n {
		stop := make(chan struct{})
		d.stopSlots = append(d.stopSlots, stop)
		d.workerWG.Add(1)
		go d.worker(stop)
	}
	for len(d.stopSlots) > n {
		last := d.stopSlots[len(d.stopSlots)-1]
		d.stopSlots = d.stopSlots[:len(d.stopSlots)-1]
		close(last)
	}
}

// WorkerCount returns the current pool size.
func (d *Daemon) WorkerCount() int {
	d.poolMu.Lock()
	defer d.poolMu.Unlock()
	return len(d.stopSlots)
}

func (d *Daemon) worker(stop chan struct{}) {
	defer d.workerWG.Done()
	for {
		select {
		case <-stop:
			return
		case t, ok := <-d.tasks:
			if !ok {
				return
			}
			d.process(t)
		}
	}
}

// SetPaused pauses or resumes crawling from the panel. Workers finish their current
// pages; the queue and the index stay as they are. The state is kept in the database.
func (d *Daemon) SetPaused(p bool) {
	d.paused.Store(p)
	_ = d.idx.DB().Update(func(tx *bolt.Tx) error {
		v := uint64(0)
		if p {
			v = 1
		}
		return store.MetaPutU64(tx.Bucket(store.BMeta), "s_paused", v)
	})
	if p {
		log.Println("crawling paused from the panel")
	} else {
		log.Println("crawling resumed from the panel")
	}
}

func (d *Daemon) Paused() bool { return d.paused.Load() }

func NewDaemon(idx *index.Index, cfg DaemonConfig) (*Daemon, error) {
	fr, err := NewFrontier(idx.DB())
	if err != nil {
		return nil, err
	}
	ds, err := NewDomainStore(idx.DB(), cfg.AllZones)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 15 * time.Second}
	d := &Daemon{
		idx:      idx,
		frontier: fr,
		domains:  ds,
		robots:   NewRobotsCache(client, userAgent),
		client:   client,
		cfg:      cfg,
		lastHit:  map[string]time.Time{},
		stopCh:   make(chan struct{}),
		tasks:    make(chan Task),
	}
	// Settings and pause saved by the panel win over command line flags.
	_ = idx.DB().View(func(tx *bolt.Tx) error {
		meta := tx.Bucket(store.BMeta)
		if v := store.MetaGetU64(meta, "s_workers"); v > 0 {
			d.cfg.Workers = int(v)
		}
		if v := store.MetaGetU64(meta, "s_domainlimit"); v > 0 {
			d.cfg.DomainLimit = int(v)
		}
		if v := store.MetaGetU64(meta, "s_probe"); v > 0 {
			d.cfg.ProbeLimit = int(v)
		}
		if v := store.MetaGetU64(meta, "s_delay"); v > 0 {
			d.cfg.DelayMs = int(v)
		}
		if v := store.MetaGetU64(meta, "s_recrawl"); v > 0 {
			d.cfg.RecrawlBase = time.Duration(v) * time.Second
		}
		d.paused.Store(store.MetaGetU64(meta, "s_paused") == 1)
		return nil
	})
	return d, nil
}

// Seed adds start URLs to the queue.
func (d *Daemon) Seed(urls []string) {
	for _, u := range urls {
		d.enqueueURL(normalizeURL(u), 0)
	}
}

// Run is the main loop: it hands frontier tasks to the resizable worker pool until
// the daemon is stopped.
func (d *Daemon) Run() {
	cfg0 := d.getCfg()
	d.resizePool(cfg0.Workers)
	log.Printf("daemon started: workers=%d domainlimit=%d recrawl=%s paused=%v",
		cfg0.Workers, cfg0.DomainLimit, cfg0.RecrawlBase, d.Paused())

	for {
		select {
		case <-d.stopCh:
			d.resizePool(0)
			close(d.tasks)
			d.workerWG.Wait()
			return
		default:
		}
		if d.Paused() {
			time.Sleep(time.Second)
			continue
		}
		batch, err := d.frontier.Pop(d.getCfg().Workers*2, nowUnix())
		if err != nil {
			log.Printf("frontier: %v", err)
			time.Sleep(time.Second)
			continue
		}
		if len(batch) == 0 {
			time.Sleep(2 * time.Second)
			continue
		}
		for _, t := range batch {
			select {
			case d.tasks <- t:
			case <-d.stopCh:
				d.resizePool(0)
				close(d.tasks)
				d.workerWG.Wait()
				return
			}
		}
	}
}

func (d *Daemon) Stop() { d.stopped.Do(func() { close(d.stopCh) }) }

// Domains returns a snapshot of the domains (for the panel).
func (d *Daemon) Domains() []DomainInfo { return d.domains.All() }

// QueuePeek returns the next queued tasks (for the panel).
func (d *Daemon) QueuePeek(n int) []Task { return d.frontier.Peek(n) }

// politeWait makes sure a host is not hit more often than once per DelayMs.
func (d *Daemon) politeWait(host string) {
	delay := time.Duration(d.getCfg().DelayMs) * time.Millisecond
	for {
		d.hostMu.Lock()
		last := d.lastHit[host]
		now := time.Now()
		if now.Sub(last) >= delay {
			d.lastHit[host] = now
			d.hostMu.Unlock()
			return
		}
		wait := delay - now.Sub(last)
		d.hostMu.Unlock()
		time.Sleep(wait)
	}
}

// process handles one task: domain policy, robots.txt, politeness, download, index
// update, link discovery and the next re-crawl.
func (d *Daemon) process(t Task) {
	cfg := d.getCfg()
	u, err := url.Parse(t.URL)
	if err != nil {
		return
	}
	host := u.Host

	di := d.domains.Get(host)
	if di == nil || di.Status == dsRejected {
		return
	}
	if di.Status == dsProbing && di.Probed >= cfg.ProbeLimit {
		d.domains.Update(host, func(x *DomainInfo) {
			if x.Status == dsProbing {
				x.Status = dsRejected
			}
		})
		log.Printf("domain rejected (no Turkmen in %d pages): %s", cfg.ProbeLimit, di.Host)
		return
	}

	if !d.robots.Get(t.URL).Allowed(u.Path) {
		return
	}

	d.politeWait(stripPort(host))

	fr, err := FetchPage(d.client, t.URL)
	if err != nil {
		log.Printf("skip %s: %v", t.URL, err)
		return
	}
	d.statsMu.Lock()
	d.fetched++
	d.statsMu.Unlock()

	prev, wasIndexed := d.idx.GetByURL(t.URL)

	// The page is gone: remove it from the index.
	if fr.Status == http.StatusNotFound || fr.Status == http.StatusGone {
		if wasIndexed {
			_ = d.idx.Remove(t.URL)
			d.domains.Update(host, func(x *DomainInfo) { x.Pages-- })
			d.statsMu.Lock()
			d.removed++
			d.statsMu.Unlock()
			log.Printf("removed from the index (HTTP %d): %s", fr.Status, t.URL)
		}
		return
	}
	if fr.Status != http.StatusOK {
		// Temporary errors (5xx and others): try again at the next re-crawl.
		if t.Recrawl && wasIndexed {
			d.scheduleRecrawl(t.URL, t.Depth, prev.Interval)
		}
		return
	}

	// noindex: the page must not be in the index. Follow links unless nofollow.
	if fr.NoIndex {
		if wasIndexed {
			_ = d.idx.Remove(t.URL)
			d.domains.Update(host, func(x *DomainInfo) { x.Pages-- })
			d.statsMu.Lock()
			d.removed++
			d.statsMu.Unlock()
			log.Printf("removed from the index (noindex): %s", t.URL)
		}
		if !fr.NoFollow {
			d.followLinks(host, t.Depth, fr.Links)
		}
		return
	}

	// Language policy for .com domains that are on trial.
	indexable := true
	if di.Status == dsProbing {
		hasTurkmen := DetectTurkmen(fr.Title + " " + fr.Text)
		d.domains.Update(host, func(x *DomainInfo) {
			x.Probed++
			if hasTurkmen {
				x.Status = dsConfirmed
			}
		})
		if hasTurkmen {
			log.Printf("domain confirmed (Turkmen found): %s", di.Host)
		} else {
			// Do not index the page yet, but schedule a revisit: if another page
			// confirms the domain, this one is indexed then.
			indexable = false
			d.scheduleRecrawl(t.URL, t.Depth, int64(cfg.RecrawlBase.Seconds()))
		}
	}

	if indexable {
		interval := int64(cfg.RecrawlBase.Seconds())
		if t.Recrawl && wasIndexed {
			if prev.Hash == fr.Hash {
				interval = prev.Interval * 2 // unchanged: visit less often
				if max := int64(cfg.RecrawlBase.Seconds()) * 64; interval > max {
					interval = max
				}
			} // changed: back to the base interval
		}
		if err := d.idx.AddDocument(t.URL, fr.Title, fr.Text, fr.Desc, fr.Hash, interval); err != nil {
			log.Printf("index %s: %v", t.URL, err)
			return
		}
		if !wasIndexed {
			d.domains.Update(host, func(x *DomainInfo) { x.Pages++ })
		}
		d.statsMu.Lock()
		d.indexed++
		d.statsMu.Unlock()
		log.Printf("[docs:%d] %s (%s)", d.idx.DocCount(), t.URL, fr.Title)
		d.scheduleRecrawl(t.URL, t.Depth, interval)
	}

	if !fr.NoFollow {
		d.followLinks(host, t.Depth, fr.Links)
	}
}

func (d *Daemon) scheduleRecrawl(pageURL string, depth int, intervalSec int64) {
	if intervalSec <= 0 {
		return
	}
	_ = d.frontier.Enqueue(
		Task{URL: pageURL, Depth: depth, Recrawl: true},
		priRecrawl, nowUnix()+intervalSec,
	)
}

// followLinks queues the links of a page according to the policy.
func (d *Daemon) followLinks(fromHost string, depth int, links []string) {
	fromReg := registrableDomain(fromHost)
	for _, link := range links {
		u, err := url.Parse(link)
		if err != nil {
			continue
		}
		newDepth := depth + 1
		if registrableDomain(u.Host) != fromReg {
			newDepth = 0 // a new domain starts from depth 0
		}
		if newDepth > d.getCfg().MaxDepth {
			continue
		}
		d.enqueueURL(link, newDepth)
	}
}

// enqueueURL is the single entry point for URLs: zone filter, quotas, crawler traps.
func (d *Daemon) enqueueURL(link string, depth int) {
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return
	}
	// Crawler traps: very deep paths and long query strings are usually endless
	// calendars and shop filters.
	if strings.Count(u.Path, "/") > 8 || len(u.Query()) > 3 || len(link) > 300 {
		return
	}

	di := d.domains.Get(u.Host)
	if di == nil || di.Status == dsRejected {
		return
	}
	if di.Pages >= d.getCfg().DomainLimit {
		return
	}

	// New domains go first: coverage matters more than the last pages of a site.
	pri := priNewPage
	if di.Pages == 0 && di.Probed == 0 {
		pri = priNewDomain
	}
	_ = d.frontier.Enqueue(Task{URL: link, Depth: depth}, pri, 0)
}

// DaemonStats is the summary for the admin panel and /stats.
type DaemonStats struct {
	Workers     int   `json:"workers"`
	QueueLen    int   `json:"queue_len"`
	Fetched     int   `json:"fetched"`
	Indexed     int   `json:"indexed"`
	Removed     int   `json:"removed"`
	Paused      bool  `json:"paused"`
	DomainLimit int   `json:"domain_limit"`
	ProbeLimit  int   `json:"probe_limit"`
	DelayMs     int   `json:"delay_ms"`
	RecrawlSec  int64 `json:"recrawl_sec"`
}

func (d *Daemon) Snapshot() DaemonStats {
	cfg := d.getCfg()
	d.statsMu.Lock()
	defer d.statsMu.Unlock()
	return DaemonStats{
		Workers:     d.WorkerCount(),
		QueueLen:    d.frontier.Len(),
		Fetched:     d.fetched,
		Indexed:     d.indexed,
		Removed:     d.removed,
		Paused:      d.Paused(),
		DomainLimit: cfg.DomainLimit,
		ProbeLimit:  cfg.ProbeLimit,
		DelayMs:     cfg.DelayMs,
		RecrawlSec:  int64(cfg.RecrawlBase.Seconds()),
	}
}
