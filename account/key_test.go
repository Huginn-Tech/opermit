package account

import (
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

func seeded(t *testing.T, seed []byte) *Key {
	t.Helper()
	k, err := parseKey(hex.EncodeToString(seed), "")
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// The deployed verifier accepted signatures for the first key's code. The
// other 200 hashes come from a second implementation it accepted as well.
func TestExpand(t *testing.T) {
	file, err := os.ReadFile("testdata/keycode.txt")
	if err != nil {
		t.Fatal(err)
	}
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(i)
	}
	seeds := [][]byte{seed}
	want := []string{"82471dd36b224304267a561d4e07e431ec75a505c90309904a17f1705db0c209"}
	for i, hash := range strings.Fields(string(file)) {
		s := sha256.Sum256(fmt.Appendf(nil, "cupel key %d", i))
		seeds, want = append(seeds, s[:]), append(want, hash)
	}
	for i, s := range seeds {
		code, err := Expand(seeded(t, s).Public())
		if err != nil || hex.EncodeToString(eth.Keccak(code)) != want[i] {
			t.Fatalf("seed %x: %d bytes with hash %x, %v", s, len(code), eth.Keccak(code), err)
		}
	}
	if len(want) != 201 {
		t.Errorf("%d vectors", len(want))
	}
}

// Anybody can sign for these.
func TestExpandDegenerate(t *testing.T) {
	good := seeded(t, make([]byte, 32)).Public()
	for name, key := range map[string][]byte{
		"zero":      append(bytes.Clone(good[:32]), make([]byte, 1280)...),
		"all bits":  append(bytes.Clone(good[:32]), bytes.Repeat([]byte{0xff}, 1280)...),
		"most zero": append(bytes.Clone(good[:600]), make([]byte, 712)...),
		"short":     good[1:],
		"":          nil,
	} {
		if _, err := Expand(key); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSign(t *testing.T) {
	k, hash := seeded(t, make([]byte, 32)), [32]byte{1, 2, 3}
	sig, err := k.Sign(hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := mldsa.Verify(k.mldsa.PublicKey(), hash[:], sig, nil); err != nil || len(sig) != len(Placeholder) {
		t.Errorf("%d bytes: %v", len(sig), err)
	}
	if mldsa.Verify(k.mldsa.PublicKey(), make([]byte, 32), sig, nil) == nil {
		t.Error("the signature fits another hash")
	}
}
