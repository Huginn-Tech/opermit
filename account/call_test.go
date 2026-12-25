package account

import (
	"math/big"
	"strings"
	"testing"
)

// What a call cannot mean must not become another call: bytes that are no
// address would be the zero address, and a negative amount a positive one.
func TestPrepareRefusesCall(t *testing.T) {
	key, err := NewKey(false)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(19480, Factory, key, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	c, to := NewClient("http://127.0.0.1:1", "http://127.0.0.1:1"), "0x"+strings.Repeat("ab", 20)
	for _, call := range []Call{
		{}, {To: "alice"}, {To: "0x1234"}, {To: to + "ab"},
		{To: to, Value: big.NewInt(-5)}, {To: to, Value: new(big.Int).Lsh(big.NewInt(1), 256)},
	} {
		if _, err := c.Prepare(t.Context(), a, Call{To: to}, call); err == nil || !strings.HasPrefix(err.Error(), "call 2: ") {
			t.Errorf("%+v: %v", call, err)
		}
	}
	if _, err := c.Prepare(t.Context(), a, Call{To: Checksum(to)}); err == nil || strings.HasPrefix(err.Error(), "call") {
		t.Errorf("a proper call: %v", err)
	}
}
