package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestFilter(t *testing.T) {
	a := "0x" + strings.Repeat("aB", 20)
	for _, c := range []struct {
		query, wrong string
		want         store.Filter
	}{
		{"", "", store.Filter{}},
		{"size=&payer=paymaster&unknown=1", "", store.Filter{Payer: "paymaster"}},
		{"sender=" + a + "&verifier=none", "", store.Filter{Sender: strings.ToLower(a), Verifier: "none"}},
		{"call=0xA9059CBB&outcome=included&scheme=any", "", store.Filter{Call: "0xa9059cbb", Outcome: "included", Scheme: "any"}},
		{"scheme=SPHINCS%2B", "", store.Filter{Scheme: "SPHINCS+"}},
		{"scheme=SPHINCS+", "", store.Filter{Scheme: "SPHINCS+"}},
		{"reason=0xABC&size=2420&day=2026-12-22&block=7", "", store.Filter{Reason: "0xABC", Size: "2420", Day: "2026-12-22", Block: "7"}},
		{"reason=a%00", "reason", store.Filter{}},
		{"reason=%ff", "reason", store.Filter{}},
		{"sender=0x12&size=65", "sender", store.Filter{Size: "65"}},
		{"size=-1", "size", store.Filter{}},
		{"size=1e3", "size", store.Filter{}},
		{"day=2026-02-30", "day", store.Filter{}},
		{"block=99999999999999999999", "block", store.Filter{}},
		{"outcome=no", "outcome", store.Filter{}},
		{"before=1.2.3", "before", store.Filter{}},
	} {
		q, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}
		if f, wrong := filter(q); f != c.want || wrong != c.wrong {
			t.Errorf("%s: got %+v, %q", c.query, f, wrong)
		}
	}
}
