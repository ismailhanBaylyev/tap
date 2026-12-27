// Package index is the search index: an inverted index on top of bbolt,
// tokenization with stemming, and BM25 search with pagination.
package index

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	bolt "go.etcd.io/bbolt"

	"github.com/ismailhanBaylyev/tap/internal/store"
)

// bbolt buckets.
var (
	bMeta     = store.BMeta
	bDocs     = []byte("docs")     // id -> gob(Document)
	bByURL    = []byte("byurl")    // url -> id
	bPostings = []byte("postings") // term -> gob(map[int]int), frequency per document
	bDocTerms = []byte("docterms") // id -> gob([]string), unique terms of the document
	bDocLen   = []byte("doclen")   // id -> uvarint length (BM25 does not have to read the text)
)

// Document is a stored page.
type Document struct {
	ID        int
	URL       string
	Title     string
	Text      string // cleaned text (for snippets)
	Len       int    // number of tokens
	Desc      string // meta description, the fallback snippet
	Hash      string // sha1 of the text: has the page changed?
	LastVisit int64  // unix time of the last indexing
	Interval  int64  // seconds until the next re-crawl (0 = not scheduled)
}

// Index is a search index on top of bbolt. Everything stays on disk, changes are
// transactional, and the index is never loaded into memory as a whole.
type Index struct {
	db      *bolt.DB
	stemmed bool
}

// OpenIndex opens the index file or creates it. The stemming mode is stored when
// the file is created and read back later, so stemmed and raw terms never mix.
func OpenIndex(path string, stemmed bool) (*Index, error) {
	db, err := bolt.Open(path, 0o644, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		return nil, err
	}
	ix := &Index{db: db}
	err = db.Update(func(tx *bolt.Tx) error {
		for _, name := range [][]byte{bMeta, bDocs, bByURL, bPostings, bDocTerms, bDocLen} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		meta := tx.Bucket(bMeta)
		if v := meta.Get([]byte("stemmed")); v != nil {
			ix.stemmed = v[0] == 1
			if ix.stemmed != stemmed {
				log.Printf("WARNING: index %s was built with stem=%v, the flag -stem=%v is ignored. "+
					"To change the mode, delete the index file and crawl again.",
					path, ix.stemmed, stemmed)
			}
			return nil
		}
		ix.stemmed = stemmed
		b := byte(0)
		if stemmed {
			b = 1
		}
		return meta.Put([]byte("stemmed"), []byte{b})
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return ix, nil
}

func (ix *Index) Close() error { return ix.db.Close() }

// StemmedMode reports whether this index uses stemming.
func (ix *Index) StemmedMode() bool { return ix.stemmed }

// Tokenize splits text into lower-case words: letters and digits of any alphabet.
func Tokenize(text string) []string {
	var tokens []string
	var cur strings.Builder
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(unicode.ToLower(r))
		} else if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// terms tokenizes and stems (if stemming is on). Documents and queries go through
// the same function, so their stems match.
func (ix *Index) terms(text string) []string {
	tokens := Tokenize(text)
	if ix.stemmed {
		tokens = StemTokens(tokens)
	}
	return tokens
}

// --- Writing ---

// AddDocument adds a page or replaces its previous version. It is one transaction:
// the page is indexed completely, or the index stays as it was.
func (ix *Index) AddDocument(url, title, text, desc, hash string, intervalSec int64) error {
	tokens := ix.terms(title + " " + text)

	// Term frequencies of the document.
	freq := make(map[string]int, len(tokens))
	for _, t := range tokens {
		freq[t]++
	}

	snippetText := text
	if len(snippetText) > 5000 {
		cut := 5000
		for cut > 0 && (snippetText[cut]&0xC0) == 0x80 {
			cut--
		}
		snippetText = snippetText[:cut]
	}

	return ix.db.Update(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bMeta)

		// The URL is already indexed: remove the old version.
		if old := tx.Bucket(bByURL).Get([]byte(url)); old != nil {
			if err := removeDocTx(tx, old); err != nil {
				return err
			}
		}

		id := int(store.MetaGetU64(meta, "next_id"))
		if err := store.MetaPutU64(meta, "next_id", uint64(id)+1); err != nil {
			return err
		}

		doc := &Document{
			ID: id, URL: url, Title: title, Text: snippetText, Len: len(tokens),
			Desc: desc, Hash: hash, LastVisit: time.Now().Unix(), Interval: intervalSec,
		}
		docBytes, err := store.GobEncode(doc)
		if err != nil {
			return err
		}
		key := store.Itob(id)
		if err := tx.Bucket(bDocs).Put(key, docBytes); err != nil {
			return err
		}
		if err := tx.Bucket(bByURL).Put([]byte(url), key); err != nil {
			return err
		}
		lenBuf := make([]byte, binary.MaxVarintLen64)
		n := binary.PutUvarint(lenBuf, uint64(len(tokens)))
		if err := tx.Bucket(bDocLen).Put(key, lenBuf[:n]); err != nil {
			return err
		}

		// Postings: read, modify and write term by term.
		postings := tx.Bucket(bPostings)
		termList := make([]string, 0, len(freq))
		for term, tf := range freq {
			termList = append(termList, term)
			m := map[int]int{}
			if raw := postings.Get([]byte(term)); raw != nil {
				if err := store.GobDecode(raw, &m); err != nil {
					return err
				}
			}
			m[id] = tf
			enc, err := store.GobEncode(m)
			if err != nil {
				return err
			}
			if err := postings.Put([]byte(term), enc); err != nil {
				return err
			}
		}
		termsBytes, err := store.GobEncode(termList)
		if err != nil {
			return err
		}
		if err := tx.Bucket(bDocTerms).Put(key, termsBytes); err != nil {
			return err
		}

		// Counters for BM25.
		if err := store.MetaPutU64(meta, "doc_count", store.MetaGetU64(meta, "doc_count")+1); err != nil {
			return err
		}
		return store.MetaPutU64(meta, "total_len", store.MetaGetU64(meta, "total_len")+uint64(len(tokens)))
	})
}

