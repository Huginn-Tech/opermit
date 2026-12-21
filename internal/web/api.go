package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func (s *server) api(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/status", s.apiStatus)
	mux.HandleFunc("GET /api/v1/usage", s.apiUsage)
	mux.HandleFunc("GET /api/v1/operations", s.apiList)
	mux.HandleFunc("GET /api/v1/operations/{hash}", s.apiOp)
	mux.HandleFunc("GET /api/v1/bundles/{hash}", s.apiBundle)
	mux.HandleFunc("POST /rpc", s.rpc)
	mux.HandleFunc("OPTIONS /rpc", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Allow-Methods", "POST")
		h.Set("Access-Control-Allow-Headers", "Content-Type")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
	})
}

func (s *server) json(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *server) apiFail(w http.ResponseWriter, err error) {
	slog.Error("api", "err", err)
	s.json(w, http.StatusServiceUnavailable, map[string]string{"error": "temporarily unavailable"})
}

// operation is a user operation as the REST API returns it. Amounts in wei
// are decimal strings; gas amounts are numbers.
type operation struct {
	UserOpHash             string          `json:"userOpHash,omitempty"`
	Outcome                string          `json:"outcome"`
	Reason                 string          `json:"reason,omitempty"`
	Sender                 string          `json:"sender"`
	Nonce                  string          `json:"nonce"`
	EntryPoint             string          `json:"entryPoint"`
	EntryPointVersion      string          `json:"entryPointVersion"`
	Paymaster              string          `json:"paymaster,omitempty"`
	Factory                string          `json:"factory,omitempty"`
	ActualGasCost          string          `json:"actualGasCost,omitempty"`
	ActualGasUsed          int64           `json:"actualGasUsed,omitempty"`
	ValidationGas          int64           `json:"validationGas"`
	PaymasterValidationGas int64           `json:"paymasterValidationGas,omitempty"`
	ValidationCalls        []aa.CallStat   `json:"validationCalls,omitempty"`
	SignatureBytes         int             `json:"signatureBytes"`
	TransactionHash        string          `json:"transactionHash"`
	Index                  int             `json:"index"`
	Bundler                string          `json:"bundler"`
	BlockNumber            int64           `json:"blockNumber"`
	BlockTime              time.Time       `json:"blockTime"`
	Finalized              bool            `json:"finalized"`
	UserOperation          json.RawMessage `json:"userOperation,omitempty"`
}

func operations(ops []store.Op, finalized int64, full bool) []operation {
	out := make([]operation, len(ops))
	for i, o := range ops {
		out[i] = operation{
			UserOpHash: o.Hash, Outcome: o.Outcome, Reason: view(o).Cause,
			Sender: o.Sender, Nonce: o.Nonce, EntryPoint: o.EntryPoint, EntryPointVersion: o.Version,
			Paymaster: o.Paymaster, Factory: o.Factory,
			ActualGasUsed: o.GasUsed, ValidationGas: o.ValidationGas,
			PaymasterValidationGas: o.PaymasterValidationGas, SignatureBytes: o.SignatureBytes,
			TransactionHash: o.TxHash, Index: o.Index, Bundler: o.Bundler,
			BlockNumber: o.Block, BlockTime: o.Time.UTC(), Finalized: o.Block <= finalized,
		}
		if o.GasUsed > 0 {
			out[i].ActualGasCost = o.GasCost
		}
		if full {
			out[i].ValidationCalls, out[i].UserOperation = o.ValidationCalls, o.UserOp
		}
	}
	return out
}

func (s *server) apiUsage(w http.ResponseWriter, r *http.Request) {
	u, err := s.db.Usage(r.Context(), 30)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	s.json(w, http.StatusOK, u)
}

func (s *server) apiStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	chain, err := s.db.Meta(r.Context(), store.Chain)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	entryPoints, err := s.db.EntryPoints(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	id, _ := strconv.ParseInt(strings.TrimPrefix(chain, "0x"), 16, 64)
	s.json(w, http.StatusOK, map[string]any{
		"chainId": id, "block": st.Head, "finalizedBlock": st.Finalized,
		"operations": st.Ops, "accounts": st.Accounts, "entryPoints": entryPoints,
	})
}

func (s *server) apiList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 100 {
		limit = 25
	}
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	ops, err := s.db.List(r.Context(), store.Filter{
		Sender: strings.ToLower(q.Get("sender")), EntryPoint: strings.ToLower(q.Get("entryPoint")),
		Outcome: q.Get("outcome"), Before: q.Get("before"),
	}, limit)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	res := map[string]any{"operations": operations(ops, st.Finalized, false)}
	if len(ops) == limit {
		res["next"] = ops[len(ops)-1].Cursor()
	}
	s.json(w, http.StatusOK, res)
}

func (s *server) apiOp(w http.ResponseWriter, r *http.Request) {
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	ops, err := s.db.OpsByHash(r.Context(), strings.ToLower(r.PathValue("hash")))
	if err != nil {
		s.apiFail(w, err)
		return
	}
	if len(ops) == 0 {
		s.json(w, http.StatusNotFound, map[string]string{"error": "user operation not found"})
		return
	}
	s.json(w, http.StatusOK, map[string]any{"operations": operations(ops, st.Finalized, true)})
}

