package bundle

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

type answer struct {
	ID     int
	Result json.RawMessage
	Error  *aa.Rejection
}

// ask sends a request body to the listener.
func ask(t *testing.T, b *Bundler, body string) answer {
	t.Helper()
	rec := httptest.NewRecorder()
	b.rpc(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	var a answer
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
		t.Fatalf("%s: %v", rec.Body, err)
	}
	return a
}

func rpcBody(t *testing.T, method string, params ...any) string {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":7,"method":%q,"params":%s}`, method, raw)
}

const checksummed = "0x0000000071727De22E5E9d8BAf0edAc6f37da032"

func TestServeSend(t *testing.T) {
	b, _, db := newBundler(t)
	op := testOp(t, alice, 0, 2e8)
	a := ask(t, b, rpcBody(t, "eth_sendUserOperation", op.Fields("0.7"), checksummed))
	if hash := b.hash(op); a.ID != 7 || a.Error != nil || string(a.Result) != `"`+hash+`"` {
		t.Fatalf("got %+v", a)
	}
	db.checkState(t, b.hash(op), store.Pending, "")
}

func TestServeEstimate(t *testing.T) {
	b, n, db := newBundler(t)
	n.tip = 9e7
	op, _, _ := recorded(t, "valid")
	a := ask(t, b, rpcBody(t, "eth_estimateUserOperationGas", op.Fields("0.7"), EntryPoint))
	var got map[string]string
	if err := json.Unmarshal(a.Result, &got); err != nil || a.Error != nil {
		t.Fatalf("%v, %+v", err, a.Error)
	}
	// As in TestEstimateGas.
	want := map[string]string{"preVerificationGas": hexGas(87564), "verificationGasLimit": hexGas(4302875), "callGasLimit": hexGas(20481)}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if want := fmt.Sprintln(EntryPoint, op.Sender, op.Factory(), 2508); db.asked != want {
		t.Errorf("asked the index for %s", db.asked)
	}
	if len(db.ops) != 0 {
		t.Error("an estimate entered the pool")
	}
}

func TestServeRefuses(t *testing.T) {
	b, n, db := newBundler(t)
	db.blamed = []string{bob}
	op := testOp(t, alice, 0, 2e8).Fields("0.7")
	const send, estimate = "eth_sendUserOperation", "eth_estimateUserOperationGas"
	cases := []struct {
		name, body string
		code       int
	}{
		{"not JSON", "{", -32700},
		{"other method", rpcBody(t, "eth_chainId"), -32601},
		{"no entry point", rpcBody(t, send, op), -32602},
		{"other entry point", rpcBody(t, send, op, zeroAddress), -32602},
		{"entry point of another type", rpcBody(t, estimate, op, 7), -32602},
		{"state overrides", rpcBody(t, estimate, op, EntryPoint, map[string]any{}), -32602},
		{"no gas fields", rpcBody(t, send, map[string]string{"sender": alice}, EntryPoint), -32602},
		{"too long", rpcBody(t, send, strings.Repeat("0", maxBody), EntryPoint), -32700},
	}
	for _, c := range cases {
		if a := ask(t, b, c.body); a.Error == nil || a.Error.Code != c.code || a.Result != nil {
			t.Errorf("%s: got %+v", c.name, a.Error)
		}
	}

	banned := testOp(t, bob, 0, 2e8).Fields("0.7")
	a := ask(t, b, rpcBody(t, send, banned, EntryPoint))
	if a.Error == nil || a.Error.Code != -32504 || a.Error.Data["sender"] != bob || a.ID != 7 {
		t.Errorf("banned: got %+v", a.Error)
	}

	// An error of the node stays inside.
	n.trace = json.RawMessage(`{}`)
	a = ask(t, b, rpcBody(t, send, op, EntryPoint))
	if a.Error == nil || a.Error.Code != -32603 || a.Error.Message != "internal error" {
		t.Errorf("unreadable trace: got %+v", a.Error)
	}
}
