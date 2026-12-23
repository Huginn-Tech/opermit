package web

import (
	"testing"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func TestNamed(t *testing.T) {
	terms := []store.Term{
		{Filter: "size", Value: "2912", Ops: 1200}, {Filter: "size", Value: "65", Ops: 1},
		{Filter: "reason", Value: "AA25 invalid nonce", Ops: 3}, {Filter: "call", Value: "0xa9059cbb", Ops: 9},
	}
	for typed, want := range map[string]match{
		"2912":       {Kind: "Signature size", Text: "2,912 bytes", Note: "1,200 operations", Href: "/operations?size=2912"},
		"65 bytes":   {Kind: "Signature size", Text: "65 bytes", Note: "1 operation", Href: "/operations?size=65"},
		"aa25":       {Kind: "Reason", Text: "AA25 invalid nonce", Note: "3 operations", Href: "/operations?reason=AA25+invalid+nonce"},
		"0xa9059cbb": {Kind: "Function", Text: aa.Function("0xa9059cbb"), Note: "9 operations", Href: "/operations?call=0xa9059cbb", Code: true, Whole: true},
		"mldsa44":    {Kind: "Scheme", Text: "ML-DSA-44", Href: "/operations?scheme=ML-DSA-44"},
		"sponsorpay": {Kind: "Contract", Text: "SponsorPaymaster", Note: "0xfb18…843e", Href: "/address/0xfb18d10d985d634d2a539144eab7348ed030843e"},
		"paymasters": {Kind: "Page", Text: "Paymasters", Href: "/paymasters", Whole: true},
		"factor":     {Kind: "Page", Text: "Factories", Href: "/factories"},
	} {
		if got := named(typed, terms); len(got) == 0 || got[0] != want {
			t.Errorf("%s: got %+v", typed, got)
		}
	}
	for _, typed := range []string{"0x", "64", "ab", "nothing like this"} {
		if got := named(typed, terms); len(got) > 0 {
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
