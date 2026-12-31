package web

import (
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestValues(t *testing.T) {
	for _, c := range []struct{ name, got, want string }{
		{"num", num(1234567), "1,234,567"},
		{"plural", plural(1, "factory", "factories") + plural(2, "factory", "factories") + plural(0, "block"), "1 factory2 factories0 blocks"},
		{"short", short("0x1af8aaaaaaaaaaaaaaaaaaaa725a"), "0x1af8…725a"},
		{"pct", pct(1, 3) + pct(1, 0), "33.3%–"},
		{"coinText", coinText("1234560000000000"), "0.001235 QMS"},
		{"coinText, large", coinText("1234560000000000000000"), "1,235 QMS"},
		{"coinText, of any size", coinText(maxUint256) + ", " + gwei(maxUint256), "1.157e59 QMS, 1.157e68 gwei"},
		{"coinText, small", coinText("56322144") + ", " + coinText("99999999999999") + ", " + coinText("100000000000000"), "56,322,144 wei, 0.0001 QMS, 0.0001 QMS"},
		{"coin, small", string(coin("13533462")), `<span class="coin wei"><span>13,533,462</span> <span class="unit">wei</span></span>`},
		{"coinText, none", coinText("0") + ", " + coinText(""), "0 QMS, 0 QMS"},
		{"coin", string(coin("1200000000000000")), `<span class="coin" data-tip="1,200,000,000,000,000 wei"><span><span class="zeros">0.00</span>12</span> <span class="unit">QMS</span></span>`},
		{"coinCell", string(coinCell("2696462875108", "")), `<span class="coin"><span><span class="zeros">0.00000</span>3</span></span>`},
		{"coinCell, small", string(coinCell("10843272", "a")), `<span class="coin" data-tip="a"><span><span class="zeros">&lt;0.000001</span></span></span>`},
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

// Behind a name stands an address with its ends, of which the stylesheet hides
// one: nobody sees or hears both.
func TestFullAddress(t *testing.T) {
	const named = "0xb425a4454917be86c8799daa4101afa53a5fd237"
	for a, want := range map[string]string{
		named:   `<span>Uniswap<wbr>V2<wbr>Router02 </span><span class="mono">` + named + `</span><span class="mono ends">0xb425…d237</span></a><button class="copy" type="button" data-copy="` + named + `"`,
		someone: `<span class="mono">` + someone + `</span></a><button class="copy" type="button" data-copy="` + someone + `"`,
	} {
		if got := string(address(a, "contract", "full", "copy")); !strings.Contains(got, want) {
			t.Errorf("%s: %s", a, got)
		}
	}
	for _, rule := range []string{".adr .ends { display: none; }", ".adr span:has(+ .ends) { display: none; }", ".c-name span:has(+ .ends) { display: none; }"} {
		if !strings.Contains(string(style), rule) {
			t.Errorf("style.css has no %q", rule)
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

// A batch has the name of its main call, unless its function is not known.
func TestBatch(t *testing.T) {
	account, router := "0x"+strings.Repeat("ab", 20), "0xb425a4454917be86c8799daa4101afa53a5fd237"
	for want, c := range map[string]struct{ main, selector, here string }{
		"swapExactTokensForTokens on UniswapV2Router02 +2 calls": {router, "0x38ed1739", ""},
		"swapExactTokensForTokens +2 calls":                      {router, "0x38ed1739", router},
		"replaceKeys on itself +2 calls":                         {account, "0xb67c23c3", ""},
		"3 calls on 2 addresses":                                 {router, "0x12345678", ""},
	} {
		o := store.Op{Sender: account, Call: &aa.Call{Kind: "batch", To: []string{router, account}, Count: 3, Main: c.main, Selector: c.selector}}
		if got := plain(call(o, c.here)); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
