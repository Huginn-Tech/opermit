package web

import (
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestNamed(t *testing.T) {
	terms := []store.Term{
		{Filter: "size", Value: "2912", Ops: 1200}, {Filter: "size", Value: "65", Ops: 1},
		{Filter: "reason", Value: "AA25 invalid nonce", Ops: 3}, {Filter: "call", Value: "0xa9059cbb", Ops: 9},
		{Filter: "reason", Value: "AA24 signature error", Ops: 1},
	}
	reasons := []store.Failure{{Raw: "AA24 signature error", Outcomes: []string{aa.Failed}}}
	for typed, want := range map[string]match{
		"2912":       {Kind: "Signature size", Text: "2,912 bytes", Note: "1,200 operations", Href: "/operations?size=2912"},
		"65 bytes":   {Kind: "Signature size", Text: "65 bytes", Note: "1 operation", Href: "/operations?size=65"},
		"aa25":       {Kind: "Reason", Text: "AA25 Invalid nonce", Note: "3 operations", Href: "/operations?reason=AA25+invalid+nonce"},
		"aa24":       {Kind: "Reason", Text: "AA24 signature error", Note: "1 operation", Href: "/operations?reason=AA24+signature+error"},
		"0xa9059cbb": {Kind: "Function", Text: aa.Function("0xa9059cbb"), Note: "9 operations", Href: "/operations?call=0xa9059cbb", Code: true, Whole: true},
		"mldsa44":    {Kind: "Scheme", Text: "ML-DSA-44", Href: "/operations?scheme=ML-DSA-44"},
		"sphincs":    {Kind: "Scheme", Text: "SPHINCS+", Href: "/operations?scheme=SPHINCS%2B"},
		"sponsorpay": {Kind: "Contract", Text: "SponsorPaymaster", Note: "0xd959…a8ee", Href: "/address/0xd9591c3d386ee885a1589b69731f80e72f02a8ee", Tail: "a8ee"},
		"paymasters": {Kind: "Page", Text: "Paymasters", Href: "/paymasters", Whole: true},
		"factor":     {Kind: "Page", Text: "Factories", Href: "/factories"},
		"opermit 2":  {Kind: "Bundler", Text: "Opermit 2", Note: "0x2ea8…069e", Href: "/address/" + aa.Opermit2},

		"post-quantum":    {Kind: "Page", Text: "Post-quantum operations", Href: "/operations?scheme=any", Whole: true},
		"sponsorship":     {Kind: "Page", Text: "Gas sponsorship", Href: "/developers#sponsorship", Whole: true},
		"gas sponsorship": {Kind: "Page", Text: "Gas sponsorship", Href: "/developers#sponsorship", Whole: true},
		"developers":      {Kind: "Page", Text: "Guide", Href: "/developers", Whole: true},
		"guide":           {Kind: "Page", Text: "Guide", Href: "/developers", Whole: true},
		"simulate":        {Kind: "Page", Text: "Simulate", Href: "/simulate", Whole: true},
		"user operations": {Kind: "Page", Text: "User operations", Href: "/operations", Whole: true},
		"live demo":       {Kind: "Page", Text: "Live demo", Href: "/try", Whole: true},
		"quantum":         {Kind: "Page", Text: "Post-quantum operations", Href: "/operations?scheme=any", Whole: true},
		"docs":            {Kind: "Page", Text: "Guide", Href: "/developers", Whole: true},
		"signature size":  {Kind: "Page", Text: "Validation gas by signature size", Href: "/validation", Whole: true},

		"sponsorpaymaster 843e": {Kind: "Contract", Text: "SponsorPaymaster", Note: "0xfb18…843e", Href: "/address/0xfb18d10d985d634d2a539144eab7348ed030843e", Tail: "843e"},

		"aa25 invalid nonce: the next one with this key is 0x1": {Kind: "Reason", Text: "AA25 Invalid nonce", Note: "3 operations", Href: "/operations?reason=AA25+invalid+nonce"},
	} {
		if got := named(typed, terms, reasons); len(got) == 0 || got[0] != want {
			t.Errorf("%s: got %+v", typed, got)
		}
	}
	for _, typed := range []string{"0x", "64", "ab", "nothing like this", "nonce: 5", "aa26 over verificationgaslimit: x"} {
		if got := named(typed, terms, reasons); len(got) > 0 {
			t.Errorf("%s: got %+v", typed, got)
		}
	}
}

func TestStart(t *testing.T) {
	for typed, want := range map[string][2]string{
		"0x1af8…725a": {"0x1af8", "725a"}, "0x1af8...725a": {"0x1af8", "725a"}, "0x1af8": {"0x1af8", ""}, "beef": {"beef", ""}, "0x1": {}, "abc": {}, "nonce": {},
	} {
		var got [2]string
		if m := isStart.FindStringSubmatch(typed); m != nil {
			got = [2]string{m[1], m[2]}
		}
		if got != want {
			t.Errorf("%s: got %v", typed, got)
		}
	}
}
