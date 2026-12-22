package index

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
)

// A receipt that is too large is left out, and its operations are kept.
func TestLargeReceipt(t *testing.T) {
	raw, err := os.ReadFile("../aa/testdata/154974.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		EntryPoint, Input string
		Receipt           map[string]any
		Trace             json.RawMessage
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var calls []struct{ Method string }
		if json.NewDecoder(r.Body).Decode(&calls) != nil || len(calls) != 1 {
			t.Errorf("%d calls", len(calls))
			return
		}
		result := any(fx.Receipt)
		if calls[0].Method == "debug_traceTransaction" {
			result = fx.Trace
		}
		json.NewEncoder(w).Encode([]any{map[string]any{"id": 0, "result": result}})
	}))
	defer node.Close()
	ix := &indexer{rpc: eth.New(node.URL), chain: big.NewInt(19480), standard: map[string]bool{}, noTrace: map[string]int{}}
	for _, size := range []int{256, maxReceipt} {
		fx.Receipt["logsBloom"] = "0x" + strings.Repeat("0", size)
		b, err := ix.bundle(context.Background(), "", eth.Tx{Hash: "0x1", To: fx.EntryPoint, Input: fx.Input})
		if err != nil || b == nil {
			t.Fatalf("bloom of %d: %v, %v", size, b, err)
		}
		if kept := string(b.Receipt) != "null"; kept != (size < maxReceipt) || b.Ops[0].Outcome != aa.Failed {
			t.Errorf("bloom of %d: receipt kept %t, outcome %s", size, kept, b.Ops[0].Outcome)
		}
	}
}
