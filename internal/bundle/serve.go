package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

const (
	maxBody     = 64 << 10 // an operation of MaxOpSize in hex, and its other fields
	requestTime = 15 * time.Second
)

// rpc answers one JSON-RPC request of the public web process.
func (b *Bundler) rpc(w http.ResponseWriter, r *http.Request) { serveCall(w, r, b.call) }

// serveCall hands one request to call. It does not take batches.
func serveCall(w http.ResponseWriter, r *http.Request, call func(context.Context, string, json.RawMessage) (any, error)) {
	ctx, cancel := context.WithTimeout(r.Context(), requestTime)
	defer cancel()
	var q struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	var result any
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&q)
	if err != nil {
		err = &aa.Rejection{Code: -32700, Message: "parse error"}
	} else {
		result, err = call(ctx, q.Method, q.Params)
	}

	res := map[string]any{"jsonrpc": "2.0", "id": q.ID}
	var refused *aa.Rejection
	switch {
	case err == nil:
		res["result"] = result
	case errors.As(err, &refused):
		res["error"] = refused
	default:
		slog.Error("rpc", "method", q.Method, "err", err)
		res["error"] = &aa.Rejection{Code: internalError, Message: "temporarily unavailable, try again shortly"}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

// reply answers a GET of the web process.
func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		slog.Error("reply", "err", err)
		http.Error(w, "", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (b *Bundler) call(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	parse, least, most := aa.ParseOp, 2, 2 // parameters
	expected := "expected a user operation and an EntryPoint"
	switch method {
	case "eth_sendUserOperation":
	case "eth_estimateUserOperationGas":
		parse, most = aa.ParseOpToEstimate, 3
		expected = "expected a user operation, an EntryPoint and optionally a state override set"
	case "pm_getPaymasterStubData", "pm_getPaymasterData": // ERC-7677
		if b.sponsor == nil {
			return nil, noSponsor
		}
		least, most = 3, 4
		expected = "expected a user operation, an EntryPoint, a chain ID and optionally a context"
	case "opermit_simulateUserOperation":
		return b.simulateCall(ctx, raw)
	default:
		return nil, &aa.Rejection{Code: -32601, Message: "method not available"}
	}
	var params []json.RawMessage
	if json.Unmarshal(raw, &params) != nil || len(params) < least || len(params) > most {
		return nil, refuse("%s", expected)
	}
	var entryPoint string
	if json.Unmarshal(params[1], &entryPoint) != nil || !strings.EqualFold(entryPoint, EntryPoint) {
		return nil, refuse("the only supported EntryPoint is %s", EntryPoint)
	}
	if strings.HasPrefix(method, "pm_") {
		var chain eth.Uint
		if json.Unmarshal(params[2], &chain) != nil || uint64(chain) != b.wallet.chain {
			return nil, refuse("the chain ID must be %s", hexGas(b.wallet.chain))
		}
		return b.sponsorData(ctx, params[0], method == "pm_getPaymasterData")
	}
	op, err := parse(params[0])
	if err != nil {
		return nil, err
	}
	if method == "eth_sendUserOperation" {
		return b.Add(ctx, op)
	}

	var changed overrides
	if len(params) == 3 {
		if changed, err = parseOverrides(params[2]); err != nil {
			return nil, err
		}
	}
	gas, err := b.Estimate(ctx, op, changed)
	if err != nil {
		return nil, b.explain(ctx, op, nil, err)
	}
	fields := map[string]string{
		"preVerificationGas":   hexGas(gas.PreVerification),
		"verificationGasLimit": hexGas(gas.Verification),
		"callGasLimit":         hexGas(gas.Call),
	}
	if op.Paymaster() != "" {
		fields["paymasterVerificationGasLimit"] = hexGas(gas.PaymasterVerification)
		fields["paymasterPostOpGasLimit"] = hexGas(gas.PostOp)
	}
	return fields, nil
}
