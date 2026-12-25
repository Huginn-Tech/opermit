// Package account creates and uses ERC-4337 accounts on QMS that an ML-DSA-44
// key (FIPS 204) controls. The contracts are in contracts/src.
//
// NewKey and New make an account, and Save keeps it in a file. A Client
// prepares and sends its operations; the first one creates the account:
//
//	key, err := account.NewKey(false)
//	a, err := account.New(19480, account.Factory, key, [32]byte{})
//	err = a.Save("key.json")
//
//	client := account.NewClient(node, bundler)
//	op, err := client.Prepare(ctx, a, account.Call{To: to})
//	err = client.Send(ctx, op)
//	receipt, err := client.Wait(ctx, op)
package account

import (
	"bytes"
	"crypto"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha3"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"math/bits"
	"slices"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

const (
	q = 8380417 // the modulus of ML-DSA

	keyCodeSize = 1 + 64 + 4*1024 + 16*1024
)

// PublicKeySize is that of an ML-DSA-44 public key in bytes.
const PublicKeySize = 1312

// Placeholder is a signature to estimate gas with. It has the form of a real
// one, so the verifier does all of its work before it refuses it.
var Placeholder = slices.Concat(bytes.Repeat([]byte{0x55}, 2336), make([]byte, 84))

// Key signs for an account.
type Key struct {
	mldsa crypto.Signer
	ecdsa *secp256k1.PrivateKey // nil unless the account wants both signatures
}

// Expand returns the code of the contract that holds an ML-DSA-44 public key
// for the on-chain verifier: a zero byte, the hash of the key, t1 and the
// matrix A, both ready for multiplication. It refuses a degenerate key, whose
// t1 is mostly close to zero.
func Expand(publicKey []byte) ([]byte, error) {
	if len(publicKey) != PublicKeySize {
		return nil, errors.New("an ML-DSA-44 public key has 1,312 bytes")
	}
	rho, t1 := publicKey[:32], publicKey[32:]
	code := append(make([]byte, 1, keyCodeSize), sha3.SumSHAKE256(publicKey, 64)...)
	large := 0
	for i := range 4 {
		var t [256]uint32
		for k := range t {
			b := t1[320*i+10*k/8:]
			v := (uint32(b[0]) | uint32(b[1])<<8) >> (10 * k % 8) & 1023
			// Outside of these, t1 scaled by 2^13 is close to zero modulo q.
			if v >= 12 && v <= 1011 {
				large++
			}
			t[k] = v << 13
		}
		ntt(&t)
		code = pack(code, &t)
	}
	// The challenge of a signature is multiplied by t1. When most of t1 is
	// close to zero it drops out, and no secret is needed to sign. In a key
	// that was generated 98% are large.
	if large < 512 {
		return nil, errors.New("this public key is degenerate: a signature for it needs no secret key")
	}
	for i := range byte(4) {
		for j := range byte(4) {
			code = pack(code, sampleNTT(rho, j, i))
		}
	}
	return code, nil
}

// pack appends 32 words of eight coefficients, the first in the lowest bits.
func pack(code []byte, p *[256]uint32) []byte {
	for i := 0; i < 256; i += 8 {
		for k := 7; k >= 0; k-- {
			code = binary.BigEndian.AppendUint32(code, p[i+k])
		}
	}
	return code
}

// ntt is algorithm 41 of FIPS 204.
func ntt(w *[256]uint32) {
	m := 0
	for size := 128; size > 0; size /= 2 {
		for start := 0; start < 256; start += 2 * size {
			m++
			for j := start; j < start+size; j++ {
				t := mul(zetas[m], w[j+size])
				w[j+size] = (w[j] + q - t) % q
				w[j] = (w[j] + t) % q
			}
		}
	}
}

// zetas holds 1753 to the power of each index with its bits reversed.
var zetas = func() (z [256]uint32) {
	power := uint32(1)
	for i := range z {
		z[bits.Reverse8(uint8(i))] = power
		power = mul(power, 1753)
	}
	return z
}()

func mul(a, b uint32) uint32 { return uint32(uint64(a) * uint64(b) % q) }

// sampleNTT is algorithm 30 of FIPS 204.
func sampleNTT(rho []byte, column, row byte) *[256]uint32 {
	h := sha3.NewSHAKE128()
	h.Write(rho)
	h.Write([]byte{column, row})
	var p [256]uint32
	for n, b := 0, make([]byte, 3); n < len(p); {
		h.Read(b)
		if v := uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2]&127)<<16; v < q {
			p[n] = v
			n++
		}
	}
	return &p
}

