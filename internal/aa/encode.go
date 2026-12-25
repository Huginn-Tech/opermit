package aa

import (
	"bytes"
	"math/big"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// The v0.7 EntryPoint passes the whole operation to an account whose
// callData starts with this selector.
var executeUserOp = eth.Bytes(Selector("executeUserOp(" + op07 + ",bytes32)"))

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

// EncodeValidate returns the calldata of a v0.7 validateUserOp call.
func (o Op) EncodeValidate(hash string) string {
	b := append(word(big.NewInt(96)), eth.Bytes(hash)...)
	b = append(b, word(new(big.Int))...) // missingAccountFunds
	return Selector("validateUserOp("+op07+",bytes32,uint256)") + eth.Hex(append(b, o.encode()...))[2:]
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

// unmeasured is the gas of a bundle with one operation that is in no gas limit
// and does not depend on its size: 18,880, and 342 for each time limit, the
// account's and the paymaster's. Like the figures below it was measured on the
// code of the EntryPoint.
const unmeasured = 19_700

// MinPreVerificationGas is what a v0.7 operation must pay for the gas the
// EntryPoint does not measure, in a bundle of its own. In a shared one it needs
// less. validationGas is the gas its validation uses, context the size of what
// the paymaster returns for postOp.
func (o Op) MinPreVerificationGas(validationGas uint64, context int) uint64 {
	tokens := calldataTokens(eth.Bytes(EncodeHandleOps([]Op{o}, "0x"+strings.Repeat("f", 40))))
	gas := 21000 + 4*tokens + unmeasured

	// The EntryPoint copies what it hands to innerHandleOp, before it starts to
	// measure: callData in one piece, but word by word a context and an
	// operation that goes to the account as a whole.
	words := func(bytes int) uint64 { return uint64(bytes+31) / 32 }
	n, loop := words(len(o.CallData)), words(context)
	if bytes.HasPrefix(o.CallData, executeUserOp) {
		n, loop = 0, loop+words(len(o.encode()))
		gas += 1_800
	}
	gas += (19*n+1)/2 + n*n/512 + 80*loop + loop*loop/100 + n*loop/50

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
