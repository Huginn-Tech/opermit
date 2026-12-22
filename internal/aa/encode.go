package aa

import (
	"bytes"
	"math/big"

	"github.com/Huginn-Tech/cupel/internal/eth"
)

// The v0.7 EntryPoint passes the whole operation to an account whose
// callData starts with this selector.
var executeUserOp = eth.Bytes(selector("executeUserOp(" + op07 + ",bytes32)"))

// EncodeHandleOps returns the calldata of a v0.7 handleOps call.
func EncodeHandleOps(ops []Op, beneficiary string) string {
	b := append(word(big.NewInt(64)), make([]byte, 12)...)
	b = append(b, eth.Bytes(beneficiary)...)
	b = append(b, word(big.NewInt(int64(len(ops))))...)
	var tail []byte
	for _, o := range ops {
		b = append(b, word(big.NewInt(int64(32*len(ops)+len(tail))))...)
		tail = append(tail, o.encode()...)
	}
	return HandleOps07 + eth.Hex(append(b, tail...))[2:]
}

// encode returns the ABI encoding of the v0.7 packed operation.
func (o Op) encode() []byte {
	var tail []byte
	dynamic := func(b []byte) []byte {
		offset := word(big.NewInt(int64(9*32 + len(tail))))
		tail = append(tail, word(big.NewInt(int64(len(b))))...)
		tail = append(tail, b...)
		tail = append(tail, make([]byte, -len(b)&31)...)
		return offset
	}
	head := append(make([]byte, 12), eth.Bytes(o.Sender)...)
	head = append(head, word(o.Nonce)...)
	head = append(head, dynamic(o.InitCode)...)
	head = append(head, dynamic(o.CallData)...)
	head = append(head, pair(o.VerificationGasLimit, o.CallGasLimit)...)
	head = append(head, word(o.PreVerificationGas)...)
	head = append(head, pair(o.MaxPriorityFeePerGas, o.MaxFeePerGas)...)
	head = append(head, dynamic(o.PaymasterAndData)...)
	head = append(head, dynamic(o.Signature)...)
	return append(head, tail...)
}

// calldataTokens counts a zero byte as one token and any other as four
// (EIP-7623).
func calldataTokens(b []byte) uint64 {
	var tokens uint64
	for _, x := range b {
		if x == 0 {
			tokens++
		} else {
			tokens += 4
		}
	}
	return tokens
}

// MinPreVerificationGas is what a v0.7 operation must pay for the gas the
// EntryPoint cannot measure, by the formula of the reference bundler for one
// operation per bundle. validationGas is the gas its validation uses.
func (o Op) MinPreVerificationGas(validationGas uint64) uint64 {
	enc := o.encode()
	// The formula counts a 32-byte type hash, one byte of it zero, in front
	// of the operation.
	tokens := 31*4 + 1 + calldataTokens(enc)
	gas := 21000 + 9830 + 7260 + 4*tokens
	if bytes.HasPrefix(o.CallData, executeUserOp) {
		// 1610, and 8.2 for each word of the encoded operation.
		gas += 1610 + (82*uint64(32+len(enc)+31)+160)/320
	} else {
		// 9.5 for each word of callData.
		gas += (19*uint64((len(o.CallData)+31)/32) + 1) / 2
	}

	// EIP-7623: a transaction pays at least 10 gas per calldata token. The
	// operation pays its validation and a tenth of its execution limits anyway.
	_, postOp := o.PaymasterGas()
	paid := new(big.Int).Add(o.CallGasLimit, postOp)
	paid.Div(paid, big.NewInt(10))
	paid.Add(paid, new(big.Int).SetUint64(validationGas))
	if floor := 21000 + 10*tokens; paid.IsUint64() && floor > paid.Uint64() {
		gas = max(gas, floor-paid.Uint64())
	}
	return gas
}
