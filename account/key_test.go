package account

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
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
	public := k.mldsa.Public().(*mldsa.PublicKey)
	if err := mldsa.Verify(public, hash[:], sig, nil); err != nil || len(sig) != len(Placeholder) {
		t.Errorf("%d bytes: %v", len(sig), err)
	}
	if mldsa.Verify(public, make([]byte, 32), sig, nil) == nil {
		t.Error("the signature fits another hash")
	}
}

// outside is a signer that gives away no more of its key than an HSM does.
type outside struct{ key *mldsa.PrivateKey }

func (o outside) Public() crypto.PublicKey { return o.key.PublicKey() }

func (o outside) Sign(random io.Reader, message []byte, opts crypto.SignerOpts) ([]byte, error) {
	if len(message) != 32 || opts.HashFunc() != 0 {
		return nil, fmt.Errorf("asked to sign %d bytes with %v", len(message), opts)
	}
	return o.key.Sign(random, message, nil)
}

func TestKeyOf(t *testing.T) {
	own := seeded(t, make([]byte, 32))
	k, err := KeyOf(outside{own.mldsa.(*mldsa.PrivateKey)})
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(19480, Factory, k, [32]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := New(19480, Factory, own, [32]byte{}); a.Address != b.Address {
		t.Errorf("account %s, want %s", a.Address, b.Address)
	}
	hash := [32]byte{1, 2, 3}
	sig, err := k.Sign(hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := mldsa.Verify(own.mldsa.Public().(*mldsa.PublicKey), hash[:], sig, nil); err != nil {
		t.Error(err)
	}
	if a.Save(t.TempDir()+"/key.json") == nil {
		t.Error("a file was written without the key")
	}
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	large, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []crypto.Signer{other, large} {
		if _, err := KeyOf(s); err == nil {
			t.Errorf("%T taken for an ML-DSA-44 key", s)
		}
	}
}
