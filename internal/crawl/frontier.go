package crawl

import (
	"encoding/binary"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/ismailhanBaylyev/tap/internal/store"
)

var (
	bFrontier = []byte("frontier") // [pri][when][seq] -> gob(Task)
	bSeen     = []byte("fseen")    // url -> {1=queued, 2=processed}
)

// Task priorities: lower goes first. New pages always go before re-crawls, so a
// site that is not indexed yet is not starved by scheduled revisits.
const (
	priNewDomain byte = 0 // first page of a new domain: widens coverage
	priNewPage   byte = 1 // new pages of known domains
	priRecrawl   byte = 2 // scheduled revisits
)

// Task is a unit of work for the daemon.
type Task struct {
	URL     string
	Depth   int  // depth within the domain (0 after moving to another domain)
	Recrawl bool // scheduled revisit of a page that is already indexed
}

// Frontier is an on-disk queue. It survives restarts, supports priorities (new
// domains first) and delayed tasks (re-crawls).
type Frontier struct {
	db *bolt.DB
}

func NewFrontier(db *bolt.DB) (*Frontier, error) {
	err := db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{bFrontier, bSeen} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return err
			}
		}
		return nil
	})
	return &Frontier{db: db}, err
}

// frontierKey builds a key: priority (1 byte), ready time in unix seconds (8),
// sequence number (8). bbolt sorts keys lexicographically, so the queue order
// comes for free.
func frontierKey(tx *bolt.Tx, pri byte, when int64) ([]byte, error) {
	meta := tx.Bucket(store.BMeta)
	seq := store.MetaGetU64(meta, "fseq") + 1
	if err := store.MetaPutU64(meta, "fseq", seq); err != nil {
		return nil, err
	}
	key := make([]byte, 1+8+8)
	key[0] = pri
	binary.BigEndian.PutUint64(key[1:9], uint64(when))
	binary.BigEndian.PutUint64(key[9:], seq)
	return key, nil
}

// Enqueue adds a task. Normal URLs are deduplicated through bSeen; re-crawl tasks
// are always queued, because their URL has already been processed.
// when is the unix time before which the task must not be handed out.
func (f *Frontier) Enqueue(t Task, pri byte, when int64) error {
	return f.db.Update(func(tx *bolt.Tx) error {
		seen := tx.Bucket(bSeen)
		if !t.Recrawl {
			if seen.Get([]byte(t.URL)) != nil {
				return nil // already queued or processed
			}
			if err := seen.Put([]byte(t.URL), []byte{1}); err != nil {
				return err
			}
		}
		key, err := frontierKey(tx, pri, when)
		if err != nil {
			return err
		}
		enc, err := store.GobEncode(&t)
		if err != nil {
			return err
		}
		return tx.Bucket(bFrontier).Put(key, enc)
	})
}

// Pop takes up to limit ready tasks (when <= now), removes them from the queue and
// marks them as processed. A task is lost if the process dies while working on it.
// That is acceptable for a crawler: the page comes back through links or a re-crawl.
func (f *Frontier) Pop(limit int, now int64) ([]Task, error) {
	var tasks []Task
	err := f.db.Update(func(tx *bolt.Tx) error {
		fb := tx.Bucket(bFrontier)
		seen := tx.Bucket(bSeen)
		c := fb.Cursor()
		var delKeys [][]byte
		for k, v := c.First(); k != nil && len(tasks) < limit; k, v = c.Next() {
			when := int64(binary.BigEndian.Uint64(k[1:9]))
			if when > now {
				// The rest of this priority is not ready yet, but the next
				// priority may have ready tasks, so jump there.
				next := []byte{k[0] + 1}
				k2, v2 := c.Seek(next)
				if k2 == nil {
					break
				}
				k, v = k2, v2
				if int64(binary.BigEndian.Uint64(k[1:9])) > now {
					break
				}
			}
			var t Task
			if err := store.GobDecode(v, &t); err == nil {
				tasks = append(tasks, t)
				_ = seen.Put([]byte(t.URL), []byte{2})
			}
			delKeys = append(delKeys, append([]byte(nil), k...))
		}
		for _, k := range delKeys {
			if err := fb.Delete(k); err != nil {
				return err
			}
		}
		return nil
	})
	return tasks, err
}

// Len returns the number of queued tasks.
func (f *Frontier) Len() int {
	n := 0
	_ = f.db.View(func(tx *bolt.Tx) error {
		n = tx.Bucket(bFrontier).Stats().KeyN
		return nil
	})
	return n
}

// Peek returns the next tasks without removing them (for the admin panel).
func (f *Frontier) Peek(limit int) []Task {
	var tasks []Task
	_ = f.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bFrontier).Cursor()
		for k, v := c.First(); k != nil && len(tasks) < limit; k, v = c.Next() {
			var t Task
			if store.GobDecode(v, &t) == nil {
				tasks = append(tasks, t)
			}
		}
		return nil
	})
	return tasks
}

// nowUnix keeps call sites short.
func nowUnix() int64 { return time.Now().Unix() }
