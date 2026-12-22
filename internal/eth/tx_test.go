package eth

import (
	"bufio"
	"encoding/json"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

// signer recovers the account that signed a transaction.
func signer(t *testing.T, tx UnsignedTx, parity byte, r, s []byte) string {
	t.Helper()
	sig := append(append([]byte{27 + parity}, r...), s...)
	key, _, err := ecdsa.RecoverCompact(sig, keccak(tx.encode()))
	if err != nil {
		t.Fatal(err)
	}
	return Address(key)
}

// Two bundles mined on the chain. The r of the first has a leading zero.
func TestMinedTransactions(t *testing.T) {
	f, err := os.Open("testdata/mined-txs.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	n := 0
	for ; lines.Scan(); n++ {
		var reply struct {
			Result struct {
				ChainID, Nonce, Gas, MaxFeePerGas, MaxPriorityFeePerGas, YParity Uint

				To, Input, R, S, Hash, From string
			}
		}
		if err := json.Unmarshal(lines.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		m := reply.Result
		tx := UnsignedTx{
			ChainID: uint64(m.ChainID), Nonce: uint64(m.Nonce), Gas: uint64(m.Gas), To: m.To, Input: Bytes(m.Input),
			Fees: Fees{Max: uint64(m.MaxFeePerGas), Tip: uint64(m.MaxPriorityFeePerGas)},
		}
		word := func(quantity string) []byte {
			v, ok := new(big.Int).SetString(strings.TrimPrefix(quantity, "0x"), 16)
			if !ok {
				t.Fatalf("quantity %q", quantity)
			}
			return v.FillBytes(make([]byte, 32))
		}
		r, s := word(m.R), word(m.S)
		if got := Hex(keccak(tx.signed(byte(m.YParity), r, s))); got != m.Hash {
			t.Errorf("hash %s, mined as %s", got, m.Hash)
		}
		if got := signer(t, tx, byte(m.YParity), r, s); got != m.From {
			t.Errorf("signer %s, mined from %s", got, m.From)
		}
	}
	if err := lines.Err(); err != nil || n != 2 {
		t.Fatalf("%d transactions, %v", n, err)
	}
}

func TestSign(t *testing.T) {
	key := secp256k1.PrivKeyFromBytes([]byte{1}) // the private key 1, known to everyone
	const address = "0x7e5f4552091a69125d5dfcb7b8c2659029395bdf"
	if got := Address(key.PubKey()); got != address {
		t.Fatalf("address %s", got)
	}
	for nonce := range uint64(20) { // both parities occur
		tx := UnsignedTx{ChainID: 19480, Nonce: nonce, Fees: Fees{Max: 9, Tip: 2}, Gas: 21000, To: address}
		raw, hash := tx.Sign(key)
		sig := ecdsa.SignCompact(key, keccak(tx.encode()), false)
		if got := signer(t, tx, sig[0]-27, sig[1:33], sig[33:]); got != address {
			t.Errorf("nonce %d: signer %s", nonce, got)
		}
		if raw[0] != 2 || hash != Hex(keccak(raw)) {
			t.Errorf("nonce %d: raw %x with hash %s", nonce, raw, hash)
		}
	}
}

func TestRLP(t *testing.T) {
	long := []byte(strings.Repeat("a", 56))
	for _, c := range []struct {
		got  []byte
		want string
	}{
		{rlpUint(0), "0x80"},
		{rlpUint(15), "0x0f"},
		{rlpUint(127), "0x7f"},
		{rlpUint(128), "0x8180"},
		{rlpUint(1024), "0x820400"},
		{rlpBytes([]byte("dog")), "0x83646f67"},
		{rlpBytes(long), "0xb838" + Hex(long)[2:]},
		{rlpBytes(make([]byte, 1024))[:3], "0xb90400"},
		{rlpList(), "0xc0"},
		{rlpList(rlpBytes([]byte("cat")), rlpBytes([]byte("dog"))), "0xc88363617483646f67"},
		{rlpList(rlpBytes(long))[:2], "0xf83a"},
	} {
		if Hex(c.got) != c.want {
			t.Errorf("got %x, want %s", c.got, c.want)
		}
	}
}
