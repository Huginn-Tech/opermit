package eth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/big"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

// Fees is what a transaction pays for a unit of gas, in wei.
type Fees struct {
	Max uint64 // maxFeePerGas
	Tip uint64 // maxPriorityFeePerGas
}

// Within reports whether neither fee is above the limit's.
func (f Fees) Within(limit Fees) bool { return f.Max <= limit.Max && f.Tip <= limit.Tip }

// UnsignedTx is an EIP-1559 transaction that carries no value and no access list.
type UnsignedTx struct {
	ChainID uint64
	Nonce   uint64
	Fees
	Gas   uint64
	To    string
	Input []byte
}

// Sign returns the transaction as eth_sendRawTransaction takes it, and its
// hash. The same transaction and key always give the same bytes.
func (t UnsignedTx) Sign(key *secp256k1.PrivateKey) (raw []byte, hash string) {
	// 27 + the parity of y, then r and s.
	sig := ecdsa.SignCompact(key, Keccak(t.encode()), false)
	raw = t.signed(sig[0]-27, sig[1:33], sig[33:])
	return raw, Hex(Keccak(raw))
}

func (t UnsignedTx) signed(parity byte, r, s []byte) []byte {
	return t.encode(rlpUint(uint64(parity)), rlpBytes(bytes.TrimLeft(r, "\x00")), rlpBytes(bytes.TrimLeft(s, "\x00")))
}

// encode returns the bytes that are signed or, given the encoded signature,
// the signed transaction.
func (t UnsignedTx) encode(signature ...[]byte) []byte {
	fields := [][]byte{
		rlpUint(t.ChainID), rlpUint(t.Nonce), rlpUint(t.Tip), rlpUint(t.Max), rlpUint(t.Gas),
		rlpBytes(Bytes(t.To)), rlpUint(0), rlpBytes(t.Input), rlpList(),
	}
	return append([]byte{2}, rlpList(append(fields, signature...)...)...)
}

func rlpBytes(b []byte) []byte {
	if len(b) == 1 && b[0] < 0x80 {
		return b
	}
	return append(rlpHead(0x80, len(b)), b...)
}

func rlpUint(n uint64) []byte { return rlpBytes(new(big.Int).SetUint64(n).Bytes()) }

func rlpList(items ...[]byte) []byte {
	body := bytes.Join(items, nil)
	return append(rlpHead(0xc0, len(body)), body...)
}

func rlpHead(kind byte, n int) []byte {
	if n < 56 {
		return []byte{kind + byte(n)}
	}
	size := big.NewInt(int64(n)).Bytes()
	return append([]byte{kind + 55 + byte(len(size))}, size...)
}

// Address returns the account a public key controls.
func Address(key *secp256k1.PublicKey) string {
	return Hex(Keccak(key.SerializeUncompressed()[1:])[12:])
}

// Keccak is the hash the chain uses for code, addresses and transactions.
func Keccak(parts ...[]byte) []byte {
	h := sha3.NewLegacyKeccak256()
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// Nonce returns how many transactions an account has sent as of a block tag.
func (c *Client) Nonce(ctx context.Context, address, block string) (uint64, error) {
	var n Uint
	err := c.Call(ctx, &n, "eth_getTransactionCount", address, block)
	return uint64(n), err
}

// Quote is the network's price at a block.
type Quote struct {
	Block uint64
	Time  uint64 // of the block
	Base  uint64 // the base fee, which a transaction pays on top of its tip
	Fees
}

// Quote takes 90% of the tip the node suggests, since wallets that ask it at
// another moment than we do end up a few wei below, and leaves room for the
// base fee to grow by a quarter, which takes at least two blocks.
func (c *Client) Quote(ctx context.Context) (*Quote, error) { return c.QuoteAt(ctx, "latest") }

// ErrNoBlock is a block that is not on the chain.
var ErrNoBlock = errors.New("no such block")

// QuoteAt is Quote with the base fee of another block. A node suggests a tip
// for the latest only.
func (c *Client) QuoteAt(ctx context.Context, block string) (*Quote, error) {
	res, err := c.Batch(ctx, []Request{
		{"eth_getBlockByNumber", []any{block, false}},
		{"eth_maxPriorityFeePerGas", nil},
	})
	if err != nil {
		return nil, err
	}
	if string(res[0]) == "null" {
		return nil, ErrNoBlock
	}
	var head struct {
		Number  Uint `json:"number"`
		Time    Uint `json:"timestamp"`
		BaseFee Uint `json:"baseFeePerGas"`
	}
	if err := json.Unmarshal(res[0], &head); err != nil {
		return nil, err
	}
	var tip Uint
	if err := json.Unmarshal(res[1], &tip); err != nil {
		return nil, err
	}
	base, asked := uint64(head.BaseFee), (uint64(tip)*9+9)/10
	return &Quote{uint64(head.Number), uint64(head.Time), base, Fees{Max: base + (base+3)/4 + asked, Tip: asked}}, nil
}

// SendRaw broadcasts a signed transaction.
func (c *Client) SendRaw(ctx context.Context, raw []byte) error {
	var hash string
	return c.Call(ctx, &hash, "eth_sendRawTransaction", Hex(raw))
}

// Receipt returns nil for a transaction that is not in a block.
func (c *Client) Receipt(ctx context.Context, hash string) (*Receipt, error) {
	var rc *Receipt
	err := c.Call(ctx, &rc, "eth_getTransactionReceipt", hash)
	return rc, err
}
