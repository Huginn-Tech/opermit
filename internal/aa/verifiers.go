package aa

import (
	"encoding/binary"
	"math/big"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// Schemes a signature can be named by. The name says which verification ran
// and accepted, never how large the signature was.
const (
	MLDSA44 = "ML-DSA-44"
	WOTS    = "WOTS"
	LMS     = "LMS"
	SPHINCS = "SPHINCS+"
)

// Verifier is a contract that accounts call to check a signature.
type Verifier struct {
	Name     string // in its verified source, empty without one
	Scheme   string // empty for a classical or an unknown one
	CodeHash string // when an estimate relies on the code
	Gas      uint64 // of a matching signature over 32 bytes, for estimates
}

// Verifiers are the known verifier contracts of QMS Testnet. The names are from
// the same places as those of other contracts. The one without a name says itself
// that its parameter set is one of SPHINCS+. The two called MLDSA44Verifier have
// the same code: an account moves from one to the other and keeps its address.
var Verifiers = map[string]Verifier{
	"0xdc1ccdcebaff06356563a85489f329dda01be18c": {"MLDSA44Verifier", MLDSA44, storedKey, 1_226_000},
	"0x1a4906c229762b55c89c9bb945e3e123860d4d30": {"MLDSA44Verifier", MLDSA44, storedKey, 1_226_000},
	"0x23b23b34babd152fb4af9e4e83ebd1bbc62b02e5": {"HashBasedValidator", WOTS, "", 0},
	"0x8a7f64a8f3a9d78b06f1359bf1bc43504ffb4ad9": {"HashBasedValidator", WOTS, "", 0},
	"0x454ad7dc725c645a6f1b78059b5335b6fe5c42ba": {"HashBasedValidator", WOTS, "", 0},
	"0x0ecfef1bafde2add35eb64a753daa78d1cfe73d7": {"HashBasedValidator", WOTS, "", 0},
	"0x4540148d88a1d7db5811824b05d4d10132bf406d": {"HashBasedValidator", WOTS, "", 0},
	"0xb24f55907aa5a43e772b1ea0d3955c802767ade5": {"HybridValidator", WOTS, "", 0}, // and ECDSA
	"0x0f7a6ffdcb91a37be61fe82a0915f9d9b066ebad": {"ECDSAValidator", "", "", 0},
	"0xef75c3e037d29a384b656fcd5558ee61379f2971": {"ECDSAValidator", "", "", 0},
	"0xfd75f719e7d8c7fc3acc4a54e6d9f10453dc89b2": {"ECDSAValidator", "", "", 0},
	"0x932dc77d98010cef34eaa1d3c2a222047e6a1e65": {"ECDSAValidator", "", "", 0},
	"0xf8a81767e52dfdbfa96f2e89628b6068a7996567": {"ECDSAValidator", "", "", 0},
	"0x40df7e23f0ff67f6819169c1e77e61bd4541e117": {"MLDSAVerifier", MLDSA44, givenKey, 5_758_000},
	"0x5afec0756e47697c6eae592debf44c4e67b0fd0a": {"", SPHINCS, "", 0},
}

// storedKey is the code hash of MLDSA44Verifier, which the accounts in
// contracts/src rely on: it reads the public key from a contract.
const storedKey = "0x478f3c15d746f22026973b8815915f45df5a1d04af056e0638ec6422e1dbc68a"

// givenKey is the code hash of MLDSAVerifier, which is handed the public key.
// It first looks for a stored form of the key, at an address that a contract at
// address zero would have to create. So there is never any code.
const givenKey = "0xdff861ad3af6d490582117bc2026936dd2933474269fbf2f04b69e5018ef0af6"

// ReadsKey reports whether an address is a verifier with that code.
func ReadsKey(address string) bool { return Verifiers[address].CodeHash == storedKey }

var (
	// The functions of the ML-DSA-44 verifiers. The first one reads the public
	// key from a contract, the other is handed it. It takes the scheme, which is
	// 0 for ML-DSA-44, then key, message and signature.
	Verify        = Selector("verify(address,bytes,bytes)")
	VerifyWithKey = Selector("verify(uint8,bytes,bytes,bytes)")

	// The one of the SPHINCS+ verifier: both halves of the key, then the message.
	VerifyHash = Selector("verify(bytes32,bytes32,bytes32,bytes)")

	validateSignature = Selector("validateSignature(address,bytes32,bytes)")

	zeroWord = eth.Hex(word(big.NewInt(0)))
	oneWord  = eth.Hex(word(big.NewInt(1)))
)

// identify names the verifier a validation called and the scheme that
// accepted the signature. An account can call a verifier and ignore its
// answer, so the scheme is named only when that answer was yes.
func identify(validation *eth.Call, hash string, signature []byte) (verifier, scheme string) {
	hashes := 0
	walk(validation, func(c *eth.Call) bool {
		v, known := Verifiers[c.To]
		if known && verifier == "" {
			verifier = c.To
		}
		if known && c.To == verifier && accepted(c, hash) {
			scheme = v.Scheme
		}
		if c.To == precompile(0x02) {
			hashes++
		}
		return true
	})
	// LMS accounts have no verifier contract. What shows is the format of RFC
	// 8554 (LMS_SHA256_M32_H10 with LMOTS_SHA256_N32_W4), at least one hash
	// for each of its 67 chains, and an account that accepted the signature.
	own := ""
	switch {
	case verifier != "":
	case hashes >= 67 && len(signature) == 2508 &&
		string(signature[4:8]) == "\x00\x00\x00\x03" && string(signature[2184:2188]) == "\x00\x00\x00\x06":
		own = LMS
	// The accounts of QShield have none either, and hash without a call. What
	// shows is their EntryPoint and the format in their source: the index of one
	// of 64 leaves, 67 chains and a path of six hashes.
	case validation.From == qshield && len(signature) == 4+67*32+6*32 && binary.BigEndian.Uint32(signature) < 64:
		own = WOTS
	}
	if own != "" {
		d := &dec{b: eth.Bytes(validation.Output)}
		if w := d.window(0); w.signer.Sign() == 0 && !d.bad && validation.Error == "" {
			scheme = own
		}
	}
	return verifier, scheme
}

// matched reports whether a verifier found the signature to match. The
// validators answer with ERC-4337 validation data, where zero is a match.
func matched(c *eth.Call) bool {
	switch callSelector(c) {
	case Verify, VerifyWithKey, VerifyHash:
		return c.Error == "" && c.Output == oneWord
	case validateSignature:
		return c.Error == "" && c.Output == zeroWord
	}
	return false
}

// accepted reports whether a verifier found the signature over this hash to
// match. eth.Tracer keeps the input up to the end of the message.
func accepted(c *eth.Call, hash string) bool {
	if !matched(c) || len(hash) != 66 {
		return false
	}
	d, at := &dec{b: eth.Bytes(c.Input)[4:]}, 32 // of the argument that holds the message
	switch callSelector(c) {
	case validateSignature:
		return hashIn(c) == hash
	case VerifyHash:
		return eth.Hex(d.word(64)) == hash
	case VerifyWithKey:
		if d.big(0).Sign() != 0 { // another scheme than ML-DSA-44
			return false
		}
		at = 64
	}
	return eth.Hex(d.bytes(d.num(at))) == hash
}
