# Tap

A search engine for the Turkmen web, written in Go. It discovers sites on its own, keeps the index fresh, and ships as a single binary with one data file.

![Search page](docs/search.png)

Tap is built around one language and one country: it crawls the `.tm` zone in any language, and adds `.com` sites only when it finds Turkmen text on them.

## What it does

- **Finds sites by itself.** Start with a few seed URLs, and the crawler discovers new domains through links.
- **Keeps the index fresh.** Pages that do not change are visited less and less often. Pages that return 404/410 or become `noindex` leave the index.
- **Behaves politely.** It respects `robots.txt`, `nofollow` and a delay per host.
- **Ranks with BM25** and matches other word forms with Snowball stemming for Russian and English.
- **Detects Turkmen** by its letters and frequent words, without a language model.
- **Has an admin panel.** Pause the crawl, change the number of workers and limits without a restart, inspect domains and the queue.

## Quick start

Requires Go 1.22+.

```bash
git clone https://github.com/ismailhanBaylyev/tap
cd tap

# index one site and open the search page
go run ./cmd/tap -seed https://example.com.tm -pages 50

# or run the autonomous crawler
go run ./cmd/tap -daemon -seed https://turkmenportal.com -adminpass change-me
```

Search is at http://localhost:8080, the admin panel at http://localhost:8080/admin (any user name, the password from `-adminpass`).

## How it works

```
seeds, links ──> frontier ──> workers ──> parser ──> index ──> search
                (on disk)    (robots,    (charset,  (bbolt)   (BM25)
                    ^         delay)      text)        │
                    └────────── next visit ────────────┘
```

| Package | Role |
|---|---|
| `cmd/tap` | flags and startup |
| `internal/crawl` | frontier, workers, robots.txt, sitemap, domain policy, Turkmen detector |
| `internal/index` | inverted index, stemming, BM25, snippets |
| `internal/store` | shared bbolt helpers |
| `internal/web` | search page, JSON API, admin panel |
| `views` | HTML, CSS and JS, embedded with `go:embed` |

**The frontier is a sorted key.** A queue key is `priority | ready time | sequence number` in big-endian. bbolt sorts keys by bytes, so priorities and delayed tasks need no extra structure, and the queue survives a restart. New domains go first, then new pages, then re-crawls.

**Each page is one transaction.** The document, its postings and the counters change together. The process can be killed at any moment and the index stays consistent.

**Domains have a life cycle.** `.tm` is always `allowed`. A `.com` domain starts as `probing`: if one of its first pages contains Turkmen it becomes `confirmed` and is indexed in full, otherwise it is `rejected`.

**Broken HTML is normal.** An unclosed `<title>` makes a parser treat the rest of the page as the title. Tap notices markup inside a title and parses that tail again, so text and links are not lost.

![Admin panel](docs/admin.png)

*Screenshots use a small local demo site. The interface is in Turkmen and Russian because that is what its users read.*

## API

```bash
curl "localhost:8080/search?q=pagta&page=1&limit=10"      # JSON results
curl "localhost:8080/stats"                               # index and crawler numbers
curl -u admin:change-me "localhost:8080/crawl?url=https://example.tm"   # queue a site
```

## Options

| Flag | Default | Meaning |
|---|---|---|
| `-seed` | | start URLs, separated by commas |
| `-daemon` | false | autonomous mode |
| `-pages` | 30 | one-shot crawl: maximum pages |
| `-depth` | 3 | maximum depth within a domain |
| `-workers` | 5 | number of crawl workers |
| `-delay` | 200 | delay between requests to one host, ms |
| `-domainlimit` | 300 | daemon: maximum pages per domain |
| `-probe` | 5 | daemon: pages of a `.com` domain to check for Turkmen |
| `-recrawl` | 24h | daemon: base re-crawl interval |
| `-stem` | true | Snowball stemming |
| `-index` | index.db | index file |
| `-port` | 8080 | HTTP port |
| `-adminpass` | | password for `/admin` and `/crawl` |

`go run ./cmd/tap -h` prints the full list. Settings saved in the admin panel win over flags.

## Tests

```bash
go test -race ./...
go test ./internal/index -bench .
```

The tests run real crawls against a local HTTP server: robots.txt, sitemap, `noindex`, pages that disappear, and resizing the worker pool while it works.

## Known limits

- **No Turkmen stemmer.** Words with Turkmen letters are matched exactly, and Turkmen words in plain Latin letters go through the English stemmer. This is the biggest gap in search quality.
- **Postings are rewritten in full.** Adding a page rewrites the posting list of each of its terms. It is simple and safe, but slow for very frequent words in a large index. Segments with background merging would fix it.
- **A task is lost if the process dies while working on it.** The page comes back through links or a re-crawl. A lease with a timeout would make this strict.
- **robots.txt wildcards** (`*`, `$`) are not supported.
- **One machine only.** bbolt allows one process to write.

## License

[MIT](LICENSE)
