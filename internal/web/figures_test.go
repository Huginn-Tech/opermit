package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func TestCut(t *testing.T) {
	key := func(s string) string { return s }
	all := []string{"a", "b", "c", "d"}
	for _, c := range []struct {
		after string
		limit int
		want  string
		next  string
	}{{"", 2, "ab", "b"}, {"b", 2, "cd", ""}, {"b", 1, "c", "c"}, {"d", 2, "", ""}, {"gone", 9, "", ""}} {
		rows, next := cut(slices.Clone(all), key, c.after, c.limit)
		if strings.Join(rows, "") != c.want || next != c.next {
			t.Errorf("after %q: %v, next %q", c.after, rows, next)
		}
	}
}

// A parameter that a route does not know, or cannot read, is named in the answer.
// The server has no database: a request that passes would panic.
func TestInvalidParameter(t *testing.T) {
	h := (&server{rpcDB: &memoryDB{}}).handler()
	a, hash := "0x"+strings.Repeat("ab", 20), "0x"+strings.Repeat("ab", 32)
	want := map[string]string{
		"operations?limit=0": "limit", "operations?paymsater=" + a: "paymsater", "operations?sender=" + a + "&Sender=" + a: "Sender",
		"operations?outcome=failed&outcome=success": "outcome", "operations?sender=0x12": "sender", "operations?a=1&foo=<b>": "a", "blocks?limit=x": "limit", "blocks?before=5": "before",
		"reasons?limit=-1": "limit", "reasons?after=%00": "after", "validation?size=65": "size", "validation?by=scheme&foo": "foo", "validation?by=size": "by",
		"operations/" + hash + "?limit=1": "limit", "accounts/" + a + "?foo=": "foo",
	}
	for _, route := range []string{"status", "bundler", "bundles/" + hash} {
		want[route+"?foo=1"] = "foo"
	}
	for _, list := range []string{"accounts", "paymasters", "bundlers", "entrypoints", "factories"} {
		want[list+"?foo=1"], want[list+"?limit=0"], want[list+"?limit=1&after=zzz"] = "foo", "limit", "after"
	}
	for path, parameter := range want {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/"+path, nil))
		var got map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 400 || got["error"] != "invalid parameter" || got["parameter"] != parameter {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/operations?sender=%zz", nil))
	if rec.Code != 400 {
		t.Errorf("a query that cannot be read: %d", rec.Code)
	}
}

func TestOtherMethod(t *testing.T) {
	h := (&server{rpcDB: &memoryDB{}}).handler()
	for _, c := range []struct {
		method, path string
		code         int
		allow        string
	}{
		{"GET", "/api/v1/accounts/0x1/key", 405, "OPTIONS, POST"},
		{"POST", "/api/v1/operations", 405, "GET, HEAD"},
		{"DELETE", "/rpc", 405, "GET, HEAD, OPTIONS, POST"},
		{"GET", "/api/v1/none", 404, ""},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.code || rec.Header().Get("Allow") != c.allow || !strings.HasPrefix(rec.Body.String(), `{"error":`) {
			t.Errorf("%s %s: %d, Allow %q, %s", c.method, c.path, rec.Code, rec.Header().Get("Allow"), rec.Body)
		}
	}
}

func TestOperation(t *testing.T) {
	b, err := json.Marshal(operations([]store.Op{
		{Outcome: aa.Reverted, FailedOp: 0, BundleOps: 2, Call: &aa.Call{Kind: "none"}},
		{Outcome: aa.Success, FailedOp: -1, BundleOps: 1, Verifier: "0xdc", Scheme: aa.MLDSA44},
	}, 0, false))
	if err != nil {
		t.Fatal(err)
	}
	first, second, _ := strings.Cut(string(b), "},{\"outcome\"")
	for _, want := range []string{`"failedOperation":0`, `"bundleOperations":2`, `"call":{"kind":"none"}`} {
		if !strings.Contains(first, want) {
			t.Errorf("no %s in %s", want, first)
		}
	}
	if strings.Contains(second, "failedOperation") || !strings.Contains(second, `"verifier":"0xdc","scheme":"ML-DSA-44"`) {
		t.Error(second)
	}
}
