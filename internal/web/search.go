package web

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// match is something that fits what was typed into the search field.
type match struct {
	Kind, Text, Note, Href string
	Code                   bool   // Text is a hash, an address or a function
	Whole                  bool   // it was typed completely
	Tail                   string // the end of the address, if another contract has the same name
}

const maxMatches = 8

// search leads to the match when there is only one or one was typed
// completely, and to the page of an operation for a whole hash that nobody
// knows. Otherwise it shows a page with all matches. The script asks for
// the block "part-matches" while somebody types.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	typed := strings.TrimSpace(r.URL.Query().Get("q"))
	found, err := s.matches(r.Context(), typed)
	if err != nil {
		s.fail(w, err)
		return
	}
	p := page{Title: "Search · Opermit", Heading: "Search", Data: found}
	if len(found) > 0 { // a title with any text could be put into a link
		p.Title = brief(typed) + " · " + p.Title
	}
	code := http.StatusOK
	if !r.URL.Query().Has("part") {
		if len(found) == 1 || len(found) > 1 && found[0].Whole {
			elsewhere(w, r, found[0].Href)
			return
		}
		if len(found) == 0 {
			if m := inText.FindStringSubmatch(strings.ToLower(typed)); m != nil && len(m[1]) == 64 {
				elsewhere(w, r, "/op/0x"+m[1]) // which waits for it
				return
			}
			code = http.StatusNotFound
		}
	}
	s.render(w, r, code, "search", p)
}

var (
	inText    = regexp.MustCompile(`(?:0x|\b)([0-9a-f]{64}|[0-9a-f]{40})\b`)
	inAddress = regexp.MustCompile(`(?i)(?:0x|\b)([0-9a-f]{40})\b`)
	thousands = regexp.MustCompile(`,(\d{3})`)
	isBlock   = regexp.MustCompile(`^(?:.*/)?block[ /]#?(\d+)$`) // the heading of its page, or its address
	isBytes   = regexp.MustCompile(`^(\d{1,9})(?:[ -]?bytes?)?$`)
	// isStart is the beginning of a hash or an address, or its short form as in
	// our tables. A few letters without 0x can also be a word.
	isStart = regexp.MustCompile(`^(0x[0-9a-f]{2,64}|[0-9a-f]{4,64})(?:(?:…|\.{2,3})([0-9a-f]+))?$`)
)

func (s *server) matches(ctx context.Context, typed string) ([]match, error) {
	q := strings.ToLower(strings.TrimSpace(typed))
	if q == "" || len(q) > 200 {
		return nil, nil
	}
	if m := inText.FindStringSubmatch(q); m != nil { // the address of a page, say
		q = "0x" + m[1]
	}
	q = thousands.ReplaceAllString(strings.TrimPrefix(q, "#"), "$1")
	q = isBlock.ReplaceAllString(q, "$1")

	status, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	terms, err := kept(ctx, &s.cache, status, "terms", s.db.Terms)
	if err != nil {
		return nil, err
	}
	reasons, err := s.failures(ctx, status)
	if err != nil {
		return nil, err
	}
	var found []match
	n, err := strconv.ParseInt(q, 10, 64)
	if err == nil && n >= 0 && n <= status.Head {
		found = append(found, match{Kind: "Block", Text: num(n), Href: "/block/" + strconv.FormatInt(n, 10)})
	}
	if m := isStart.FindStringSubmatch(q); m != nil && err != nil {
		hashes, err := s.starting(ctx, "0x"+strings.TrimPrefix(m[1], "0x"), m[2])
		if err != nil {
			return nil, err
		}
		found = append(found, hashes...)
	}
	found = append(found, named(q, terms, reasons)...)
	slices.SortStableFunc(found, func(a, b match) int {
		switch {
		case a.Whole == b.Whole:
			return 0
		case a.Whole:
			return -1
		}
		return 1
	})
	return found[:min(len(found), maxMatches)], nil
}

// starting finds hashes and addresses by how they begin and end.
func (s *server) starting(ctx context.Context, start, end string) ([]match, error) {
	ops, err := s.db.Starting(ctx, start)
	if err != nil {
		return nil, err
	}
	var found []match
	for i, o := range ops {
		if !strings.HasSuffix(o.Hash, end) || i > 0 && ops[i-1].Hash == o.Hash {
			continue
		}
		m := match{Kind: "Operation", Text: short(o.Hash), Href: path(o), Code: true, Whole: o.Hash == start}
		again := 0
		for _, x := range ops[i:] {
			if x.Hash == o.Hash && x.EntryPoint == o.EntryPoint {
				again++
			}
		}
		if m.Note = word(o.Outcome) + ", " + ago(o.Time); again > 1 {
			m.Note, m.Href = plural(again, "attempt"), "/op/"+o.Hash
		}
		found = append(found, m)
	}
	found = found[:min(len(found), 4)]
	if len(found) == 0 && isHash.MatchString(start) {
		if o, err := s.pending(ctx, start); err != nil {
			return nil, err
		} else if o != nil {
			return []match{{Kind: "Operation", Text: short(start), Href: "/op/" + start, Code: true, Whole: true}}, nil
		}
	}

	names, err := s.db.StartingNames(ctx, start)
	if err != nil {
		return nil, err
	}
	for i, n := range names {
		if !strings.HasSuffix(n.Hash, end) || slices.ContainsFunc(names[:i], func(x store.Named) bool { return x.Hash == n.Hash }) {
			continue
		}
		m := match{Kind: "Bundle", Text: short(n.Hash), Href: "/tx/" + n.Hash, Code: true, Whole: n.Hash == start}
		if n.Role != "transaction" {
			role, err := s.db.Role(ctx, n.Hash) // a reverted bundle can name anybody
			if err != nil {
				return nil, err
			}
			m.Kind, m.Note, m.Href = cmp.Or(addressRoles[role].Word, "Address"), aa.Name(n.Hash, role), "/address/"+n.Hash
		}
		found = append(found, m)
	}
	if len(found) == 0 && isAddress.MatchString(start) {
		found = append(found, match{Kind: "Address", Text: short(start), Note: aa.Name(start, "contract"), Href: "/address/" + start, Code: true, Whole: true})
	}
	return found, nil
}

