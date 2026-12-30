package aa

import (
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

func TestInnerCalls(t *testing.T) {
	transfer := "0xa9059cbb" + strings.Repeat("0", 56)
	pay := func(to string, wei string) InnerCall { return InnerCall{to, wei, []byte{}} }
	mode := strings.Repeat("0", 64)
	for name, c := range map[string]struct {
		data []byte
		want []InnerCall
	}{
		"none":             {nil, nil},
		"account function": {calldata("0x755563ad", alice), nil},
		"send":             {calldata(execute, bob, 5, 96, 0), []InnerCall{pay(bob, "5")}},
		"call":             {calldata(execute, bob, 0, 96, 32, transfer), []InnerCall{{bob, "0", eth.Bytes(transfer)}}},
		"single mode":      {calldata(executeMode, "0x"+mode, 64, 52, bob+eth.Hex(word(big.NewInt(7)))[2:]), []InnerCall{pay(bob, "7")}},
		"batch": {calldata(executeBatch, 96, 192, 288, 2, alice, bob, 2, 1, 2, 2, 64, 96, 0, 32, transfer),
			[]InnerCall{pay(alice, "1"), {bob, "2", eth.Bytes(transfer)}}},
		"batch without values": {calldata(executeBatch, 96, 160, 192, 1, alice, 0, 1, 32, 0), []InnerCall{pay(alice, "0")}},
		"calls": {calldata(executeCalls, 32, 2, 64, 192, alice, 1, 96, 0, bob, 2, 96, 32, transfer),
			[]InnerCall{pay(alice, "1"), {bob, "2", eth.Bytes(transfer)}}},
		"batch with bad data": {calldata(executeBatch, 96, 160, 192, 1, alice, 0, 1, 4096, 0), nil},
	} {
		if got := InnerCalls(c.data, 10); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
	batch := calldata(executeBatch, 96, 192, 288, 2, alice, bob, 2, 1, 2, 2, 64, 96, 0, 0)
	if got := InnerCalls(batch, 1); len(got) != 1 || got[0].To != alice {
		t.Errorf("limit: got %+v", got)
	}
}

func TestArguments(t *testing.T) {
	path := func(n int) []byte {
		words := []any{5, 128, alice, 99, n}
		for range n {
			words = append(words, bob)
		}
		return calldata(Selector("swapExactETHForTokens(uint256,address[],address,uint256)"), words...)
	}
	for name, c := range map[string]struct {
		data []byte
		want []Argument
	}{
		"no data":          {nil, nil},
		"unknown function": {calldata("0x12345678", 1), nil},
		"no arguments":     {calldata(Selector("deposit()")), nil},
		"other kinds":      {calldata(Selector("setValidator(address,bytes)"), alice, 64, 0), nil},
		"too short":        {calldata("0xa9059cbb", alice), nil},
		"list too long":    {calldata(Selector("swapExactETHForTokens(uint256,address[],address,uint256)"), 5, 128, alice, 99, 9000), nil},
		"transfer":         {calldata("0xa9059cbb", alice, 5), []Argument{{Type: "address", Name: "to", Values: []string{alice}}, {Type: "uint256", Name: "value", Values: []string{"5"}}}},
		"no names":         {calldata(Selector("set(uint256)"), 5), []Argument{{Type: "uint256", Values: []string{"5"}}}},
		"list": {path(2), []Argument{{Type: "uint256", Name: "amountOutMin", Values: []string{"5"}}, {Type: "address[]", Name: "path", Values: []string{bob, bob}},
			{Type: "address", Name: "to", Values: []string{alice}}, {Type: "uint256", Name: "deadline", Values: []string{"99"}}}},
	} {
		if got := Arguments(c.data); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
	if a := Arguments(path(maxTargets + 3)); len(a[1].Values) != maxTargets || a[1].More != 3 {
		t.Errorf("long list: %d values and %d more", len(a[1].Values), a[1].More)
	}
}
