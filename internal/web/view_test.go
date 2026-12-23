package web

import (
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func TestValues(t *testing.T) {
	for _, c := range []struct{ name, got, want string }{
		{"num", num(1234567), "1,234,567"},
		{"plural", plural(1, "factory", "factories") + plural(2, "factory", "factories") + plural(0, "block"), "1 factory2 factories0 blocks"},
		{"short", short("0x1af8aaaaaaaaaaaaaaaaaaaa725a"), "0x1af8…725a"},
		{"pct", pct(1, 3) + pct(1, 0), "33.3%–"},
		{"qmsText", qmsText("1234560000000000"), "0.001235"},
		{"qmsText, large", qmsText("1234560000000000000000"), "1,235"},
		{"qms", string(qms("1200000000000000")), `<span><span class="zeros">0.00</span>12</span>`},
		{"amount", string(amount("1200000000000000")), `<span><span class="zeros">0.00</span>1200</span>`},
		{"qms, tiny", string(qms("9")), `<span data-tip="9 wei">&lt;0.00000001</span>`},
		{"qms, none", string(qms("0")), `<span>0</span>`},
		{"gwei", gwei("1500000000") + ", " + gwei("25000000000") + ", " + gwei("1000000"), "1.5 gwei, 25 gwei, 0.001 gwei"},
		{"gwei, tiny", gwei("999999") + ", " + gwei("8") + ", " + gwei("0") + ", " + gwei(""), "999,999 wei, 8 wei, 0 wei, –"},
		{"seconds", ago(time.Now().Add(-42 * time.Second)), "42s"},
		{"minutes", ago(time.Now().Add(-128 * time.Second)), "2m 05s"},
		{"hours", ago(time.Now().Add(-(22*time.Hour + 9*time.Minute))), "22h 09m"},
		{"days", ago(time.Now().Add(-28 * time.Hour)), "1d 4h"},
		{"future", ago(time.Now().Add(time.Hour)), "0s"},
	} {
		if c.got != c.want {
			t.Errorf("%s: %s", c.name, c.got)
		}
	}
	for wei, want := range map[string][2]string{
		"0": {"0", ""}, "1500000000000000000": {"1.5", ""}, "1": {"<0.000001", "0.000000000000000001"},
		"1234000001000000000000": {"1,234.000001", ""}, "1000000900000000000": {"1", "1.0000009"},
	} {
		if amount, exact := sent(wei); amount != want[0] || exact != want[1] {
			t.Errorf("sent %s: %s %s", wei, amount, exact)
		}
	}
}

// What a contract says must not become markup.
func TestOperationIsEscaped(t *testing.T) {
	const evil = `"><script>x</script>`
	a := "0x" + strings.Repeat("ab", 20)
	for _, outcome := range []string{aa.Success, aa.Failed, aa.Reverted, aa.NotExecuted} {
		o := store.Op{Outcome: outcome, Hash: evil, TxHash: evil, Reason: evil, Sender: a, Paymaster: a, GasUsed: 1, GasCost: evil, BundleOps: 1,
			Call: &aa.Call{Kind: "call", To: []string{evil}, Selector: evil}, ValidationCalls: []aa.CallStat{{To: a, Name: evil}}}
		table := string(opTable{Ops: []store.Op{o}, Columns: "op tx block account call status sig vgas fee payer age"}.Draw())
		if strings.Contains(table, "<script") || strings.Contains(table, `""`) {
			t.Error(table)
		}
	}
}
