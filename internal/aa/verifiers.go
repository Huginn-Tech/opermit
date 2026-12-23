package aa

import (
	"math/big"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

// Schemes a signature can be named by. The name says which verification ran
// and accepted, never how large the signature was.
const (
	MLDSA44 = "ML-DSA-44"
	WOTS    = "WOTS"
	LMS     = "LMS"
)

// Verifier is a contract that accounts call to check a signature.
type Verifier struct {
	Name     string // in its verified source, empty without one
	Scheme   string // empty for a classical or an unknown one
	CodeHash string // when an estimate relies on the code
	Gas      uint64 // of a matching signature over 32 bytes, for estimates
}

// Verifiers are the known verifier contracts of QMS Testnet. Names as in the
// source on the public explorer, 23 December 2026.
var Verifiers = map[string]Verifier{
	"0xdc1ccdcebaff06356563a85489f329dda01be18c": {"MLDSA44Verifier", MLDSA44, "0x478f3c15d746f22026973b8815915f45df5a1d04af056e0638ec6422e1dbc68a", 1_226_000},
	"0x23b23b34babd152fb4af9e4e83ebd1bbc62b02e5": {"HashBasedValidator", WOTS, "", 0},
	"0x8a7f64a8f3a9d78b06f1359bf1bc43504ffb4ad9": {"HashBasedValidator", WOTS, "", 0},
	"0x454ad7dc725c645a6f1b78059b5335b6fe5c42ba": {"HashBasedValidator", WOTS, "", 0},
	"0x0ecfef1bafde2add35eb64a753daa78d1cfe73d7": {"HashBasedValidator", WOTS, "", 0},
	"0x0f7a6ffdcb91a37be61fe82a0915f9d9b066ebad": {"ECDSAValidator", "", "", 0},
	"0xef75c3e037d29a384b656fcd5558ee61379f2971": {"ECDSAValidator", "", "", 0},
	"0xfd75f719e7d8c7fc3acc4a54e6d9f10453dc89b2": {"ECDSAValidator", "", "", 0},
	"0x932dc77d98010cef34eaa1d3c2a222047e6a1e65": {"ECDSAValidator", "", "", 0},
	"0x40df7e23f0ff67f6819169c1e77e61bd4541e117": {},
	"0x5afec0756e47697c6eae592debf44c4e67b0fd0a": {},
	"0xf8a81767e52dfdbfa96f2e89628b6068a7996567": {},
}

var (
	verify            = selector("verify(address,bytes,bytes)")
	validateSignature = selector("validateSignature(address,bytes32,bytes)")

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
	if verifier == "" && hashes >= 67 && len(signature) == 2508 &&
		string(signature[4:8]) == "\x00\x00\x00\x03" && string(signature[2184:2188]) == "\x00\x00\x00\x06" {
		d := &dec{b: eth.Bytes(validation.Output)}
		if w := d.window(0); w.signer.Sign() == 0 && !d.bad && validation.Error == "" {
			scheme = LMS
		}
	}
	return verifier, scheme
}

// accepted reports whether a verifier found the signature to match. The
// validators answer with ERC-4337 validation data, where zero is a match.
func accepted(c *eth.Call, hash string) bool {
	if c.Error != "" {
		return false
	}
	switch callSelector(c) {
	case verify:
		return c.Output == oneWord
	case validateSignature:
		return c.Output == zeroWord && hash != "" && hashIn(c) == hash
	}
	return false
}
