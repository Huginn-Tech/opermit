package bundle

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

// Account is an address as the latest block has it. Deposit, stake and nonce
// are those the canonical EntryPoint keeps for it; amounts are in wei.
type Account struct {
	Block        uint64   `json:"block"`
	Balance      *big.Int `json:"balance"`
	Deposit      *big.Int `json:"deposit"`
	Stake        *big.Int `json:"stake"`
	UnstakeDelay uint64   `json:"unstakeDelay"` // seconds
	Nonce        uint64   `json:"nonce"`        // the next one with key 0
	Code         int      `json:"code"`         // bytes
	Delegate     string   `json:"delegate"`     // contract whose code the account runs (EIP-7702), or empty
}

// accountTime is short: a page waits for the answer.
const accountTime = time.Second

var isAddress = regexp.MustCompile(`^0x[0-9a-f]{40}$`)

// account answers GET /account/{address}, for the web process, which has no
// connection to the node.
func (b *Bundler) account(w http.ResponseWriter, r *http.Request) {
	address := r.PathValue("address")
	if !isAddress.MatchString(address) {
		http.Error(w, "not an address", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountTime)
	defer cancel()
	a, err := readAccount(ctx, b.node, address)
	reply(w, a, err)
}

func selector(signature string) string { return eth.Hex(eth.Keccak([]byte(signature))[:4]) }

var (
	getDepositInfo = selector("getDepositInfo(address)")
	getNonce       = selector("getNonce(address,uint192)")
)

// nonceQuery is the input of the call that asks the EntryPoint for the next
// nonce with the key of this one.
func nonceQuery(address string, nonce *big.Int) string {
	return fmt.Sprintf("%s%s%s%064x", getNonce, strings.Repeat("0", 24), address[2:], new(big.Int).Rsh(nonce, 64))
}

func readAccount(ctx context.Context, node *eth.Client, address string) (*Account, error) {
	word := strings.Repeat("0", 24) + address[2:]
	view := func(input string) eth.Request {
		return eth.Request{Method: "eth_call", Params: []any{map[string]string{"to": EntryPoint, "input": input}, "latest"}}
	}
	res, err := node.Batch(ctx, []eth.Request{
		{Method: "eth_blockNumber"},
		{Method: "eth_getBalance", Params: []any{address, "latest"}},
		{Method: "eth_getCode", Params: []any{address, "latest"}},
		view(getDepositInfo + word),
		view(nonceQuery(address, new(big.Int))),
	})
	if err != nil {
		return nil, err
	}
	var fields [5]string
	for i := range fields {
		if json.Unmarshal(res[i], &fields[i]) != nil || fields[i] == "" {
			return nil, fmt.Errorf("result %d: %q", i, res[i])
		}
	}
	info, nonce := eth.Bytes(fields[3]), eth.Bytes(fields[4])
	if len(info) != 5*32 || len(nonce) != 32 {
		return nil, fmt.Errorf("the EntryPoint answered %d and %d bytes", len(info), len(nonce))
	}
	number := func(b []byte) *big.Int { return new(big.Int).SetBytes(b) }
	code := eth.Bytes(fields[2])
	a := &Account{
		Block:   hexInt(fields[0]).Uint64(),
		Balance: hexInt(fields[1]),
		// deposit, staked, stake, unstakeDelaySec, withdrawTime
		Deposit:      number(info[:32]),
		Stake:        number(info[64:96]),
		UnstakeDelay: number(info[96:128]).Uint64(),
		Nonce:        number(nonce).Uint64(),
		Code:         len(code),
	}
	if len(code) == 23 && [3]byte(code) == [3]byte{0xef, 0x01, 0x00} {
		a.Delegate = eth.Hex(code[3:])
	}
	return a, nil
}