// removeDocTx removes a document inside an open transaction.
func removeDocTx(tx *bolt.Tx, key []byte) error {
	docsB := tx.Bucket(bDocs)
	raw := docsB.Get(key)
	if raw == nil {
		return nil
	}
	var doc Document
	if err := store.GobDecode(raw, &doc); err != nil {
		return err
	}

	// Remove the document from the postings of its terms.
	var termList []string
	if tRaw := tx.Bucket(bDocTerms).Get(key); tRaw != nil {
		if err := store.GobDecode(tRaw, &termList); err != nil {
			return err
		}
	}
	postings := tx.Bucket(bPostings)
	for _, term := range termList {
		pRaw := postings.Get([]byte(term))
		if pRaw == nil {
			continue
		}
		m := map[int]int{}
		if err := store.GobDecode(pRaw, &m); err != nil {
			return err
		}
		delete(m, doc.ID)
		if len(m) == 0 {
			if err := postings.Delete([]byte(term)); err != nil {
				return err
			}
			continue
		}
		enc, err := store.GobEncode(m)
		if err != nil {
			return err
		}
		if err := postings.Put([]byte(term), enc); err != nil {
			return err
		}
	}

	for _, b := range [][]byte{bDocs, bByURL, bDocTerms, bDocLen} {
		bucket := tx.Bucket(b)
		k := key
		if bytes.Equal(b, bByURL) {
			k = []byte(doc.URL)
		}
		if err := bucket.Delete(k); err != nil {
			return err
		}
	}

	meta := tx.Bucket(bMeta)
	if dc := store.MetaGetU64(meta, "doc_count"); dc > 0 {
		if err := store.MetaPutU64(meta, "doc_count", dc-1); err != nil {
			return err
		}
	}
	if tl := store.MetaGetU64(meta, "total_len"); tl >= uint64(doc.Len) {
		if err := store.MetaPutU64(meta, "total_len", tl-uint64(doc.Len)); err != nil {
			return err
		}
	}
	return nil
}

// Remove deletes a page from the index by URL (404, 410 or noindex).
func (ix *Index) Remove(url string) error {
	return ix.db.Update(func(tx *bolt.Tx) error {
		key := tx.Bucket(bByURL).Get([]byte(url))
		if key == nil {
			return nil
		}
		return removeDocTx(tx, key)
	})
}

// GetByURL returns the stored page (for the re-crawl scheduler).
func (ix *Index) GetByURL(url string) (*Document, bool) {
	var doc Document
	found := false
	_ = ix.db.View(func(tx *bolt.Tx) error {
		key := tx.Bucket(bByURL).Get([]byte(url))
		if key == nil {
			return nil
		}
		if raw := tx.Bucket(bDocs).Get(key); raw != nil {
			if store.GobDecode(raw, &doc) == nil {
				found = true
			}
		}
		return nil
	})
	if !found {
		return nil, false
	}
	return &doc, true
}

// RecentDocs returns the last n indexed pages (for the admin panel).
func (ix *Index) RecentDocs(n int) []Document {
	var docs []Document
	_ = ix.db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bDocs).Cursor()
		for k, v := c.Last(); k != nil && len(docs) < n; k, v = c.Prev() {
			var doc Document
			if store.GobDecode(v, &doc) == nil {
				doc.Text = "" // the panel does not need the text
				docs = append(docs, doc)
			}
		}
		return nil
	})
	return docs
}

// DB exposes the database: the frontier and domains live in the same file.
func (ix *Index) DB() *bolt.DB { return ix.db }

// --- Reading ---

// Has reports whether a URL is indexed.
func (ix *Index) Has(url string) bool {
	found := false
	_ = ix.db.View(func(tx *bolt.Tx) error {
		found = tx.Bucket(bByURL).Get([]byte(url)) != nil
		return nil
	})
	return found
}

