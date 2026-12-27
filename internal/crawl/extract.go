package crawl

import (
	"io"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

// skipElements are tags whose content is not visible page text.
var skipElements = map[string]bool{
	"script":   true,
	"style":    true,
	"noscript": true,
	"template": true,
	"iframe":   true,
	"svg":      true,
	// Page chrome (menus, headers, footers, sidebars) is noise in snippets
	// and a weak search signal.
	"nav":    true,
	"header": true,
	"footer": true,
	"aside":  true,
	"button": true,
	"select": true,
	"option": true,
	"label":  true,
}

// blockElements are tags that separate text, so words of neighbouring blocks
// do not stick together: "</h1><p>" -> "title text".
var blockElements = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "td": true, "th": true,
	"tr": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true,
	"h6": true, "article": true, "section": true, "header": true,
	"footer": true, "nav": true, "ul": true, "ol": true, "table": true,
	"blockquote": true, "pre": true, "form": true, "hr": true,
}

// ExtractHTML parses an HTML document and returns the title, the visible text and
// all hrefs. contentType helps to detect the charset (windows-1251 and others are
// decoded to UTF-8).
func ExtractHTML(r io.Reader, contentType string) (title, text string, hrefs []string, robotsMeta, desc string, err error) {
	// charset.NewReader checks Content-Type, the BOM and <meta charset>.
	decoded, err := charset.NewReader(r, contentType)
	if err != nil {
		return "", "", nil, "", "", err
	}
	root, err := html.Parse(decoded)
	if err != nil {
		return "", "", nil, "", "", err
	}

	var sb strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		switch n.Type {
		case html.ElementNode:
			if skipElements[n.Data] {
				return
			}
			if n.Data == "title" && title == "" {
				title = nodeText(n)
				return
			}
			if n.Data == "meta" {
				var name, prop, content string
				for _, a := range n.Attr {
					switch a.Key {
					case "name":
						name = strings.ToLower(a.Val)
					case "property":
						prop = strings.ToLower(a.Val)
					case "content":
						content = a.Val
					}
				}
				if name == "robots" {
					robotsMeta += strings.ToLower(content) + ","
				}
				// The author's own description beats a generated snippet when
				// the query does not occur in the text.
				if (name == "description" || prop == "og:description") && desc == "" {
					desc = content
				}
			}
			if n.Data == "a" {
				for _, a := range n.Attr {
					if a.Key == "href" {
						if h := strings.TrimSpace(a.Val); h != "" {
							hrefs = append(hrefs, h)
						}
						break
					}
				}
			}
			if blockElements[n.Data] {
				sb.WriteString(" ")
			}
		case html.TextNode:
			sb.WriteString(n.Data)
			sb.WriteString(" ")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode && blockElements[n.Data] {
			sb.WriteString(" ")
		}
	}
	walk(root)

	// An unclosed <title> swallows the rest of the document as text, as the HTML
	// spec requires. Markup inside the title gives this away, so the tail is
	// parsed again as normal HTML. That restores both text and links, and
	// script/style are skipped properly.
	if i := strings.IndexByte(title, '<'); i >= 0 {
		if tail, err := html.Parse(strings.NewReader(title[i:])); err == nil {
			walk(tail) // title is already set, so it is not captured again
		}
	}

	title = sanitizeTitle(cleanText(title))
	text = cleanText(sb.String())
	desc = cleanText(desc)
	if len(desc) > 300 {
		cut := 300
		for cut > 0 && (desc[cut]&0xC0) == 0x80 {
			cut--
		}
		desc = desc[:cut] + "…"
	}
	return title, text, hrefs, robotsMeta, desc, nil
}

// sanitizeTitle protects against an unclosed <title>: everything up to </title>
// belongs to it, so the rest of the document leaks into the title. Cut at the
// first '<', which a normal title never contains, and limit the length.
func sanitizeTitle(title string) string {
	if i := strings.IndexByte(title, '<'); i >= 0 {
		title = strings.TrimSpace(title[:i])
	}
	const maxTitle = 200
	if len(title) > maxTitle {
		cut := maxTitle
		for cut > 0 && (title[cut]&0xC0) == 0x80 { // do not cut a UTF-8 rune in half
			cut--
		}
		title = strings.TrimSpace(title[:cut]) + "…"
	}
	return title
}

// nodeText joins the text nodes inside an element.
func nodeText(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			sb.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}
