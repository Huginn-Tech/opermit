// Package aa decodes ERC-4337 EntryPoint calls, events and errors.
package aa

import (
	"errors"
	"math/big"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

const (
	op07 = "(address,uint256,bytes,bytes,bytes32,uint256,bytes32,bytes,bytes)"
	op06 = "(address,uint256,bytes,bytes,uint256,uint256,uint256,uint256,uint256,bytes,bytes)"
)

var (
	HandleOps07 = Selector("handleOps(" + op07 + "[],address)")
	HandleOps06 = Selector("handleOps(" + op06 + "[],address)")
)

var ErrNotHandleOps = errors.New("not a handleOps call")

// Op is a user operation with the v0.7 packed fields split out, so both
// EntryPoint versions share one shape.
type Op struct {
	Sender               string
	Nonce                *big.Int
	InitCode             []byte
	CallData             []byte
	CallGasLimit         *big.Int
	VerificationGasLimit *big.Int
	PreVerificationGas   *big.Int
	MaxFeePerGas         *big.Int
	MaxPriorityFeePerGas *big.Int
	PaymasterAndData     []byte
	Signature            []byte
}

type Bundle struct {
	Version     string // "0.6" or "0.7"
	Beneficiary string
	Ops         []Op
}

func DecodeHandleOps(input string) (*Bundle, error) {
	if len(input) < 10 {
		return nil, ErrNotHandleOps
	}
	b := &Bundle{}
	switch input[:10] {
	case HandleOps07:
		b.Version = "0.7"
	case HandleOps06:
		b.Version = "0.6"
	default:
		return nil, ErrNotHandleOps
	}
	d := &dec{b: eth.Bytes(input[10:])}
	arr := d.num(0)
	b.Beneficiary = d.addr(32)
	n := d.num(arr)
	if d.bad || n > len(d.b)/32 {
		return nil, errors.New("malformed handleOps input")
	}
	// Each operation must have its own bytes, so the input bounds how many
	// operations and how much data one call can carry.
	head, end, size := 352, 0, 0
	if b.Version == "0.7" {
		head = 288
	}
	for i := 0; i < n; i++ {
		at := arr + 32 + d.num(arr+32+32*i)
		if at < end {
			return nil, errors.New("malformed handleOps input")
		}
		end = at + head
		op := Op{
			Sender:   d.addr(at),
			Nonce:    d.big(at + 32),
			InitCode: d.bytes(at + d.num(at+64)),
			CallData: d.bytes(at + d.num(at+96)),
		}
		if b.Version == "0.7" {
			limits, fees := d.word(at+128), d.word(at+192)
			op.VerificationGasLimit = new(big.Int).SetBytes(limits[:16])
			op.CallGasLimit = new(big.Int).SetBytes(limits[16:])
			op.PreVerificationGas = d.big(at + 160)
			op.MaxPriorityFeePerGas = new(big.Int).SetBytes(fees[:16])
			op.MaxFeePerGas = new(big.Int).SetBytes(fees[16:])
			op.PaymasterAndData = d.bytes(at + d.num(at+224))
			op.Signature = d.bytes(at + d.num(at+256))
		} else {
			op.CallGasLimit = d.big(at + 128)
			op.VerificationGasLimit = d.big(at + 160)
			op.PreVerificationGas = d.big(at + 192)
			op.MaxFeePerGas = d.big(at + 224)
			op.MaxPriorityFeePerGas = d.big(at + 256)
			op.PaymasterAndData = d.bytes(at + d.num(at+288))
			op.Signature = d.bytes(at + d.num(at+320))
		}
		size += len(op.InitCode) + len(op.CallData) + len(op.PaymasterAndData) + len(op.Signature)
		b.Ops = append(b.Ops, op)
	}
	if d.bad || size > len(d.b) {
		return nil, errors.New("malformed handleOps input")
	}
	return b, nil
}

// Hash is the operation's hash as the standard EntryPoints compute it.
func (o Op) Hash(version, entryPoint string, chain *big.Int) string {
	b := append(make([]byte, 12), eth.Bytes(o.Sender)...)
	b = append(b, word(o.Nonce)...)
	b = append(b, eth.Keccak(o.InitCode)...)
	b = append(b, eth.Keccak(o.CallData)...)
	if version == "0.7" {
		b = append(b, pair(o.VerificationGasLimit, o.CallGasLimit)...)
		b = append(b, word(o.PreVerificationGas)...)
		b = append(b, pair(o.MaxPriorityFeePerGas, o.MaxFeePerGas)...)
	} else {
		for _, n := range []*big.Int{o.CallGasLimit, o.VerificationGasLimit, o.PreVerificationGas, o.MaxFeePerGas, o.MaxPriorityFeePerGas} {
			b = append(b, word(n)...)
		}
	}
	b = append(b, eth.Keccak(o.PaymasterAndData)...)
	b = append(eth.Keccak(b), make([]byte, 12)...)
	b = append(b, eth.Bytes(entryPoint)...)
	return eth.Hex(eth.Keccak(append(b, word(chain)...)))
}

func (o Op) Paymaster() string { return leadingAddress(o.PaymasterAndData) }
func (o Op) Factory() string   { return leadingAddress(o.InitCode) }

func leadingAddress(b []byte) string {
	if len(b) < 20 {
		return ""
	}
	return eth.Hex(b[:20])
}

// PaymasterGas returns the gas limits a v0.7 operation gives its paymaster,
// or zeros when it has none.
func (o Op) PaymasterGas() (verification, postOp *big.Int) {
	p := o.PaymasterAndData
	if len(p) < 52 {
		return new(big.Int), new(big.Int)
	}
	return new(big.Int).SetBytes(p[20:36]), new(big.Int).SetBytes(p[36:52])
}

// Fields returns the operation as bundler RPC methods present it.
func (o Op) Fields(version string) map[string]any {
	q := func(n *big.Int) string { return "0x" + n.Text(16) }
	m := map[string]any{
		"sender":               o.Sender,
		"nonce":                q(o.Nonce),
		"callData":             eth.Hex(o.CallData),
		"callGasLimit":         q(o.CallGasLimit),
		"verificationGasLimit": q(o.VerificationGasLimit),
		"preVerificationGas":   q(o.PreVerificationGas),
		"maxFeePerGas":         q(o.MaxFeePerGas),
		"maxPriorityFeePerGas": q(o.MaxPriorityFeePerGas),
		"signature":            eth.Hex(o.Signature),
	}
	if version == "0.6" {
		m["initCode"] = eth.Hex(o.InitCode)
		m["paymasterAndData"] = eth.Hex(o.PaymasterAndData)
		return m
	}
	// A field too short to split stays packed, so that the fields still give
	// the operation's hash.
	if f := o.InitCode; len(f) >= 20 {
		m["factory"] = eth.Hex(f[:20])
		m["factoryData"] = eth.Hex(f[20:])
	} else if len(f) > 0 {
		m["initCode"] = eth.Hex(f)
	}
	if p := o.PaymasterAndData; len(p) >= 52 {
		verification, postOp := o.PaymasterGas()
		m["paymaster"] = eth.Hex(p[:20])
		m["paymasterVerificationGasLimit"] = q(verification)
		m["paymasterPostOpGasLimit"] = q(postOp)
		m["paymasterData"] = eth.Hex(p[52:])
	} else if len(p) > 0 {
		m["paymasterAndData"] = eth.Hex(p)
	}
	return m
}
