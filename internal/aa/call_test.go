package aa

import (
	"math/big"
	"reflect"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

const (
	alice = "0x5b9bf79e966df938255ccc263a89dd9b65d37a99"
	bob   = "0xc908697289a24716d186a418a76394f137688bbb"
)

// calldata joins a selector with words, given as numbers, addresses or raw hex.
func calldata(selector string, words ...any) []byte {
	b := eth.Bytes(selector)
	for _, w := range words {
		switch w := w.(type) {
		case int:
			b = append(b, word(big.NewInt(int64(w)))...)
		case string:
			raw := eth.Bytes(w)
			if len(raw) == 20 {
				raw = append(make([]byte, 12), raw...)
			}
			b = append(b, raw...)
		}
	}
	return b
}

func TestDecodeCall(t *testing.T) {
	transfer := "0xa9059cbb" + strings.Repeat("0", 56)
	packed := func(rest string) string { return bob + eth.Hex(word(big.NewInt(7)))[2:] + rest }
	single, batchMode := strings.Repeat("0", 64), "01"+strings.Repeat("0", 62)
	dirty := "0x" + strings.Repeat("0", 22) + "01" + bob[2:]
	huge := "0x" + strings.Repeat("0", 56) + "ffffffff"
	most := "0x" + strings.Repeat("f", 64)
	approval := approve + strings.Repeat("0", 56)
	batchOf := func(first, second string) []byte {
		words := []any{32, 2, 64, 224, bob, 0, 96, 32, first, alice, 0, 96, len(second) / 64 * 32}
		if second != "" {
			words = append(words, second)
		}
		return calldata(executeCalls, words...)
	}
	own := func(selector string) *Call { return &Call{Kind: "own", Selector: selector} }

	for name, c := range map[string]struct {
		data []byte
		want *Call
	}{
		"empty":            {nil, &Call{Kind: "none"}},
		"too short":        {[]byte{1, 2, 3}, &Call{Kind: "none"}},
		"account function": {calldata("0x755563ad", alice), own("0x755563ad")},
		"send":             {calldata(execute, bob, 5, 96, 0), &Call{Kind: "send", To: []string{bob}, Value: "5"}},
		"empty call":       {calldata(execute, bob, 0, 96, 0), &Call{Kind: "send", To: []string{bob}, Value: "0"}},
		"call":             {calldata(execute, bob, 0, 96, 32, transfer), &Call{Kind: "call", To: []string{bob}, Value: "0", Selector: "0xa9059cbb"}},
		"data elsewhere":   {calldata(execute, bob, 0, 128, 0, 32, transfer), &Call{Kind: "call", To: []string{bob}, Value: "0", Selector: "0xa9059cbb"}},
		"no arguments":     {calldata(execute), own(execute)},
		"dirty address":    {calldata(execute, dirty, 0, 96, 0), own(execute)},
		"offset too far":   {calldata(execute, bob, 0, huge, 0), own(execute)},
		"offset over 2^32": {calldata(execute, bob, 0, most, 0), own(execute)},
		"length too long":  {calldata(execute, bob, 0, 96, huge), own(execute)},

		"mode single":     {calldata(executeMode, single, 64, 56, packed("a9059cbb")), &Call{Kind: "call", To: []string{bob}, Value: "7", Selector: "0xa9059cbb"}},
		"mode send":       {calldata(executeMode, single, 64, 52, packed("")), &Call{Kind: "send", To: []string{bob}, Value: "7"}},
		"mode batch":      {calldata(executeMode, batchMode, 64, 52, packed("")), own(executeMode)},
		"mode cut":        {calldata(executeMode, single, 64, 51, packed("")), own(executeMode)},
		"mode too long":   {calldata(executeMode, single, 64, 99, packed("")), own(executeMode)},
		"mode no payload": {calldata(executeMode), own(executeMode)},

		"batch":           {calldata(executeBatch, 96, 192, 288, 2, bob, alice, 2, 3, 4, 2, 64, 96, 0, 0), &Call{Kind: "batch", To: []string{bob, alice}, Value: "7", Count: 2}},
		"same target":     {calldata(executeBatch, 96, 192, 288, 2, bob, bob, 2, 3, 4, 2, 64, 64, 0), &Call{Kind: "batch", To: []string{bob}, Value: "7", Count: 2}},
		"no values":       {calldata(executeBatch, 96, 192, 224, 2, bob, alice, 0, 2, 64, 64, 0), &Call{Kind: "batch", To: []string{bob, alice}, Value: "0", Count: 2}},
		"empty batch":     {calldata(executeBatch, 96, 96, 96, 0), &Call{Kind: "batch", Value: "0"}},
		"batch of one":    {calldata(executeBatch, 96, 160, 224, 1, bob, 1, 5, 1, 32, 32, transfer), &Call{Kind: "call", To: []string{bob}, Value: "5", Selector: "0xa9059cbb"}},
		"no payload":      {calldata(executeBatch, 96, 160, 224, 1, bob, 1, 5, 1), own(executeBatch)},
		"fewer values":    {calldata(executeBatch, 96, 192, 256, 2, bob, alice, 1, 3, 2, 64, 64, 0), own(executeBatch)},
		"fewer payloads":  {calldata(executeBatch, 96, 192, 288, 2, bob, alice, 2, 3, 4, 1, 32, 0), own(executeBatch)},
		"dirty in batch":  {calldata(executeBatch, 96, 160, 192, 1, dirty, 0, 1, 32, 0), own(executeBatch)},
		"huge count":      {calldata(executeBatch, 96, 96, 96, huge), own(executeBatch)},
		"count over data": {calldata(executeBatch, 96, 96, 96, 4, 1, 1, 1), own(executeBatch)},

		"calls": {calldata(executeCalls, 32, 2, 64, 192, bob, 3, 96, 0, alice, 4, 96, 32, transfer),
			&Call{Kind: "batch", To: []string{bob, alice}, Value: "7", Selector: "0xa9059cbb", Count: 2, Main: alice}},
		"approval last":         {batchOf(transfer, approval), &Call{Kind: "batch", To: []string{bob, alice}, Value: "0", Selector: "0xa9059cbb", Count: 2, Main: bob}},
		"approvals":             {batchOf(approval, approval), &Call{Kind: "batch", To: []string{bob, alice}, Value: "0", Count: 2}},
		"a value sent at last":  {batchOf(transfer, ""), &Call{Kind: "batch", To: []string{bob, alice}, Value: "0", Count: 2}},
		"one call":              {calldata(executeCalls, 32, 1, 32, bob, 3, 96, 32, transfer), &Call{Kind: "call", To: []string{bob}, Value: "3", Selector: "0xa9059cbb"}},
		"one call that sends":   {calldata(executeCalls, 32, 1, 32, bob, 3, 96, 0), &Call{Kind: "send", To: []string{bob}, Value: "3"}},
		"no calls":              {calldata(executeCalls, 32, 0), &Call{Kind: "batch", Value: "0"}},
		"calls without a list":  {calldata(executeCalls), own(executeCalls)},
		"calls: huge count":     {calldata(executeCalls, 32, huge, 32), own(executeCalls)},
		"calls: call elsewhere": {calldata(executeCalls, 32, 1, huge, bob, 3, 96, 0), own(executeCalls)},
		"calls: dirty address":  {calldata(executeCalls, 32, 1, 32, dirty, 3, 96, 0), own(executeCalls)},
		"calls: data too long":  {calldata(executeCalls, 32, 2, 64, 64, bob, 3, 96, huge), own(executeCalls)},
	} {
		if got := DecodeCall(c.data); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", name, got, c.want)
		}
	}
}

