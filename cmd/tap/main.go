// Tap is a search engine for the Turkmen web.
//
// One-shot crawl:  go run ./cmd/tap -seed https://example.com.tm -pages 50
// Daemon:          go run ./cmd/tap -daemon -seed https://example.tm
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ismailhanBaylyev/tap/internal/crawl"
	"github.com/ismailhanBaylyev/tap/internal/index"
	"github.com/ismailhanBaylyev/tap/internal/web"
)

func main() {
	seed := flag.String("seed", "", "start URL, or several separated by commas")
	pages := flag.Int("pages", 30, "one-shot crawl: maximum number of pages")
	depth := flag.Int("depth", 3, "maximum crawl depth within a domain")
	workers := flag.Int("workers", 5, "number of crawl workers (can be changed live in the admin panel)")
	delayMs := flag.Int("delay", 200, "delay between requests to the same host, ms")
	sameHost := flag.Bool("samehost", true, "one-shot crawl: stay on the seed hosts")
	useRobots := flag.Bool("robots", true, "respect robots.txt")
	useSitemap := flag.Bool("sitemap", true, "one-shot crawl: also take pages from sitemap.xml")
	useStem := flag.Bool("stem", true, "Snowball stemming (Russian/English) for indexing and search")
	daemonMode := flag.Bool("daemon", false, "autonomous mode: discover sites through links, .tm and .com zones")
	domainLimit := flag.Int("domainlimit", 300, "daemon: maximum pages per domain")
	probeLimit := flag.Int("probe", 5, "daemon: pages of a .com domain to check for Turkmen")
	recrawl := flag.Duration("recrawl", 24*time.Hour, "daemon: base re-crawl interval")
	allZones := flag.Bool("allzones", false, "daemon: turn off the zone filter (for local tests)")
	port := flag.Int("port", 8080, "HTTP server port")
	indexFile := flag.String("index", "index.db", "index file (bbolt)")
	adminPass := flag.String("adminpass", "", "password for the admin panel and /crawl (basic auth); empty means no password")
	flag.Parse()

	idx, err := index.OpenIndex(*indexFile, *useStem)
	if err != nil {
		log.Fatalf("open index %s: %v", *indexFile, err)
	}
	log.Printf("index %s: %s", *indexFile, idx.Stats())

	var crawler *crawl.Crawler
	var daemon *crawl.Daemon

	if *daemonMode {
		daemon, err = crawl.NewDaemon(idx, crawl.DaemonConfig{
			Workers:     *workers,
			DelayMs:     *delayMs,
			DomainLimit: *domainLimit,
			MaxDepth:    *depth,
			ProbeLimit:  *probeLimit,
			RecrawlBase: *recrawl,
			AllZones:    *allZones,
		})
		if err != nil {
			log.Fatalf("daemon: %v", err)
		}
		if *seed != "" {
			daemon.Seed(splitCSV(*seed))
		}
		go daemon.Run()
	} else {
		crawler = crawl.NewCrawler(idx, crawl.CrawlerConfig{
			MaxPages:   *pages,
			MaxDepth:   *depth,
			Workers:    *workers,
			DelayMs:    *delayMs,
			SameHost:   *sameHost,
			UseRobots:  *useRobots,
			UseSitemap: *useSitemap,
		})
		if *seed != "" {
			go func() {
				n := crawler.Crawl(splitCSV(*seed))
				log.Printf("crawl finished: %d pages added; %s", n, idx.Stats())
			}()
		}
	}

	srv := web.NewServer(idx, crawler, daemon, *adminPass)
	httpSrv := &http.Server{Addr: fmt.Sprintf(":%d", *port), Handler: srv.Routes()}

	go func() {
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
		<-ch
		log.Println("closing the index and exiting")
		if daemon != nil {
			daemon.Stop()
		}
		_ = idx.Close()
		os.Exit(0)
	}()

	if *adminPass == "" {
		log.Println("WARNING: the admin panel and /crawl have no password; set -adminpass before exposing this port")
	}
	log.Printf("Tap is running: http://localhost:%d (admin panel: /admin)", *port)
	log.Fatal(httpSrv.ListenAndServe())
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
