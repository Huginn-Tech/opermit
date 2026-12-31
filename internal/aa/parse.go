package aa

import (
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// ERC-7769 error codes.
const (
	InvalidFields         = -32602
	rejected              = -32500 // by the EntryPoint or the account
	rejectedByPaymaster   = -32501
	RoleConflict          = -32502 // a sender that is another operation's factory or paymaster
	outOfTimeRange        = -32503
	Throttled             = -32504 // banned, or at its limit
	unsupportedAggregator = -32506
	invalidSignature      = -32507
	PaymasterDepositLow   = -32508
	ExecutionReverted     = -32521 // estimation only
)

// Rejection is the JSON-RPC error a bundler answers with when it refuses an
// operation.
type Rejection struct {
	Code    int               `json:"code"`
	Message string            `json:"message"`
	Data    map[string]string `json:"data,omitempty"`
}

func (r *Rejection) Error() string { return r.Message }

// ParseOp reads a v0.7 user operation as eth_sendUserOperation receives it,
// the reverse of Op.Fields. Its errors are Rejections.
func ParseOp(raw json.RawMessage) (Op, error) { return parseOp(raw, &fields{}) }

// ParseOpToEstimate reads an operation as eth_estimateUserOperationGas
// receives it: the gas and fee fields may be missing, and are then zero.
func ParseOpToEstimate(raw json.RawMessage) (Op, error) {
	return parseOp(raw, &fields{noGas: true})
}

// ParseOpToSimulate reads one that may lack its signature as well.
func ParseOpToSimulate(raw json.RawMessage) (Op, error) {
	return parseOp(raw, &fields{noGas: true, noSignature: true})
}

func parseOp(raw json.RawMessage, f *fields) (Op, error) {
	if json.Unmarshal(raw, &f.m) != nil || f.m == nil {
		return Op{}, &Rejection{Code: InvalidFields, Message: "expected a user operation object"}
	}
	// Dropping one of these would change what the account signed.
	for _, old := range []struct{ name, instead string }{
		{"initCode", ": use factory and factoryData"},
		{"paymasterAndData", ": use paymaster, its gas limits and paymasterData"},
		{"eip7702Auth", ""},
	} {
		if f.has(old.name) {
			f.fail("field %s is not supported"+old.instead, old.name)
		}
	}
	op := Op{
		Sender:               eth.Hex(f.bytes("sender", isAddress)),
		Nonce:                f.num("nonce", 256),
		CallData:             f.bytes("callData", isBytes),
		CallGasLimit:         f.gas("callGasLimit"),
		VerificationGasLimit: f.gas("verificationGasLimit"),
		PreVerificationGas:   f.gas("preVerificationGas"),
		MaxFeePerGas:         f.gas("maxFeePerGas"),
		MaxPriorityFeePerGas: f.gas("maxPriorityFeePerGas"),
	}
	if !f.noSignature || f.has("signature") {
		op.Signature = f.bytes("signature", isBytes)
	}
	if f.with("factory", "factoryData") {
		op.InitCode = append(f.bytes("factory", isAddress), f.bytes("factoryData", isBytes)...)
	}
	if f.with("paymaster", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit", "paymasterData") {
		limits := pair(f.limit("paymasterVerificationGasLimit"), f.limit("paymasterPostOpGasLimit"))
		op.PaymasterAndData = append(f.bytes("paymaster", isAddress), limits...)
		if f.has("paymasterData") {
			op.PaymasterAndData = append(op.PaymasterAndData, f.bytes("paymasterData", isBytes)...)
		}
	}
	if !f.noGas && op.MaxPriorityFeePerGas.Cmp(op.MaxFeePerGas) > 0 {
		f.fail("%s is higher than maxFeePerGas", "maxPriorityFeePerGas")
	}
	if f.err != nil {
		return Op{}, f.err
	}
	return op, nil
}

var (
	isAddress = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)
	isBytes   = regexp.MustCompile(`^0x([0-9a-fA-F]{2})*$`)
	isNumber  = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	isEmpty   = regexp.MustCompile(`^"0x0*"$`) // as it stands in the JSON

	expected = map[*regexp.Regexp]string{
		isAddress: "expected an address",
		isBytes:   `expected bytes in hex, "0x" for none`,
		isNumber:  "expected a number in hex, as a string",
	}
)

// fields reads the members of an operation. The first bad one sets err and
// reads return empty values, so callers read straight through and check err
// once.
type fields struct {
	m           map[string]json.RawMessage
	noGas       bool // gas and fee fields may be missing
	noSignature bool // the signature may be missing
	err         error
}

// fail refuses the operation for one of its fields, which the format has a
// place for.
func (f *fields) fail(format, field string) {
	if f.err == nil {
		f.err = &Rejection{Code: InvalidFields, Message: fmt.Sprintf(format, field), Data: map[string]string{"field": field}}
	}
}

// has treats null as missing.
func (f *fields) has(name string) bool {
	v := f.m[name]
	return len(v) > 0 && string(v) != "null"
}

// with reports whether the operation has the named address. Clients also write
// a missing one as "0x". The others may not say anything without it.
func (f *fields) with(name string, others ...string) bool {
	if f.has(name) && string(f.m[name]) != `"0x"` {
		return true
	}
	for _, o := range others {
		if f.has(o) && !isEmpty.Match(f.m[o]) {
			f.fail("field %s without "+name, o)
		}
	}
	return false
}

func (f *fields) hex(name string, form *regexp.Regexp) string {
	if !f.has(name) {
		f.fail("missing field %s", name)
		return ""
	}
	var s string
	if json.Unmarshal(f.m[name], &s) != nil || !form.MatchString(s) {
		f.fail("invalid field %s: "+expected[form], name)
		return ""
	}
	return s
}

func (f *fields) bytes(name string, form *regexp.Regexp) []byte {
	return eth.Bytes(f.hex(name, form))
}

// gas reads a gas or fee field. The EntryPoint takes up to 120 bits.
func (f *fields) gas(name string) *big.Int {
	if f.noGas && !f.has(name) {
		return new(big.Int)
	}
	return f.num(name, 120)
}

// limit reads a gas limit of the paymaster. Clients leave out one of 0.
func (f *fields) limit(name string) *big.Int {
	if !f.has(name) {
		return new(big.Int)
	}
	return f.gas(name)
}

func (f *fields) num(name string, bits int) *big.Int {
	n, ok := new(big.Int).SetString(strings.TrimPrefix(f.hex(name, isNumber), "0x"), 16)
	if !ok {
		return new(big.Int)
	}
	if n.BitLen() > bits {
		f.fail("field %s is too large", name)
		return new(big.Int)
	}
	return n
}
