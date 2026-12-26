package web

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

var isSelector = regexp.MustCompile(`^0x[0-9a-f]{8}$`)

// parameters are the filters of a list, the same for the pages and the API.
var parameters = []struct {
	name  string
	field func(*store.Filter) *string
	valid func(string) bool
}{
	{"sender", func(f *store.Filter) *string { return &f.Sender }, isAddress.MatchString},
	{"entryPoint", func(f *store.Filter) *string { return &f.EntryPoint }, isAddress.MatchString},
	{"paymaster", func(f *store.Filter) *string { return &f.Paymaster }, isAddress.MatchString},
	{"bundler", func(f *store.Filter) *string { return &f.Bundler }, isAddress.MatchString},
	{"factory", func(f *store.Filter) *string { return &f.Factory }, isAddress.MatchString},
	{"target", func(f *store.Filter) *string { return &f.Target }, isAddress.MatchString},
	{"validationCall", func(f *store.Filter) *string { return &f.ValidationCall }, isAddress.MatchString},
	{"verifier", func(f *store.Filter) *string { return &f.Verifier }, func(v string) bool { return v == store.None || isAddress.MatchString(v) }},
	{"call", func(f *store.Filter) *string { return &f.Call }, isSelector.MatchString},
	{"outcome", func(f *store.Filter) *string { return &f.Outcome }, oneOf(store.Included, aa.Success, aa.Failed, aa.Reverted, aa.NotExecuted)},
	{"payer", func(f *store.Filter) *string { return &f.Payer }, oneOf(store.PaidByAccount, store.PaidByPaymaster, store.NotCharged, store.PayerUnknown)},
	{"scheme", func(f *store.Filter) *string { return &f.Scheme }, oneOf(store.AnyScheme, aa.MLDSA44, aa.LMS, aa.WOTS, aa.SPHINCS)},
	{"reason", func(f *store.Filter) *string { return &f.Reason }, isReason},
	{"size", func(f *store.Filter) *string { return &f.Size }, func(v string) bool { return isNumber(v, 9) }},
	{"block", func(f *store.Filter) *string { return &f.Block }, func(v string) bool { return isNumber(v, 15) }},
	{"day", func(f *store.Filter) *string { return &f.Day }, isDay},
	{"before", func(f *store.Filter) *string { return &f.Before }, isCursor.MatchString},
}

func filterNames() []string {
	names := make([]string, len(parameters))
	for i, p := range parameters {
		names[i] = p.name
	}
	return names
}

func oneOf(values ...string) func(string) bool {
	return func(v string) bool { return slices.Contains(values, v) }
}

func isNumber(v string, digits int) bool {
	_, err := strconv.ParseUint(v, 10, 63)
	return err == nil && len(v) <= digits
}

func isDay(v string) bool {
	_, err := time.Parse(time.DateOnly, v)
	return err == nil
}

// isReason accepts any text the index can hold. PostgreSQL refuses a zero byte.
func isReason(v string) bool {
	return len(v) <= 1100 && utf8.ValidString(v) && !strings.Contains(v, "\x00")
}

// filter reads the parameters of a list. It leaves out those it cannot read
// and returns the name of the first, or "".
func filter(q url.Values) (f store.Filter, wrong string) {
	for _, p := range parameters {
		v := q.Get(p.name)
		if p.name != "reason" && (strings.HasPrefix(v, "0x") || strings.HasPrefix(v, "0X")) {
			v = strings.ToLower(v)
		}
		if p.name == "scheme" {
			v = strings.ReplaceAll(v, " ", "+") // SPHINCS+ as it is typed into a URL
		}
		switch {
		case v == "":
		case p.valid(v):
			*p.field(&f) = v
		case wrong == "":
			wrong = p.name
		}
	}
	return f, wrong
}
