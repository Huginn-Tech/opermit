package bundle

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"net/http"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// TokenInfo is what a token contract says of itself. The contract is anybody's, so
// a name that is too long or has anything but plain characters is left out.
type TokenInfo struct {
	Symbol   string `json:"symbol,omitempty"`
	Decimals *int   `json:"decimals,omitempty"` // nil when it does not say
}

const (
	tokenGas    = 100_000 // for symbol() and for decimals()
	maxSymbol   = 24      // characters
	maxDecimals = 36
)

// token answers GET /token/{address}, for the web process.
func (b *Bundler) token(w http.ResponseWriter, r *http.Request) {
	address := r.PathValue("address")
	if !isAddress.MatchString(address) {
		http.Error(w, "not an address", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountTime)
	defer cancel()
	t, err := readToken(ctx, b.node, address)
	reply(w, t, err)
}

func readToken(ctx context.Context, node *eth.Client, address string) (*TokenInfo, error) {
	// A contract that reverts does not have the function.
	ask := func(function string) ([]byte, error) {
		var out string
		err := node.Call(ctx, &out, "eth_call", map[string]string{"to": address, "input": aa.Selector(function), "gas": hexGas(tokenGas)}, "latest")
		var refused *eth.Error
		if err != nil && !errors.As(err, &refused) {
			return nil, err
		}
		return eth.Bytes(out), nil
	}
	symbol, err := ask("symbol()")
	if err != nil {
		return nil, err
	}
	decimals, err := ask("decimals()")
	if err != nil {
		return nil, err
	}
	t := &TokenInfo{Symbol: plainText(symbol)}
	if n := new(big.Int).SetBytes(decimals); len(decimals) == 32 && n.Cmp(big.NewInt(maxDecimals)) <= 0 {
		places := int(n.Int64())
		t.Decimals = &places
	}
	return t, nil
}

// plainText reads a string that a function returned, or the 32 bytes that some
// older tokens have in its place.
func plainText(out []byte) string {
	if len(out) == 32 {
		out = bytes.TrimRight(out, "\x00")
	} else {
		if len(out) < 64 {
			return ""
		}
		size := new(big.Int).SetBytes(out[32:64])
		if out = out[64:]; size.Cmp(big.NewInt(int64(len(out)))) > 0 {
			return ""
		}
		out = out[:size.Int64()]
	}
	if len(out) > maxSymbol || bytes.ContainsFunc(out, func(r rune) bool { return r < ' ' || r > '~' }) {
		return ""
	}
	return strings.TrimSpace(string(out))
}