func (ix *Index) DocCount() int {
	var n int
	_ = ix.db.View(func(tx *bolt.Tx) error {
		n = int(store.MetaGetU64(tx.Bucket(bMeta), "doc_count"))
		return nil
	})
	return n
}

func (ix *Index) TermCount() int {
	var n int
	_ = ix.db.View(func(tx *bolt.Tx) error {
		n = tx.Bucket(bPostings).Stats().KeyN
		return nil
	})
	return n
}

// SearchResult is a single search hit.
type SearchResult struct {
	URL     string  `json:"url"`
	Title   string  `json:"title"`
	Score   float64 `json:"score"`
	Snippet string  `json:"snippet"`
}

// BM25 parameters: k1 controls term frequency saturation, b length normalization.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// Search runs BM25 with pagination. It returns results [offset, offset+limit) and
// the total number of matches. Only the postings of the query terms and document
// lengths are read; full records are loaded just for the page that is returned.
func (ix *Index) Search(query string, offset, limit int) ([]SearchResult, int) {
	terms := ix.terms(query)
	if len(terms) == 0 {
		return nil, 0
	}
	if limit <= 0 {
		limit = 10
	}
	if offset < 0 {
		offset = 0
	}
	total := 0

	var results []SearchResult
	_ = ix.db.View(func(tx *bolt.Tx) error {
		meta := tx.Bucket(bMeta)
		n := float64(store.MetaGetU64(meta, "doc_count"))
		if n == 0 {
			return nil
		}
		avgLen := float64(store.MetaGetU64(meta, "total_len")) / n
		if avgLen == 0 {
			avgLen = 1
		}

		postingsB := tx.Bucket(bPostings)
		docLenB := tx.Bucket(bDocLen)

		scores := make(map[int]float64)
		matched := make(map[int]int)

		for _, term := range terms {
			raw := postingsB.Get([]byte(term))
			if raw == nil {
				continue
			}
			m := map[int]int{}
			if err := store.GobDecode(raw, &m); err != nil {
				continue
			}
			df := float64(len(m))
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			for docID, tfInt := range m {
				docLen := 1.0
				if lv := docLenB.Get(store.Itob(docID)); lv != nil {
					if l, _ := binary.Uvarint(lv); l > 0 {
						docLen = float64(l)
					}
				}
				tf := float64(tfInt)
				score := idf * (tf * (bm25K1 + 1)) /
					(tf + bm25K1*(1-bm25B+bm25B*docLen/avgLen))
				scores[docID] += score
				matched[docID]++
			}
		}

		type cand struct {
			id    int
			score float64
		}
		cands := make([]cand, 0, len(scores))
		for id, sc := range scores {
			// A small bonus for documents that contain every query term.
			if matched[id] == len(terms) {
				sc *= 1.5
			}
			cands = append(cands, cand{id, sc})
		}
		sort.Slice(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
		total = len(cands)
		if offset >= len(cands) {
			cands = nil
		} else {
			end := offset + limit
			if end > len(cands) {
				end = len(cands)
			}
			cands = cands[offset:end]
		}

		// Load full records only for the results on this page.
		docsB := tx.Bucket(bDocs)
		for _, c := range cands {
			raw := docsB.Get(store.Itob(c.id))
			if raw == nil {
				continue
			}
			var doc Document
			if err := store.GobDecode(raw, &doc); err != nil {
				continue
			}
			results = append(results, SearchResult{
				URL:     doc.URL,
				Title:   doc.Title,
				Score:   c.score,
				Snippet: makeSnippet(doc.Text, doc.Desc, terms),
			})
		}
		return nil
	})
	return results, total
}

// makeSnippet returns a piece of text around the first query term. Without a match
// it returns the meta description instead of the meaningless start of the text.
// Stems are usually prefixes of the original words, so a substring search also
// works for a stemmed query.
func makeSnippet(text, desc string, terms []string) string {
	lower := strings.ToLower(text)
	pos := -1
	for _, t := range terms {
		if p := strings.Index(lower, t); p >= 0 && (pos == -1 || p < pos) {
			pos = p
		}
	}
	if pos == -1 {
		if desc != "" {
			return desc
		}
		pos = 0
	}
	start := pos - 80
	if start < 0 {
		start = 0
	}
	end := pos + 160
	if end > len(text) {
		end = len(text)
	}
	// Do not cut a UTF-8 rune in half.
	for start > 0 && (text[start]&0xC0) == 0x80 {
		start--
	}
	for end < len(text) && (text[end]&0xC0) == 0x80 {
		end++
	}
	snippet := strings.TrimSpace(text[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(text) {
		snippet += "…"
	}
	return snippet
}

// Stats returns a short summary of the index.
func (ix *Index) Stats() string {
	return fmt.Sprintf("documents: %d, terms: %d", ix.DocCount(), ix.TermCount())
}
