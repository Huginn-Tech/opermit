package web

import (
	"encoding/xml"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The guide as Markdown, for coding tools. It is made from the page itself, so
// it says what the page says.

// guideText serves the guide as text, with ?account= for that account and with
// ?language= in one language only, if the page has it.
func (s *server) guideText(w http.ResponseWriter, r *http.Request) {
	page := &recorder{header: http.Header{}, code: http.StatusOK}
	s.developers(page, r)
	if page.code != http.StatusOK {
		http.Error(w, strings.TrimSpace(page.String()), page.code)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write([]byte(markdown(page.String(), "https://"+r.Host+"/developers", r.URL.Query().Get("language"))))
}

// llms names what a coding tool reads first, see llmstxt.org.
const llms = `# Opermit

> ERC-4337 infrastructure for QMS Testnet: a bundler, gas sponsorship, an ML-DSA-44 smart account, a REST API and a page for every user operation.

- Bundler RPC, with the paymaster: {site}/rpc
- REST API: {site}/api/v1
- EntryPoint v0.7: {entryPoint}
- Chain ID: {chain}
- Node RPC: {node}

## Documentation

- [Guide]({site}/developers.md): code in TypeScript, Go and curl for a user operation, signature schemes, gas sponsorship, limits and contracts
- [API]({site}/api): bundler and REST methods with parameters and example responses
- [README](https://raw.githubusercontent.com/Huginn-Tech/opermit/main/README.md): the command line, the JavaScript module and self-hosting
- [mldsa44.mjs]({site}/sdk/mldsa44.mjs): ML-DSA-44 accounts for viem
`

func (s *server) llms(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	strings.NewReplacer("{site}", "https://"+r.Host, "{entryPoint}", entryPoint, "{chain}", strconv.Itoa(chainID), "{node}", nodeRPC).WriteString(w, llms)
}

// markdown turns the body of the guide into Markdown. It leaves out what is only
// for a visitor of the page: buttons, forms and drawings.
func markdown(page, address, language string) string {
	_, body, _ := strings.Cut(page, `<div class="body">`)
	if !strings.Contains(body, `<div class="`+escaped(language)+`" role="group"`) {
		language = ""
	}
	m := marker{Decoder: xml.NewDecoder(strings.NewReader(body)), language: language}
	m.Strict, m.AutoClose, m.Entity = false, xml.HTMLAutoClose, xml.HTMLEntity
	if m.address, _ = url.Parse(address); m.address == nil { // the Host of the request was no host
		m.address = new(url.URL)
	}
	return "# Opermit, guide for developers\n\n" + strings.TrimSpace(gaps.ReplaceAllString(m.inside(false), "\n\n")) + "\n"
}

var (
	spaces = regexp.MustCompile(`\s+`)
	// between paragraphs; the indent of the next line stays
	gaps = regexp.MustCompile(`\n\s*\n`)
	// of the lines of a list or a table
	ends = regexp.MustCompile(`\s*\n`)
	// a name with nothing but buttons
	buttons = regexp.MustCompile(`(?m)^- [^:\n]+: *\n`)
)

type marker struct {
	*xml.Decoder
	address  *url.URL
	language string
	code     bool // inside pre, where the text stays as it is
	deeper   int  // levels that the headings go down
}

// inside reads what an element holds, up to its end. In a row, only a gap
// separates its parts on the page.
func (m *marker) inside(row bool) string {
	var b strings.Builder
	for beside := false; ; {
		token, err := m.Token()
		if err != nil {
			return b.String()
		}
		switch x := token.(type) {
		case xml.EndElement:
			return b.String()
		case xml.CharData:
			text := string(x)
			if !m.code {
				text = spaces.ReplaceAllString(text, " ")
			}
			b.WriteString(text)
			beside = false
		case xml.StartElement:
			part := m.element(x)
			if i := slices.IndexFunc(x.Attr, func(a xml.Attr) bool { return a.Name.Local == "data-copy" }); i >= 0 && row {
				if all := x.Attr[i].Value; b.Len() > 0 && strings.HasSuffix(all, b.String()) { // the page leaves out https://
					b.Reset()
					b.WriteString(all)
				}
			}
			if row && beside && part != "" {
				if b.WriteByte(' '); !strings.HasPrefix(part, "(") {
					b.WriteString("· ")
				}
			}
			b.WriteString(part)
			beside = beside || part != ""
		}
	}
}

func (m *marker) element(x xml.StartElement) string {
	if m.code {
		return m.inside(false)
	}
	tag, has := x.Name.Local, map[string]string{}
	for _, a := range x.Attr {
		has[a.Name.Local] = a.Value
	}
	is := func(class string) bool { return slices.Contains(strings.Fields(has["class"]), class) }
	group := has["role"] == "group"
	if slices.Contains([]string{"svg", "button", "form", "label"}, tag) || has["aria-hidden"] == "true" || is("tries") || is("tight") || is("t-bar") ||
		group && m.language != "" && !is(m.language) {
		m.Skip()
		return ""
	}
	if group {
		m.deeper++
		defer func() { m.deeper-- }()
	}
	m.code = tag == "pre"
	text := m.inside(tag == "dd" || is("result"))
	m.code = false
	if tag == "pre" {
		return "\n\n```" + fence(text) + "\n" + strings.TrimRight(text, "\n") + "\n```\n\n"
	}
	line := strings.TrimSpace(text)
	if tip := strings.ReplaceAll(has["data-tip"], "\n", "; "); tip != "" && strings.Contains(line, "…") {
		line = tip // the whole address
	} else if tip != "" && is("dim") {
		line += "; " + tip
	} else if tip != "" && !is("coin") {
		line += " (" + tip + ")"
	}
	if is("dim") && line != "–" {
		line = "(" + line + ")"
	}
	if is("tail") { // of an address, behind its name
		return " " + line
	}
	switch tag {
	case "h2", "h3":
		level := int(tag[1]-'0') + m.deeper
		return "\n\n" + strings.Repeat("#", level) + " " + line + "\n\n"
	case "a":
		to, err := m.address.Parse(has["href"])
		if err != nil {
			return line
		}
		return "[" + line + "](" + to.String() + ")"
	case "code":
		return "`" + line + "`"
	case "br":
		return "\n\n"
	case "dt":
		return "\n- " + line + ": "
	case "dl":
		return "\n\n" + buttons.ReplaceAllString(ends.ReplaceAllString(line, "\n"), "") + "\n\n"
	case "th", "td":
		return " " + line + " |"
	case "tr":
		return "\n|" + text
	case "thead":
		return line + "\n|" + strings.Repeat("---|", strings.Count(line, " |"))
	case "table":
		return "\n\n" + ends.ReplaceAllString(line, "\n") + "\n\n"
	case "tbody", "dd":
		return text
	case "span", "b", "i", "wbr":
		return line
	}
	if group {
		line = strings.Repeat("#", 2+m.deeper) + " " + has["aria-label"] + "\n\n" + line
	}
	return "\n\n" + line + "\n\n"
}

// fence names the language of a piece of code.
func fence(code string) string {
	switch {
	case strings.HasPrefix(code, "package "):
		return "go"
	case strings.HasPrefix(code, "import "), strings.HasPrefix(code, "// "):
		return "js"
	case strings.HasPrefix(code, "https://"): // what a program prints
		return ""
	}
	return "sh"
}
