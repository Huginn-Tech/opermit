package eth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"jsonrpc":"2.0","id":0,"error":{"code":3,"message":"execution reverted","data":"0x08c379a0"}}]`)
	}))
	defer srv.Close()

	var out string
	err := New(srv.URL).Call(context.Background(), &out, "eth_call")
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v", err)
	}
	if e.Code != 3 || string(e.Data) != `"0x08c379a0"` || e.Error() != "rpc eth_call: execution reverted" {
		t.Errorf("got %d %s %q", e.Code, e.Data, e.Error())
	}
}
