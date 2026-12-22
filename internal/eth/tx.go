package eth

import (
	"bytes"
	"context"
	"encoding/json"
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
	sig := ecdsa.SignCompact(key, keccak(t.encode()), false)
	raw = t.signed(sig[0]-27, sig[1:33], sig[33:])
	return raw, Hex(keccak(raw))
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
	return Hex(keccak(key.SerializeUncompressed()[1:])[12:])
}

func keccak(b []byte) []byte {
	h := sha3.NewLegacyKeccak256()
	h.Write(b)
	return h.Sum(nil)
}

// Nonce returns how many transactions an account has sent as of a block tag.
func (c *Client) Nonce(ctx context.Context, address, block string) (uint64, error) {
	var n Uint
	err := c.Call(ctx, &n, "eth_getTransactionCount", address, block)
	return uint64(n), err
}

// Quote is the network's price at its latest block.
type Quote struct {
	Block uint64
	Base  uint64 // the base fee, which a transaction pays on top of its tip
	Fees
}

// Quote asks for the node's suggested tip and leaves room for the base fee to
// grow by a quarter, which takes at least two blocks.
func (c *Client) Quote(ctx context.Context) (*Quote, error) {
	res, err := c.Batch(ctx, []Request{
		{"eth_getBlockByNumber", []any{"latest", false}},
		{"eth_maxPriorityFeePerGas", nil},
	})
	if err != nil {
		return nil, err
	}
	var head struct {
		Number  Uint `json:"number"`
		BaseFee Uint `json:"baseFeePerGas"`
	}
	if err := json.Unmarshal(res[0], &head); err != nil {
		return nil, err
	}
	var tip Uint
	if err := json.Unmarshal(res[1], &tip); err != nil {
		return nil, err
	}
	base := uint64(head.BaseFee)
	return &Quote{uint64(head.Number), base, Fees{Max: base + (base+3)/4 + uint64(tip), Tip: uint64(tip)}}, nil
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
