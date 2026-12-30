package bundle

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// askAccount requests an address, and what is behind it, from a bundler whose
// node has the given code at it, and returns the methods the node was asked.
func askAccount(t *testing.T, address, code string, query ...string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	word := func(n int64) string { return fmt.Sprintf("%064x", n) }
	var methods []string
	entryPoint := EntryPoint
	if len(query) > 0 {
		entryPoint = strings.TrimPrefix(query[0], "?entryPoint=")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch []request
		json.NewDecoder(r.Body).Decode(&batch)
		replies := make([]string, len(batch))
		for i, q := range batch {
			methods = append(methods, q.Method)
			result := map[string]string{"eth_blockNumber": "0x2fa37", "eth_getBalance": "0x4d2", "eth_getCode": code}[q.Method]
			if q.Method == "eth_call" {
				var call struct{ To, Input string }
				json.Unmarshal(q.Params[0], &call)
				owner := strings.Repeat("0", 24) + address[2:]
				switch {
				case call.To != entryPoint:
				case call.Input == "0x5287ce12"+owner: // getDepositInfo
					result = "0x" + word(1000) + word(1) + word(77) + word(86400) + word(0)
				case call.Input == "0x35567e1a"+owner+word(0): // getNonce
					result = "0x" + word(9)
				}
			}
			replies[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":%q}`, i, result)
		}
		fmt.Fprintf(w, "[%s]", strings.Join(replies, ","))
	}))
	defer srv.Close()
	b := New(eth.New(srv.URL), nil, nil, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /account/{address}", b.account)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/account/"+address+strings.Join(query, ""), nil))
	return rec, methods
}

func TestAccount(t *testing.T) {
	for _, c := range []struct {
		name, code string
		bytes      int
		delegate   string
	}{
		{"no code", "0x", 0, ""},
		{"contract", "0x6080604052", 5, ""},
		{"delegated", "0xef0100" + bob[2:], 23, bob},
	} {
		rec, methods := askAccount(t, alice, c.code)
		var got Account
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v: %s", c.name, err, rec.Body)
		}
		want := Account{195127, big.NewInt(1234), big.NewInt(1000), big.NewInt(77), 86400, 9, c.bytes, c.delegate}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, want)
		}
		if !slices.Equal(methods, []string{"eth_blockNumber", "eth_getBalance", "eth_getCode", "eth_call", "eth_call"}) {
			t.Errorf("%s: asked %v", c.name, methods)
		}
	}
}

// A paymaster has its deposit in the EntryPoint of its operations.
func TestAccountElsewhere(t *testing.T) {
	rec, _ := askAccount(t, alice, "0x", "?entryPoint="+bob)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deposit":1000,`) {
		t.Errorf("%d: %s", rec.Code, rec.Body)
	}
}

func TestAccountRefused(t *testing.T) {
	for _, address := range []string{"0x12", alice[2:], strings.ToUpper(alice), alice + "0"} {
		if rec, methods := askAccount(t, address, "0x"); rec.Code != http.StatusBadRequest || len(methods) != 0 {
			t.Errorf("%s: %d after %v", address, rec.Code, methods)
		}
	}
	if rec, methods := askAccount(t, alice, "0x", "?entryPoint=0x12"); rec.Code != http.StatusBadRequest || len(methods) != 0 {
		t.Errorf("wrong EntryPoint: %d after %v", rec.Code, methods)
	}
	if rec, _ := askAccount(t, alice, ""); rec.Code != http.StatusBadGateway { // a node without an answer
		t.Errorf("no code: %d", rec.Code)
	}
}