// pages are found by their name and by these words.
var pages = []struct{ text, href, words string }{
	{"Failed operations", "/operations?outcome=failed", "failed"},
	{"Operations in reverted bundles", "/operations?outcome=reverted", "reverted"},
	{"Successful operations", "/operations?outcome=success", "successful"},
	{"Sponsored operations", "/operations?payer=paymaster", "sponsored"},
	{"Post-quantum operations", "/operations?scheme=any", "postquantum quantum"},
	{"Gas sponsorship", "/developers#sponsorship", "sponsorship"},
	{"User operations", "/operations", "user operations"},
	{"Blocks", "/blocks", "blocks"},
	{"Accounts", "/accounts", "accounts smart"},
	{"Validation gas by signature size", "/validation", "validation signatures sizes signaturesizes verifiers gas"},
	{"Paymasters", "/paymasters", "paymasters"},
	{"Bundlers", "/bundlers", "bundlers"},
	{"EntryPoints", "/entrypoints", "entrypoints"},
	{"Factories", "/factories", "factories factory"},
	{"Failure reasons", "/reasons", "failure reasons errors"},
	{"REST API", "/api#rest", "api rest"},
	{"Bundler API", "/api#bundler", "bundler rpc"},
	{"Guide", "/developers", "guide developers docs"},
	{"Simulate", "/simulate", "simulate simulation"},
	{"Live demo", "/try", "demo"},
}

// flat makes one word of ML-DSA, ml_dsa and MLDSA.
var flat = strings.NewReplacer("-", "", "_", "", " ", "")

// named finds lists, schemes, contracts, signature sizes, reasons and
// functions by their name.
func named(q string, terms []store.Term, reasons []store.Failure) []match {
	var found []match
	typed := flat.Replace(q)
	word := len(typed) > 2 && !strings.HasPrefix(q, "0x") && !isBytes.MatchString(q)
	has := func(name string) bool { return word && strings.Contains(flat.Replace(strings.ToLower(name)), typed) }
	for _, p := range pages {
		words := append(strings.Fields(p.words), flat.Replace(strings.ToLower(p.text)))
		if word && slices.ContainsFunc(words, func(w string) bool { return strings.HasPrefix(w, typed) }) {
			whole := slices.ContainsFunc(words, func(w string) bool { return w == typed || w == typed+"s" })
			found = append(found, match{Kind: "Page", Text: p.text, Href: p.href, Whole: whole})
		}
	}
	for _, scheme := range []string{aa.MLDSA44, aa.WOTS, aa.LMS, aa.SPHINCS} {
		if has(scheme) {
			found = append(found, match{Kind: "Scheme", Text: scheme, Href: listOf("scheme", scheme)})
		}
	}
	for _, a := range aa.Named() {
		if name := aa.Name(a, "contract"); has(name) || word && flat.Replace(strings.ToLower(name))+a[38:] == typed {
			kind := "Contract"
			if aa.IsVerifier(a) {
				kind = "Verifier"
			}
			found = append(found, match{Kind: kind, Text: name, Note: short(a), Href: "/address/" + a, Tail: aa.Tail(a)})
		}
	}
	for _, a := range []string{aa.Opermit, aa.Opermit2} {
		if name := aa.Name(a, "bundler"); has(name) {
			found = append(found, match{Kind: "Bundler", Text: name, Note: short(a), Href: "/address/" + a})
		}
	}
	size := isBytes.ReplaceAllString(q, "$1")
	for _, t := range terms {
		m := match{Note: plural(t.Ops, "operation"), Href: listOf(t.Filter, t.Value)}
		switch t.Filter {
		case "size":
			if t.Value != size {
				continue
			}
			m.Kind, m.Text = "Signature size", num(t.Value)+" bytes"
		case "reason":
			said := strings.HasPrefix(typed, flat.Replace(strings.ToLower(t.Value))+":") // the bundler explains it after a colon
			if m.Kind, m.Text = "Reason", reasonLabel(t.Value, reasons); !said && !has(t.Value) && !has(m.Text) {
				continue
			}
		case "call":
			name := aa.Function(t.Value)
			if t.Value != q && !has(name) {
				continue
			}
			m.Kind, m.Text, m.Code, m.Whole = "Function", cmp.Or(name, t.Value), true, t.Value == q
		}
		found = append(found, m)
	}
	return found
}

func listOf(filter, value string) string {
	return "/operations?" + url.Values{filter: {value}}.Encode()
}
