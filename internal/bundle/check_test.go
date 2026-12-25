package bundle

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// contractNode answers eth_call by the address called and the selector. A
// missing answer is a revert, one after "!" a revert with data. It notes the
// input of validateUserOp.
func contractNode(t *testing.T, answers map[string]string) (*eth.Client, *string) {
	t.Helper()
	validated := new(string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []request
		json.NewDecoder(r.Body).Decode(&batch)
		var call struct{ From, To, Input, Gas string }
		json.Unmarshal(batch[0].Params[0], &call)
		if call.Gas == "" {
			t.Error("a call to a stranger's contract without a gas limit")
		}
		name := call.Input[:10]
		if call.From == EntryPoint {
			name, *validated = "validate", call.Input
		}
		if out, ok := strings.CutPrefix(answers[name], "!"); ok {
			fmt.Fprintf(w, `[{"jsonrpc":"2.0","id":0,"error":{"code":3,"message":"execution reverted","data":%q}}]`, out)
			return
		}
		if out, ok := answers[name]; ok {
			fmt.Fprintf(w, `[{"jsonrpc":"2.0","id":0,"result":%q}]`, out)
			return
		}
		fmt.Fprint(w, `[{"jsonrpc":"2.0","id":0,"error":{"code":3,"message":"execution reverted"}}]`)
	}))
	t.Cleanup(srv.Close)
	return eth.New(srv.URL), validated
}

func TestContract(t *testing.T) {
	word := func(hex string) string { return strings.Repeat("0", 64-len(hex)) + hex }
	is := func(address string) string { return "0x" + word(address[2:]) }
	signer := func(verifier, ecdsa string) string {
		return "0x" + word(verifier[2:]) + word(alice[2:]) + word("1234") + word(ecdsa)
	}
	entry, sign := aa.Selector("entryPoint()"), aa.Selector("signer()")
	for _, c := range []struct {
		name    string
		size    int // of the signature of the last operation, 0 without one
		answers map[string]string
		want    Contract
		bytes   int // of the signature tried
	}{
		{"nothing answers", 0, nil, Contract{}, 65},
		{"without entryPoint()", 2912, map[string]string{"validate": "0x" + word("1")}, Contract{"", "", true, SignatureRejected, 2912}, 2912},
		{"other EntryPoint", 2420, map[string]string{entry: is(bob)}, Contract{EntryPoint: bob}, 0},
		{"not an address", 0, map[string]string{entry: "0x" + strings.Repeat("ff", 32)}, Contract{}, 65},
		{"a paymaster or a factory", 0, map[string]string{entry: is(EntryPoint)}, Contract{EntryPoint: EntryPoint}, 65},
		{"neither operation nor key", 0, map[string]string{entry: is(EntryPoint), "validate": "0x" + word("1")},
			Contract{EntryPoint, "", true, SignatureRejected, 0}, 65},
		{"another form of signature", 0, map[string]string{entry: is(EntryPoint), "validate": "!0xfce698f7"}, Contract{EntryPoint: EntryPoint, Validates: true}, 65},
		{"refuses a stranger in words", 0, map[string]string{entry: is(EntryPoint), "0x19822f7c": "!0xfce698f7"}, Contract{EntryPoint: EntryPoint, Validates: true}, 65},
		{"refuses", 2508, map[string]string{entry: is(EntryPoint), "validate": "0x" + word("1")},
			Contract{EntryPoint, "", true, SignatureRejected, 2508}, 2508},
		{"refuses for a time", 65, map[string]string{entry: is(EntryPoint), "validate": "0x" + word("6700000000"+strings.Repeat("0", 39)+"1")},
			Contract{EntryPoint, "", true, SignatureRejected, 65}, 65},
		{"reverts", 65, map[string]string{entry: is(EntryPoint), "validate": "!0xfce698f7"}, Contract{EntryPoint, "", true, SignatureReverted, 65}, 65},
		{"accepts", 65, map[string]string{entry: is(EntryPoint), "validate": "0x" + word("0")},
			Contract{EntryPoint, "", true, SignatureAccepted, 65}, 65},
		{"our account without operations", 0, map[string]string{entry: is(EntryPoint), sign: signer(account.Verifier, "0"), "validate": "0x" + word("1")},
			Contract{EntryPoint, alice, true, SignatureRejected, 2420}, 2420},
		{"with an ECDSA key", 0, map[string]string{entry: is(EntryPoint), sign: signer(account.Verifier, bob[2:]), "validate": "0x" + word("1")},
			Contract{EntryPoint, alice, true, SignatureRejected, 2485}, 2485},
		{"with the second verifier", 0, map[string]string{entry: is(EntryPoint), sign: signer("0x1a4906c229762b55c89c9bb945e3e123860d4d30", "0"), "validate": "0x" + word("1")},
			Contract{EntryPoint, alice, true, SignatureRejected, 2420}, 2420},
		{"another verifier", 0, map[string]string{entry: is(EntryPoint), sign: signer(bob, "0")}, Contract{EntryPoint: EntryPoint}, 65},
	} {
		node, validated := contractNode(t, c.answers)
		signature, last := Placeholder(c.bytes), []byte(nil)
		if c.size > 0 {
			signature = bytes.Repeat([]byte{0x5a}, c.size)
			last = fmt.Appendf(nil, `{"sender":%q,"nonce":"0x1","callData":"0x","signature":%q}`, alice, eth.Hex(signature))
		}
		got, err := readContract(context.Background(), node, alice, last)
		if err != nil || *got != c.want {
			t.Errorf("%s: %+v, %v", c.name, got, err)
		}
		if tried := *validated != ""; tried != (c.bytes > 0) || tried && !strings.Contains(*validated, word(fmt.Sprintf("%x", c.bytes))+eth.Hex(signature)[2:]) {
			t.Errorf("%s: a signature of %d bytes was not tried", c.name, c.bytes)
		}
	}
	node := eth.New("http://127.0.0.1:1")
	if got, err := readContract(context.Background(), node, alice, nil); err == nil {
		t.Errorf("without a node: %+v", got)
	}
}

