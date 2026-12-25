package aa

import (
	"encoding/binary"
	"math/big"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Checksum returns a lower-case address with the capitals of EIP-55.
func Checksum(address string) string {
	b := []byte(address)
	for i, h := range eth.Hex(eth.Keccak(b[2:]))[2:42] {
		if b[2+i] >= 'a' && h >= '8' {
			b[2+i] -= 'a' - 'A'
		}
	}
	return string(b)
}

// Selector returns the first four bytes of a call to the function with this
// signature, or of the data of a custom error.
func Selector(sig string) string { return eth.Hex(eth.Keccak([]byte(sig))[:4]) }

func topic(sig string) string { return eth.Hex(eth.Keccak([]byte(sig))) }

// word encodes n, of at most 256 bits.
func word(n *big.Int) []byte { return n.FillBytes(make([]byte, 32)) }

// pair packs two numbers of at most 128 bits into one word.
func pair(hi, lo *big.Int) []byte {
	return append(hi.FillBytes(make([]byte, 16)), lo.FillBytes(make([]byte, 16))...)
}

// dec reads ABI words from untrusted bytes. An out-of-range read sets bad
// and returns zero, so callers decode straight through and check bad once.
type dec struct {
	b   []byte
	bad bool
}

func (d *dec) word(i int) []byte {
	if i < 0 || i+32 > len(d.b) {
		d.bad = true
		return make([]byte, 32)
	}
	return d.b[i : i+32]
}

// num reads an offset or a length.
func (d *dec) num(i int) int {
	w := d.word(i)
	for _, x := range w[:28] {
		if x != 0 {
			d.bad = true
			return 0
		}
	}
	return int(binary.BigEndian.Uint32(w[28:]))
}

func (d *dec) big(i int) *big.Int { return new(big.Int).SetBytes(d.word(i)) }

func (d *dec) addr(i int) string { return eth.Hex(d.word(i)[12:]) }

// bytes reads a length-prefixed value at i.
func (d *dec) bytes(i int) []byte {
	n := d.num(i)
	if d.bad || i+32+n > len(d.b) {
		d.bad = true
		return nil
	}
	return d.b[i+32 : i+32+n]
}
