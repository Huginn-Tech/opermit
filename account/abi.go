package account

import (
	"fmt"
	"math/big"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Call is one call an account makes. Value is in wei; nil is none.
type Call struct {
	To    string
	Value *big.Int
	Data  []byte
}

// encode returns the ABI encoding of arguments: an address as a string, a
// number, a word, a Signer, bytes, or a list of calls.
func encode(args ...any) []byte {
	var head, tail []byte
	type later struct{ at, offset int }
	var offsets []later
	dynamic := func(b []byte) {
		offsets = append(offsets, later{len(head), len(tail)})
		head = append(head, make([]byte, 32)...)
		tail = append(tail, b...)
	}
	for _, a := range args {
		switch a := a.(type) {
		case string:
			head = append(head, word(new(big.Int).SetBytes(eth.Bytes(a)))...)
		case int:
			head = append(head, word(big.NewInt(int64(a)))...)
		case *big.Int:
			head = append(head, word(a)...)
		case [32]byte:
			head = append(head, a[:]...)
		case Signer:
			head = append(head, encode(a.Verifier, a.Key, a.KeyHash, a.ECDSA)...)
		case []byte:
			b := append(word(big.NewInt(int64(len(a)))), a...)
			dynamic(append(b, make([]byte, -len(a)&31)...))
		case []Call:
			b := word(big.NewInt(int64(len(a))))
			var items []byte
			for _, c := range a {
				b = append(b, word(big.NewInt(int64(32*len(a)+len(items))))...)
				items = append(items, encode(c.To, c.value(), c.Data)...)
			}
			dynamic(append(b, items...))
		default:
			panic(fmt.Sprintf("no ABI type for %T", a))
		}
	}
	for _, o := range offsets {
		copy(head[o.at:], word(big.NewInt(int64(len(head)+o.offset))))
	}
	return append(head, tail...)
}

// calldata returns the input of a call to the function with this signature.
func calldata(function string, args ...any) []byte {
	return append(eth.Keccak([]byte(function))[:4], encode(args...)...)
}

func word(n *big.Int) []byte { return n.FillBytes(make([]byte, 32)) }

func (c Call) value() *big.Int {
	if c.Value == nil {
		return new(big.Int)
	}
	return c.Value
}

// create2 returns the address a contract gets from CREATE2 (EIP-1014).
func create2(from string, salt, initCode []byte) string {
	return eth.Hex(eth.Keccak([]byte{0xff}, eth.Bytes(from), salt, eth.Keccak(initCode))[12:])
}

// Checksum writes an address the way EIP-55 does, so that a typing error shows.
func Checksum(address string) string { return aa.Checksum(strings.ToLower(address)) }

// ParseAddress reads an address. One in mixed case has to carry its checksum.
func ParseAddress(s string) (string, error) {
	low := strings.ToLower(s)
	if len(s) != 42 || low[:2] != "0x" || len(eth.Bytes(low)) != 20 {
		return "", fmt.Errorf("%q is not an address", s)
	}
	if digits := s[2:]; digits != low[2:] && digits != strings.ToUpper(digits) && s != Checksum(low) {
		return "", fmt.Errorf("the checksum of address %s is wrong: compare it with the original", s)
	}
	return low, nil
}