// NewKey generates a key, with an ECDSA key next to it if both have to sign.
func NewKey(both bool) (*Key, error) {
	k := &Key{}
	var err error
	if k.mldsa, err = mldsa.GenerateKey(mldsa.MLDSA44()); err == nil && both {
		k.ecdsa, err = secp256k1.GeneratePrivateKey()
	}
	return k, err
}

// KeyOf returns a key that stays where it is, in an HSM or a KMS for example.
// Public of the signer returns an ML-DSA-44 *mldsa.PublicKey. Sign gets the 32
// bytes to sign themselves, not a digest of them, for a signature with an empty
// context.
func KeyOf(s crypto.Signer) (*Key, error) {
	public, ok := s.Public().(*mldsa.PublicKey)
	if !ok || len(public.Bytes()) != PublicKeySize {
		return nil, errors.New("the signer has no ML-DSA-44 key")
	}
	return &Key{mldsa: s}, nil
}

// parseKey reads the hex form a key file has. ecdsa may be empty.
func parseKey(seed, ecdsa string) (*Key, error) {
	k := &Key{}
	b, err := hex.DecodeString(seed)
	if err == nil {
		k.mldsa, err = mldsa.NewPrivateKey(mldsa.MLDSA44(), b)
	}
	if err == nil && ecdsa != "" {
		k.ecdsa, err = parseECDSA(ecdsa)
	}
	return k, err
}

func parseECDSA(s string) (*secp256k1.PrivateKey, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	var k secp256k1.ModNScalar
	if err != nil || len(b) != 32 || k.SetByteSlice(b) || k.IsZero() {
		return nil, errors.New("not a private key of 32 bytes in hex")
	}
	return secp256k1.NewPrivateKey(&k), nil
}

// Public returns the ML-DSA-44 public key.
func (k *Key) Public() []byte { return k.mldsa.Public().(*mldsa.PublicKey).Bytes() }

// Signer returns the key as an account stores it. The address of its key
// contract depends on the factory that deploys it.
func (k *Key) Signer(factory string) (Signer, error) {
	code, err := Expand(k.Public())
	if err != nil {
		return Signer{}, err
	}
	s := Signer{Verifier: Verifier, Key: keyAddress(factory, code), KeyHash: [32]byte(eth.Keccak(code))}
	if k.ecdsa != nil {
		s.ECDSA = eth.Address(k.ecdsa.PubKey())
	}
	return s, nil
}

// keyAddress is where the factory deploys the code of a key. The ten bytes in
// front of it return it.
func keyAddress(factory string, code []byte) string {
	return create2(factory, make([]byte, 32), append(eth.Bytes("0x61504180600a3d393df3"), code...))
}

// Sign signs a hash the way the account checks it.
func (k *Key) Sign(hash [32]byte) ([]byte, error) {
	sig, err := k.mldsa.Sign(rand.Reader, hash[:], &mldsa.Options{})
	if err != nil || k.ecdsa == nil {
		return sig, err
	}
	c := ecdsa.SignCompact(k.ecdsa, eth.Keccak([]byte("\x19Ethereum Signed Message:\n32"), hash[:]), false)
	return slices.Concat(sig, c[1:], c[:1]), nil // v comes last
}

// PlaceholderFor returns the Placeholder for an account with one or with both
// keys.
func PlaceholderFor(both bool) []byte {
	if !both {
		return Placeholder
	}
	return slices.Concat(Placeholder, bytes.Repeat([]byte{0x55}, 64), []byte{27})
}
