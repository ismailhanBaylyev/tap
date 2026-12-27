package crawl

import (
	"bufio"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// robotsRule is a single Allow or Disallow rule.
type robotsRule struct {
	allow bool
	path  string
}

// robotsPolicy holds the rules of one host and the sitemaps it lists.
type robotsPolicy struct {
	rules    []robotsRule
	sitemaps []string
}

// Allowed reports whether a path may be crawled. The longest match wins:
// with Disallow: /blog and Allow: /blog/public, /blog/public is allowed.
func (p *robotsPolicy) Allowed(path string) bool {
	if p == nil || len(p.rules) == 0 {
		return true
	}
	if path == "" {
		path = "/"
	}
	best := -1
	allowed := true
	for _, r := range p.rules {
		if r.path == "" {
			// An empty "Disallow:" allows everything; treat it as a zero-length Allow.
			if best < 0 {
				best, allowed = 0, true
			}
			continue
		}
		if strings.HasPrefix(path, r.path) && len(r.path) > best {
			best, allowed = len(r.path), r.allow
		}
	}
	return allowed
}

// RobotsCache caches policies per origin (scheme://host).
type RobotsCache struct {
	mu     sync.Mutex
	cache  map[string]*robotsPolicy
	client *http.Client
	agent  string
}

func NewRobotsCache(client *http.Client, agent string) *RobotsCache {
	return &RobotsCache{
		cache:  make(map[string]*robotsPolicy),
		client: client,
		agent:  agent,
	}
}

// Get returns the policy for a URL and loads robots.txt on the first visit to a host.
func (rc *RobotsCache) Get(pageURL string) *robotsPolicy {
	u, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}
	origin := u.Scheme + "://" + u.Host

	rc.mu.Lock()
	if p, ok := rc.cache[origin]; ok {
		rc.mu.Unlock()
		return p
	}
	rc.mu.Unlock()

	p := rc.fetch(origin)

	rc.mu.Lock()
	rc.cache[origin] = p
	rc.mu.Unlock()
	return p
}

func (rc *RobotsCache) fetch(origin string) *robotsPolicy {
	req, err := http.NewRequest("GET", origin+"/robots.txt", nil)
	if err != nil {
		return &robotsPolicy{}
	}
	req.Header.Set("User-Agent", rc.agent)

	client := rc.client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return &robotsPolicy{} // robots.txt is unreachable: everything is allowed
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &robotsPolicy{}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	if err != nil {
		return &robotsPolicy{}
	}
	return parseRobots(string(body), rc.agent)
}

// parseRobots parses robots.txt. Groups that match our agent win over "*".
func parseRobots(text, agent string) *robotsPolicy {
	agentLower := strings.ToLower(agent)

	type group struct {
		agents []string
		rules  []robotsRule
	}
	var groups []group
	var cur *group
	inAgents := false // inside a run of consecutive User-agent lines
	p := &robotsPolicy{}

	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = strings.TrimSpace(val)

		switch key {
		case "user-agent":
			if !inAgents {
				groups = append(groups, group{})
				cur = &groups[len(groups)-1]
				inAgents = true
			}
			cur.agents = append(cur.agents, strings.ToLower(val))
		case "allow", "disallow":
			inAgents = false
			if cur != nil {
				cur.rules = append(cur.rules, robotsRule{allow: key == "allow", path: val})
			}
		case "sitemap":
			inAgents = false
			if val != "" {
				p.sitemaps = append(p.sitemaps, val)
			}
		default:
			inAgents = false
		}
	}

	// Prefer the groups that name our agent, fall back to "*".
	var starRules, agentRules []robotsRule
	for _, g := range groups {
		for _, a := range g.agents {
			if a == "*" {
				starRules = append(starRules, g.rules...)
			} else if strings.Contains(agentLower, a) {
				agentRules = append(agentRules, g.rules...)
			}
		}
	}
	if len(agentRules) > 0 {
		p.rules = agentRules
	} else {
		p.rules = starRules
	}
	return p
}