// A batch keeps a bounded number of targets and its real count.
func TestLargeBatch(t *testing.T) {
	const n = 1000
	words := []any{96, 96 + 32*(n+1), 96 + 32*(n+2), n}
	calls := []any{32, n}
	for i := range n {
		words = append(words, precompile(i+1))
		calls = append(calls, 32*n+128*i)
	}
	words = append(words, 0, n)
	for i := range n {
		words = append(words, 32*n)
		calls = append(calls, precompile(i+1), 0, 96, 0)
	}
	for _, data := range [][]byte{calldata(executeBatch, append(words, 0)...), calldata(executeCalls, calls...)} {
		c := DecodeCall(data)
		if c.Kind != "batch" || c.Count != n || len(c.To) != maxTargets {
			t.Errorf("%s of %d with %d targets", c.Kind, c.Count, len(c.To))
		}
	}
}

func TestDecodeCallCut(t *testing.T) {
	op := load(t, "154974")
	b, err := DecodeHandleOps(op.Input)
	if err != nil {
		t.Fatal(err)
	}
	data := b.Ops[0].CallData
	if c := DecodeCall(data); c.Kind != "call" || Function(c.Selector) == "" {
		t.Errorf("got %+v", c)
	}
	for n := range data {
		DecodeCall(data[:n])
	}
	two := calldata(executeCalls, 32, 2, 64, 192, bob, 3, 96, 0, alice, 4, 96, 32, 1)
	for n := range two {
		if c := DecodeCall(two[:n]); c.Kind == "batch" {
			t.Errorf("%d of %d bytes: %+v", n, len(two), c)
		}
		InnerCalls(two[:n], 5)
	}
}
