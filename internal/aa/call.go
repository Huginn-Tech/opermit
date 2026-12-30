package aa

import (
	"math/big"
	"slices"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Call is what an operation asks its account to do. The kinds are send (value
// only), call, batch, own (a function of the account itself) and none. A batch
// of one call is that call.
type Call struct {
	Kind     string   `json:"kind"`
	To       []string `json:"to,omitempty"`       // each address once, at most maxTargets
	Value    string   `json:"value,omitempty"`    // wei, summed over a batch
	Selector string   `json:"selector,omitempty"` // of the function called, or of the account's own
	Count    int      `json:"count,omitempty"`    // calls in a batch

	// Main is the address the main call of a batch goes to, and Selector then its
	// function. The main call is the last one that is not a token approval; when
	// it only sends a value, the batch has none.
	Main string `json:"main,omitempty"`

	// Failed is the call of a batch, from 1, at which an operation that failed
	// stopped.
	Failed int `json:"failed,omitempty"`
}

// maxTargets bounds the addresses kept of one batch.
const maxTargets = 32

var (
	execute      = Selector("execute(address,uint256,bytes)")
	executeMode  = Selector("execute(bytes32,bytes)") // ERC-7579
	executeBatch = Selector("executeBatch(address[],uint256[],bytes[])")
	executeCalls = Selector("executeBatch((address,uint256,bytes)[])")

	approve = Selector("approve(address,uint256)")
)

// DecodeCall reads the calldata of an operation. Arguments that a contract
// would refuse to decode leave the account's own function.
func DecodeCall(callData []byte) *Call {
	if len(callData) < 4 {
		return &Call{Kind: "none"}
	}
	own := &Call{Kind: "own", Selector: eth.Hex(callData[:4])}
	n, call := calls(callData)
	if n < 0 {
		return own
	}
	c, sum := &Call{Kind: "batch", Count: n}, new(big.Int)
	for i := range n {
		to, value, data, ok := call(i)
		if !ok {
			return own
		}
		function, main := "", ""
		if len(data) >= 4 {
			function, main = eth.Hex(data[:4]), to
		}
		switch {
		case n > 1 && function != approve:
			c.Selector, c.Main = function, main
		case n > 1:
		case function != "":
			c = &Call{Kind: "call", Selector: function}
		default:
			c = &Call{Kind: "send"}
		}
		if len(c.To) < maxTargets && !slices.Contains(c.To, to) {
			c.To = append(c.To, to)
		}
		sum.Add(sum, value)
	}
	c.Value = sum.String()
	return c
}

// calls finds the calls in the arguments of the account's function: how many
// there are, and a function that reads one of them and reports whether it could.
// The number is negative when there are none to find.
func calls(callData []byte) (n int, call func(i int) (to string, value *big.Int, data []byte, ok bool)) {
	d := &dec{b: callData[4:]}
	switch eth.Hex(callData[:4]) {
	case execute:
		return 1, func(int) (string, *big.Int, []byte, bool) {
			to, value, data := d.target(0), d.big(32), d.bytes(d.num(64))
			return to, value, data, !d.bad
		}
	case executeMode:
		mode, packed := d.word(0), d.bytes(d.num(32))
		if mode[0] != 0 || len(packed) < 52 { // not a single call
			return -1, nil
		}
		return 1, func(int) (string, *big.Int, []byte, bool) {
			return eth.Hex(packed[:20]), new(big.Int).SetBytes(packed[20:52]), packed[52:], !d.bad
		}
	case executeBatch:
		to, values, data := d.num(0), d.num(32), d.num(64)
		n, paid := d.num(to), d.num(values)
		// Accounts take an empty list of values for calls that send nothing.
		if d.bad || n > len(d.b)/32 || d.num(data) != n || paid != 0 && paid != n {
			return -1, nil
		}
		return n, func(i int) (string, *big.Int, []byte, bool) {
			value := new(big.Int)
			if paid > 0 {
				value = d.big(values + 32 + 32*i)
			}
			a, b := d.target(to+32+32*i), d.bytes(data+32+d.num(data+32+32*i))
			return a, value, b, !d.bad
		}
	case executeCalls:
		list := d.num(0)
		n := d.num(list)
		if d.bad || n > len(d.b)/32 {
			return -1, nil
		}
		return n, func(i int) (string, *big.Int, []byte, bool) {
			at := list + 32 + d.num(list+32+32*i)
			to, value, data := d.target(at), d.big(at+32), d.bytes(at+d.num(at+64))
			return to, value, data, !d.bad
		}
	}
	return -1, nil
}

// target reads an address as a contract does, which refuses one with anything
// in front of it.
func (d *dec) target(i int) string {
	w := d.word(i)
	if [12]byte(w) != [12]byte{} {
		d.bad = true
	}
	return eth.Hex(w[12:])
}
