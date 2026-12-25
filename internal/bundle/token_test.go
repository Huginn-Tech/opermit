package bundle

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Anybody can write what a token says of itself.
func TestToken(t *testing.T) {
	text := func(s string) string {
		return fmt.Sprintf("0x%064x%064x%s", 32, len(s), hex.EncodeToString([]byte(s))) + strings.Repeat("0", 64-2*len(s)%64)
	}
	word := func(n int) string { return fmt.Sprintf("0x%064x", n) }
	for _, c := range []struct {
		name, symbol, decimals, want string
	}{
		{"usual", text("kUSDC"), word(18), "kUSDC 18"},
		{"none", text("ONE"), word(0), "ONE 0"},
		{"bytes32", "0x4d4b52" + strings.Repeat("0", 58), word(18), "MKR 18"},
		{"both revert", "", "", " -"},
		{"no contract", "0x", "0x", " -"},
		{"markup stays text", text("<b>"), word(6), "<b> 6"},
		{"too long", text(strings.Repeat("A", maxSymbol+1)), word(6), " 6"},
		{"turns the line around", text("USD\u202eT"), word(6), " 6"},
		{"line break", text("US\nD"), word(6), " 6"},
		{"claims more than it has", word(32) + strings.Repeat("f", 64), word(6), " 6"},
		{"many decimals", text("X"), word(255), "X -"},
	} {
		answers := map[string]string{}
		if c.symbol != "" {
			answers[aa.Selector("symbol()")], answers[aa.Selector("decimals()")] = c.symbol, c.decimals
		}
		node, _ := contractNode(t, answers)
		token, err := readToken(context.Background(), node, alice)
		if err != nil {
			t.Fatal(err)
		}
		got := token.Symbol + " -"
		if token.Decimals != nil {
			got = fmt.Sprint(token.Symbol, " ", *token.Decimals)
		}
		if got != c.want {
			t.Errorf("%s: %q", c.name, got)
		}
	}
	if token, err := readToken(context.Background(), eth.New("http://127.0.0.1:1"), alice); err == nil {
		t.Errorf("without a node: %+v", token)
	}
}
