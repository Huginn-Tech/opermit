package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// What the developer page checks of an account: whether it can use this
// bundler. The web process asks, as it has no connection to the node.

// Answers of an account to a signature that does not match.
const (
	SignatureRejected = "rejected" // validateUserOp returned 1, as the standard wants it
	SignatureReverted = "reverted"
	SignatureAccepted = "accepted"
)

// Contract is what an account's contract answers.
type Contract struct {
	EntryPoint string `json:"entryPoint"` // of entryPoint(), or empty
	Key        string `json:"key"`        // contract that holds its ML-DSA-44 key, or empty
	Validates  bool   `json:"validates"`  // whether validateUserOp answers, which it does not in a factory or a paymaster
	Mismatch   string `json:"mismatch"`   // one of the answers above, or empty when it was not tried
	Size       int    `json:"size"`       // bytes of the signature tried, or 0 when its form is not known
}

// KeyCheck says whether a public key signs for an account.
type KeyCheck struct {
	Signs  bool   `json:"signs"`
	Reason string `json:"reason,omitempty"` // why not
}

const (
	checkTime = 5 * time.Second
	viewGas   = 1_000_000 // for a function that only reads, as the contract is anybody's
)

// placeholders have the form of a signature, so that a verifier does all of its
// work before it refuses them. By their size.
var placeholders = map[int][]byte{
	// ECDSA: a point of the curve, so that an address is recovered.
	65: eth.Bytes("0x" + strings.Repeat("f", 31) + strings.Repeat("0", 33) + "7" + strings.Repeat("a", 63) + "1c"),

	len(account.PlaceholderFor(false)): account.PlaceholderFor(false),
	len(account.PlaceholderFor(true)):  account.PlaceholderFor(true),

	// LMS: leaf 0, then the type codes of RFC 8554 for LMOTS_SHA256_N32_W4 and
	// LMS_SHA256_M32_H10 before the one-time signature and the path.
	2508: slices.Concat([]byte{0, 0, 0, 0, 0, 0, 0, 3}, bytes.Repeat([]byte{0x55}, 32+67*32), []byte{0, 0, 0, 6}, bytes.Repeat([]byte{0x55}, 10*32)),
}

// Placeholder returns a signature of a size to estimate gas with, or nil.
func Placeholder(size int) []byte { return placeholders[size] }

// contract answers POST /contract/{address}, whose body is the last operation
// of the account if that was for our EntryPoint, or nothing.
func (b *Bundler) contract(w http.ResponseWriter, r *http.Request) {
	address := r.PathValue("address")
	last, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if !isAddress.MatchString(address) || err != nil {
		http.Error(w, "not an address and an operation", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), checkTime)
	defer cancel()
	c, err := readContract(ctx, b.node, address, last)
	reply(w, c, err)
}

// readContract tries a wrong signature: the one of the last operation, with
// the hash of another. So it has the form that the account expects, whatever
// the scheme. An account without operations gets a placeholder for its key, or
// the one of ECDSA when that is not known.
func readContract(ctx context.Context, node *eth.Client, address string, last []byte) (*Contract, error) {
	// view returns the data of a revert too.
	view := func(from, to, input string) (out []byte, reverted bool, err error) {
		tx := map[string]string{"to": to, "input": input, "gas": hexGas(viewGas)}
		if from != "" {
			tx["from"], tx["gas"] = from, hexGas(MaxValidationGas)
		}
		var s string
		var refused *eth.Error
		if err := node.Call(ctx, &s, "eth_call", tx, "latest"); errors.As(err, &refused) {
			json.Unmarshal(refused.Data, &s)
			return eth.Bytes(s), true, nil
		} else if err != nil {
			return nil, false, err
		}
		return eth.Bytes(s), false, nil
	}
	c := &Contract{}
	out, reverted, err := view("", address, aa.Selector("entryPoint()"))
	if err != nil {
		return nil, err
	}
	if !reverted && len(out) == 32 && !bytes.ContainsFunc(out[:12], func(r rune) bool { return r != 0 }) {
		c.EntryPoint = eth.Hex(out[12:])
	}
	if out, reverted, err = view("", address, aa.Selector("signer()")); err != nil {
		return nil, err
	}
	if !reverted && len(out) == 4*32 && aa.ReadsKey(eth.Hex(out[12:32])) { // see account.Signer
		c.Key = eth.Hex(out[44:64])
	}
	if c.EntryPoint != EntryPoint && c.EntryPoint != "" { // some accounts have none
		return c, nil
	}
	op, err := aa.ParseOpToSimulate(last)
	if err != nil || op.Sender != address {
		signature := Placeholder(65)
		if c.Key != "" {
			signature = account.PlaceholderFor(new(big.Int).SetBytes(out[96:]).Sign() != 0)
			c.Size = len(signature)
		}
		op = aa.Op{Sender: address, Nonce: new(big.Int), Signature: signature}.WithGas(aa.Gas{})
		op.MaxFeePerGas, op.MaxPriorityFeePerGas = new(big.Int), new(big.Int)
	} else {
		c.Size = len(op.Signature)
	}
	input := op.EncodeValidate(eth.Hex(eth.Keccak([]byte(address)))) // any hash: nobody has signed it
	if out, reverted, err = view(EntryPoint, address, input); err != nil {
		return nil, err
	}
	// A contract without the function reverts and says nothing. An account that
	// does so because of the signature still refuses a stranger in words.
	if c.Validates = len(out) > 0; !c.Validates {
		said, _, err := view("", address, input)
		if err != nil {
			return nil, err
		}
		c.Validates = len(said) > 0
	}
	switch {
	case reverted && c.Size == 0: // it may be the form of the signature
	case reverted || len(out) < 32:
		c.Mismatch = SignatureReverted
	case new(big.Int).SetBytes(out[12:32]).Cmp(big.NewInt(1)) == 0: // the aggregator field of the validation data
		c.Mismatch = SignatureRejected
	default:
		c.Mismatch = SignatureAccepted
	}
	return c, nil
}

// compareKey answers POST /contract/{address}/key, whose body is the public key.
func (b *Bundler) compareKey(w http.ResponseWriter, r *http.Request) {
	address := r.PathValue("address")
	key, err := io.ReadAll(http.MaxBytesReader(w, r.Body, account.PublicKeySize))
	if !isAddress.MatchString(address) || err != nil || len(key) != account.PublicKeySize {
		http.Error(w, "not an address and a public key", http.StatusBadRequest)
		return
	}
	if _, err := account.Expand(key); err != nil {
		reply(w, &KeyCheck{Reason: err.Error()}, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), checkTime)
	defer cancel()
	_, err = account.NewClient(b.node.URL, "").Check(ctx, address, key)
	switch {
	case err == nil:
		reply(w, &KeyCheck{Signs: true}, nil)
	case errors.Is(err, account.ErrOtherKey):
		reply(w, &KeyCheck{Reason: "another key signs for this account"}, nil)
	case errors.Is(err, account.ErrNoAccount):
		reply(w, &KeyCheck{Reason: "this is not an ML-DSA-44 account"}, nil)
	default:
		slog.Warn("key check", "err", err)
		http.Error(w, "the node did not answer", http.StatusBadGateway)
	}
}