func TestCompareKeyRefused(t *testing.T) {
	b := New(eth.New("http://127.0.0.1:1"), nil, nil, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /contract/{address}/key", b.compareKey)
	post := func(address string, key []byte) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/contract/"+address+"/key", bytes.NewReader(key)))
		return rec
	}
	key, err := account.NewKey(false)
	if err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]int{
		"short":  post(alice, make([]byte, 1311)).Code,
		"long":   post(alice, make([]byte, 1313)).Code,
		"secret": post(alice, make([]byte, 2560)).Code,
		"where":  post("0x12", key.Public()).Code,
	} {
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, code)
		}
	}
	if rec := post(alice, key.Public()); rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "127.0.0.1") {
		t.Errorf("without a node: %d %s", rec.Code, rec.Body)
	}
	for code, want := range map[int]int{3: http.StatusOK, -32005: http.StatusBadGateway} { // a contract without signer(), a busy node
		node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `[{"jsonrpc":"2.0","id":0,"result":"0x6001"},{"jsonrpc":"2.0","id":1,"error":{"code":%d,"message":"no"}}]`, code)
		}))
		defer node.Close()
		b.node = eth.New(node.URL)
		if rec := post(alice, key.Public()); rec.Code != want || strings.Contains(rec.Body.String(), "not an ML-DSA-44 account") != (code == 3) {
			t.Errorf("error %d: %d %s", code, rec.Code, rec.Body)
		}
	}
	// Anybody can sign for this one.
	if rec := post(alice, make([]byte, account.PublicKeySize)); !strings.Contains(rec.Body.String(), `"signs":false`) || !strings.Contains(rec.Body.String(), "degenerate") {
		t.Errorf("degenerate key: %d %s", rec.Code, rec.Body)
	}
}
