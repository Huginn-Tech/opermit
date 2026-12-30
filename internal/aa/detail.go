package aa

import (
	"slices"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// InnerCall is one of the calls an operation asks its account to make.
type InnerCall struct {
	To    string
	Value string // wei
	Data  []byte
}

// Selector is the function called, or "" when the call has no data for one.
func (c InnerCall) Selector() string {
	if len(c.Data) < 4 {
		return ""
	}
	return eth.Hex(c.Data[:4])
}

// InnerCalls lists the first calls of an operation, at most limit. It is empty
// when DecodeCall finds none.
func InnerCalls(callData []byte, limit int) []InnerCall {
	if c := DecodeCall(callData); c.Kind == "own" || c.Kind == "none" {
		return nil
	}
	n, call := calls(callData)
	list := make([]InnerCall, min(n, limit))
	for i := range list {
		to, value, data, _ := call(i)
		list[i] = InnerCall{to, value.String(), data}
	}
	return list
}

// Argument is one argument of a function call.
type Argument struct {
	Type   string
	Name   string   // of the parameter, or empty
	Values []string // more than one only for a list
	More   int      // values of a long list that were left out
}

// Arguments reads the arguments of a known function: numbers in decimal,
// addresses and fixed bytes in hex. It returns nil for an unknown function, for
// one with an argument of another kind, and for data that does not fit.
func Arguments(call []byte) []Argument {
	if len(call) < 4 {
		return nil
	}
	_, types, _ := strings.Cut(strings.TrimSuffix(parameters[eth.Hex(call[:4])], ")"), "(")
	if types == "" {
		return nil
	}
	d := &dec{b: call[4:]}
	var args []Argument
	for i, t := range strings.Split(types, ",") {
		t, name, _ := strings.Cut(t, " ")
		a := Argument{Type: t, Name: name}
		switch at := 32 * i; {
		case t == "address":
			a.Values = []string{d.target(at)}
		case t == "address[]":
			list := d.num(at)
			n := d.num(list)
			if d.bad || n > len(d.b)/32 {
				return nil
			}
			for j := range min(n, maxTargets) {
				a.Values = append(a.Values, d.target(list+32+32*j))
			}
			a.More = n - len(a.Values)
		case slices.Contains([]string{"uint256", "uint192", "uint128", "uint48", "uint32"}, t):
			a.Values = []string{d.big(at).String()}
		case t == "bytes32":
			a.Values = []string{eth.Hex(d.word(at))}
		case t == "bytes16":
			a.Values = []string{eth.Hex(d.word(at)[:16])}
		default:
			return nil
		}
		args = append(args, a)
	}
	if d.bad {
		return nil
	}
	return args
}
