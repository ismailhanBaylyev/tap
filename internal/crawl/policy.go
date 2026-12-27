package crawl

import (
	"net"
	"strings"
	"sync"

	bolt "go.etcd.io/bbolt"

	"github.com/ismailhanBaylyev/tap/internal/store"
)

// zoneClass is the class of a domain zone.
type zoneClass int

const (
	zoneSkip   zoneClass = iota // never indexed
	zoneAlways                  // .tm and everything below it (.com.tm too), in any language
	zoneLang                    // .com, only if Turkmen content is found
)

// domainStatus is where a domain is in its life cycle.
type domainStatus string

const (
	dsAllowed   domainStatus = "allowed"   // .tm zone, always indexed
	dsProbing   domainStatus = "probing"   // .com on trial: looking for Turkmen
	dsConfirmed domainStatus = "confirmed" // .com with Turkmen content, indexed in full
	dsRejected  domainStatus = "rejected"  // .com without Turkmen content, not indexed
)

// DomainInfo is a domain record in bbolt (bucket "domains").
type DomainInfo struct {
	Host   string // registrable domain (example.com, example.com.tm)
	Status domainStatus
	Zone   string // "tm" | "com"
	Pages  int    // pages indexed
	Probed int    // pages checked while probing
}

var bDomains = []byte("domains")

// classifyHost returns the zone of a host. The port is dropped and IP addresses
// are skipped. allZones=true lets everything through, for local tests.
func classifyHost(host string, allZones bool) zoneClass {
	host = stripPort(strings.ToLower(host))
	if allZones {
		return zoneAlways
	}
	if net.ParseIP(host) != nil {
		return zoneSkip
	}
	if host == "tm" || strings.HasSuffix(host, ".tm") {
		return zoneAlways // covers .com.tm, .edu.tm and subdomains at any level
	}
	if strings.HasSuffix(host, ".com") {
		return zoneLang
	}
	return zoneSkip
}

// registrableDomain returns the main domain that carries the status:
// news.example.com -> example.com; a.b.site.com.tm -> site.com.tm.
// Subdomains inherit it, so a confirmed example.com also confirms
// news.example.com.
func registrableDomain(host string) string {
	host = stripPort(strings.ToLower(host))
	labels := strings.Split(host, ".")
	n := len(labels)
	if n <= 2 {
		return host
	}
	// .com.tm and other two-level suffixes under .tm keep three labels.
	if labels[n-1] == "tm" && n >= 3 && len(labels[n-2]) <= 3 {
		return strings.Join(labels[n-3:], ".")
	}
	return strings.Join(labels[n-2:], ".")
}

func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// DomainStore keeps domain statuses in bbolt with an in-memory cache.
type DomainStore struct {
	db       *bolt.DB
	allZones bool
	mu       sync.RWMutex
	cache    map[string]*DomainInfo
}

func NewDomainStore(db *bolt.DB, allZones bool) (*DomainStore, error) {
	ds := &DomainStore{db: db, allZones: allZones, cache: map[string]*DomainInfo{}}
	err := db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(bDomains)
		if err != nil {
			return err
		}
		return b.ForEach(func(k, v []byte) error {
			var di DomainInfo
			if err := store.GobDecode(v, &di); err == nil {
				ds.cache[string(k)] = &di
			}
			return nil
		})
	})
	return ds, err
}

// Get returns a copy of the domain record of a host and creates the record on
// first use. The result is nil for zones that are not indexed.
func (ds *DomainStore) Get(host string) *DomainInfo {
	reg, zc := registrableDomain(host), classifyHost(host, ds.allZones)
	if zc == zoneSkip {
		return nil
	}
	ds.mu.RLock()
	di, ok := ds.cache[reg]
	if ok {
		cp := *di
		ds.mu.RUnlock()
		return &cp
	}
	ds.mu.RUnlock()

	ds.mu.Lock()
	defer ds.mu.Unlock()
	cp := *ds.getOrCreateLocked(reg, zc)
	return &cp
}

// Update changes a domain record atomically, in memory and on disk.
func (ds *DomainStore) Update(host string, fn func(*DomainInfo)) {
	reg, zc := registrableDomain(host), classifyHost(host, ds.allZones)
	if zc == zoneSkip {
		return
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	di := ds.getOrCreateLocked(reg, zc)
	fn(di)
	ds.saveLocked(di)
}

// getOrCreateLocked returns the cached record. The caller holds ds.mu.
func (ds *DomainStore) getOrCreateLocked(reg string, zc zoneClass) *DomainInfo {
	if di, ok := ds.cache[reg]; ok {
		return di
	}
	di := &DomainInfo{Host: reg}
	switch zc {
	case zoneAlways:
		di.Status, di.Zone = dsAllowed, "tm"
	case zoneLang:
		di.Status, di.Zone = dsProbing, "com"
	}
	if ds.allZones {
		di.Zone = "any"
	}
	ds.cache[reg] = di
	ds.saveLocked(di)
	return di
}

// saveLocked writes a record to disk. The caller holds ds.mu.
func (ds *DomainStore) saveLocked(di *DomainInfo) {
	_ = ds.db.Update(func(tx *bolt.Tx) error {
		enc, err := store.GobEncode(di)
		if err != nil {
			return err
		}
		return tx.Bucket(bDomains).Put([]byte(di.Host), enc)
	})
}

// All returns a snapshot of every domain (for the admin panel).
func (ds *DomainStore) All() []DomainInfo {
	ds.mu.RLock()
	defer ds.mu.RUnlock()
	out := make([]DomainInfo, 0, len(ds.cache))
	for _, di := range ds.cache {
		out = append(out, *di)
	}
	return out
}
