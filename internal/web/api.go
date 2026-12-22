package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func (s *server) api(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/status", s.apiStatus)
	mux.HandleFunc("GET /api/v1/blocks", s.apiBlocks)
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
		"chainId": id, "block": st.Head, "blockTime": st.Time.UTC(), "finalizedBlock": st.Finalized,
		"operations": st.Ops, "accounts": st.Accounts, "entryPoints": entryPoints,
	})
}

// pageSize reads the limit parameter: 25 when absent, at most 100.
func pageSize(q url.Values) (int, bool) {
	v := q.Get("limit")
	if v == "" {
		return 25, true
	}
	n, err := strconv.Atoi(v)
	return min(n, 100), err == nil && n > 0
}

func (s *server) apiBlocks(w http.ResponseWriter, r *http.Request) {
	limit, ok := pageSize(r.URL.Query())
	if !ok {
		s.json(w, http.StatusBadRequest, map[string]string{"error": "invalid parameter"})
		return
	}
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	blocks, err := s.db.Blocks(r.Context(), limit)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	type block struct {
		Number     int64     `json:"number"`
		Hash       string    `json:"hash"`
		Time       time.Time `json:"time"`
		Operations int       `json:"operations"`
		Finalized  bool      `json:"finalized"`
	}
	out := make([]block, len(blocks))
	for i, b := range blocks {
		out[i] = block{b.Number, b.Hash, b.Time.UTC(), b.Ops, b.Number <= st.Finalized}
	}
	s.json(w, http.StatusOK, map[string]any{"blocks": out})
}

func (s *server) apiList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, ok := filter(q)
	limit, valid := pageSize(q)
	if !ok || !valid {
		s.json(w, http.StatusBadRequest, map[string]string{"error": "invalid parameter"})
		return
	}
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	ops, err := s.db.List(r.Context(), f, limit)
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

// found loads what a hash in the path names, or reports why it cannot.
func (s *server) found(w http.ResponseWriter, r *http.Request, load func(context.Context, string) ([]store.Op, error)) ([]store.Op, int64) {
	hash := strings.ToLower(r.PathValue("hash"))
	if !isHash.MatchString(hash) {
		s.json(w, http.StatusBadRequest, map[string]string{"error": "invalid hash"})
		return nil, 0
	}
	st, err := s.db.Status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return nil, 0
	}
	ops, err := load(r.Context(), hash)
	if err != nil {
		s.apiFail(w, err)
		return nil, 0
	}
	if len(ops) == 0 {
		s.json(w, http.StatusNotFound, map[string]string{"error": "not found"})
	}
	return ops, st.Finalized
}

func (s *server) apiOp(w http.ResponseWriter, r *http.Request) {
	if ops, finalized := s.found(w, r, s.db.OpsByHash); len(ops) > 0 {
		s.json(w, http.StatusOK, map[string]any{"operations": operations(ops, finalized, true)})
	}
}

func (s *server) apiBundle(w http.ResponseWriter, r *http.Request) {
	ops, finalized := s.found(w, r, s.db.OpsByTx)
	if len(ops) == 0 {
		return
	}
	b := view(ops[0])
	res := map[string]any{
		"transactionHash": b.TxHash, "success": b.BundleOK,
		"entryPoint": b.EntryPoint, "entryPointVersion": b.Version,
		"bundler": b.Bundler, "beneficiary": b.Beneficiary,
		"gasUsed": b.BundleGas, "gasPrice": b.GasPrice, "fee": b.BundleFee(),
		"blockNumber": b.Block, "blockTime": b.Time.UTC(), "finalized": b.Block <= finalized,
		"operations": operations(ops, finalized, false),
	}
	if b.BundleReason != "" {
		res["reason"] = b.BundleReason
	}
	s.json(w, http.StatusOK, res)
}

// The read RPC answers the ERC-4337 methods that need no mempool.

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *server) rpc(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	body = bytes.TrimSpace(body)
	refuse := func(code int, message string) {
		s.json(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": nil, "error": rpcError{code, message}})
	}
	switch {
	case err != nil || !json.Valid(body):
		refuse(-32700, "parse error")
	case body[0] != '[':
		s.json(w, http.StatusOK, s.answer(r.Context(), body))
	default:
		var batch []json.RawMessage
		if json.Unmarshal(body, &batch); len(batch) == 0 || len(batch) > 50 {
			refuse(-32600, "expected 1 to 50 requests")
			return
		}
		out := make([]map[string]any, len(batch))
		for i, q := range batch {
			out[i] = s.answer(r.Context(), q)
		}
		s.json(w, http.StatusOK, out)
	}
}

func (s *server) answer(ctx context.Context, raw json.RawMessage) map[string]any {
	var q rpcRequest
	if json.Unmarshal(raw, &q) != nil || q.Method == "" {
		return map[string]any{"jsonrpc": "2.0", "id": nil, "error": rpcError{-32600, "invalid request"}}
	}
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

	var params []string
	if json.Unmarshal(q.Params, &params) != nil || len(params) != 1 || !isHash.MatchString(strings.ToLower(params[0])) {
		return nil, rpcError{-32602, "expected one 32-byte user operation hash"}
	}
	ops, err := s.db.OpsByHash(ctx, strings.ToLower(params[0]))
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