func (s *server) apiBundle(w http.ResponseWriter, r *http.Request) {
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	ops, err := s.db.OpsByTx(r.Context(), strings.ToLower(r.PathValue("hash")))
	if err != nil {
		s.apiFail(w, err)
		return
	}
	if len(ops) == 0 {
		s.json(w, http.StatusNotFound, map[string]string{"error": "bundle transaction not found"})
		return
	}
	b := view(ops[0])
	res := map[string]any{
		"transactionHash": b.TxHash, "success": b.BundleOK,
		"entryPoint": b.EntryPoint, "entryPointVersion": b.Version,
		"bundler": b.Bundler, "beneficiary": b.Beneficiary,
		"gasUsed": b.BundleGas, "gasPrice": b.GasPrice, "fee": b.BundleFee(),
		"blockNumber": b.Block, "blockTime": b.Time.UTC(), "finalized": b.Block <= st.Finalized,
		"operations": operations(ops, st.Finalized, false),
	}
	if b.BundleReason != "" {
		res["reason"] = b.BundleReason
	}
	s.json(w, http.StatusOK, res)
}

// The read RPC answers the ERC-4337 methods that need no mempool.

type rpcRequest struct {
	ID     json.RawMessage   `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *server) rpc(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	body = bytes.TrimSpace(body)
	if err != nil || len(body) == 0 {
		s.json(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": nil, "error": rpcError{-32700, "parse error"}})
		return
	}
	if body[0] == '[' {
		var reqs []rpcRequest
		if json.Unmarshal(body, &reqs) != nil || len(reqs) == 0 || len(reqs) > 50 {
			s.json(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": nil, "error": rpcError{-32600, "expected 1 to 50 requests"}})
			return
		}
		out := make([]map[string]any, len(reqs))
		for i, q := range reqs {
			out[i] = s.answer(r.Context(), q)
		}
		s.json(w, http.StatusOK, out)
		return
	}
	var req rpcRequest
	if json.Unmarshal(body, &req) != nil {
		s.json(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": nil, "error": rpcError{-32700, "parse error"}})
		return
	}
	s.json(w, http.StatusOK, s.answer(r.Context(), req))
}

func (s *server) answer(ctx context.Context, q rpcRequest) map[string]any {
	res := map[string]any{"jsonrpc": "2.0", "id": q.ID}
	result, err := s.call(ctx, q)
	switch e := err.(type) {
	case nil:
		res["result"] = result
	case rpcError:
		res["error"] = e
	default:
		slog.Error("rpc", "method", q.Method, "err", err)
		res["error"] = rpcError{-32603, "internal error"}
	}
	return res
}

func (e rpcError) Error() string { return e.Message }

func (s *server) call(ctx context.Context, q rpcRequest) (any, error) {
	switch q.Method {
	case "eth_chainId":
		return s.db.Meta(ctx, store.Chain)
	case "eth_supportedEntryPoints":
		return s.db.EntryPoints(ctx)
	case "eth_getUserOperationByHash", "eth_getUserOperationReceipt":
	default:
		return nil, rpcError{-32601, "method not available: this endpoint serves eth_chainId, eth_supportedEntryPoints, eth_getUserOperationByHash and eth_getUserOperationReceipt"}
	}

	var hash string
	if len(q.Params) != 1 || json.Unmarshal(q.Params[0], &hash) != nil || !isHash.MatchString(strings.ToLower(hash)) {
		return nil, rpcError{-32602, "expected one 32-byte user operation hash"}
	}
	ops, err := s.db.OpsByHash(ctx, strings.ToLower(hash))
	if err != nil {
		return nil, err
	}
	// An operation that only ever appeared in reverted bundles was never
	// included, so it has no receipt.
	if len(ops) == 0 || ops[0].Outcome == aa.Reverted {
		return nil, nil
	}
	o := ops[0]
	if q.Method == "eth_getUserOperationByHash" {
		return map[string]any{
			"userOperation": o.UserOp, "entryPoint": o.EntryPoint,
			"blockNumber": quantity(o.Block), "blockHash": o.BlockHash, "transactionHash": o.TxHash,
		}, nil
	}

	receipt, err := s.db.Receipt(ctx, o.TxHash)
	if err != nil {
		return nil, err
	}
	var rc struct {
		Logs []json.RawMessage `json:"logs"`
	}
	if err := json.Unmarshal(receipt, &rc); err != nil {
		return nil, err
	}
	logs := []json.RawMessage{}
	if o.LogStart <= o.LogEnd && o.LogEnd <= len(rc.Logs) {
		logs = rc.Logs[o.LogStart:o.LogEnd]
	}
	nonce, _ := new(big.Int).SetString(o.Nonce, 10)
	cost, _ := new(big.Int).SetString(o.GasCost, 10)
	res := map[string]any{
		"userOpHash": o.Hash, "entryPoint": o.EntryPoint, "sender": o.Sender,
		"nonce": "0x" + nonce.Text(16), "actualGasCost": "0x" + cost.Text(16),
		"actualGasUsed": quantity(o.GasUsed), "success": o.Outcome == aa.Success,
		"logs": logs, "receipt": receipt,
	}
	if o.Paymaster != "" {
		res["paymaster"] = o.Paymaster
	}
	if o.Reason != "" {
		res["reason"] = o.Reason
	}
	return res, nil
}

func quantity(n int64) string { return "0x" + strconv.FormatInt(n, 16) }
