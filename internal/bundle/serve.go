package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
)

const (
	maxBody     = 64 << 10 // an operation of maxOpSize in hex, and its other fields
	requestTime = 15 * time.Second
)

// rpc answers one JSON-RPC request of the public web process. It does not
// take batches.
func (b *Bundler) rpc(w http.ResponseWriter, r *http.Request) {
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
		result, err = b.call(ctx, q.Method, q.Params)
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
		res["error"] = &aa.Rejection{Code: internalError, Message: "internal error"}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (b *Bundler) call(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	parse := aa.ParseOp
	switch method {
	case "eth_sendUserOperation":
	case "eth_estimateUserOperationGas":
		parse = aa.ParseOpToEstimate
	default:
		return nil, &aa.Rejection{Code: -32601, Message: "method not available"}
	}
	var params []json.RawMessage
	if json.Unmarshal(raw, &params) != nil || len(params) != 2 {
		return nil, refuse("expected a user operation and an entry point")
	}
	var entryPoint string
	if json.Unmarshal(params[1], &entryPoint) != nil || !strings.EqualFold(entryPoint, EntryPoint) {
		return nil, refuse("the only supported entry point is %s", EntryPoint)
	}
	op, err := parse(params[0])
	if err != nil {
		return nil, err
	}
	if method == "eth_sendUserOperation" {
		return b.Add(ctx, op)
	}

	gas, err := b.Estimate(ctx, op)
	if err != nil {
		return nil, err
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
