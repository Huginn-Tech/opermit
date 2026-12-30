package web

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

func (s *server) api(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/status", s.takes(s.apiStatus))
	mux.HandleFunc("GET /api/v1/blocks", s.takes(s.apiBlocks, "limit"))
	mux.HandleFunc("GET /api/v1/operations", s.takes(s.apiList, append(filterNames(), "limit")...))
	mux.HandleFunc("GET /api/v1/operations/{hash}", s.takes(s.apiOp))
	mux.HandleFunc("GET /api/v1/bundles/{hash}", s.takes(s.apiBundle))
	mux.HandleFunc("GET /api/v1/bundler", s.takes(s.apiBundler, "sender", "factory"))
	mux.HandleFunc("GET /api/v1/validation", s.takes(s.apiValidation, "by"))
	mux.HandleFunc("GET /api/v1/reasons", s.takes(s.apiReasons, "limit", "after"))
	mux.HandleFunc("GET /api/v1/accounts", s.takes(s.apiRank("accounts", "account"), "limit", "after"))
	mux.HandleFunc("GET /api/v1/paymasters", s.takes(s.apiRank("paymasters", "paymaster"), "limit", "after"))
	mux.HandleFunc("GET /api/v1/bundlers", s.takes(s.apiRank("bundlers", "bundler"), "limit", "after"))
	mux.HandleFunc("GET /api/v1/entrypoints", s.takes(s.apiRank("entryPoints", "entrypoint"), "limit", "after"))
	mux.HandleFunc("GET /api/v1/factories", s.takes(s.apiRank("factories", "factory"), "limit", "after"))
	mux.HandleFunc("POST /rpc", s.rpc)
	mux.Handle("GET /rpc", http.RedirectHandler("/developers", http.StatusFound)) // opened in a browser
	mux.Handle("GET /api/v1", http.RedirectHandler("/api#rest", http.StatusFound))
	mux.HandleFunc("GET /api/v1/accounts/{address}", s.takes(s.apiAccount))
	mux.HandleFunc("POST /api/v1/accounts/{address}/key", s.takes(s.apiKey))
	// What a browser asks before it lets the page of another site post JSON.
	for _, path := range []string{"/rpc", "/api/v1/accounts/{address}/key"} {
		mux.HandleFunc("OPTIONS "+path, func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", "*")
			h.Set("Access-Control-Allow-Methods", "POST")
			h.Set("Access-Control-Allow-Headers", "Content-Type")
			h.Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

// takes lets a route answer only requests whose parameters it knows. A misspelt
// filter would otherwise return every operation, which looks like a result, and
// of a repeated one only the first value would count.
func (s *server) takes(handler http.HandlerFunc, names ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		for _, name := range slices.Sorted(maps.Keys(q)) {
			if !slices.Contains(names, name) || len(q[name]) > 1 {
				s.invalid(w, name)
				return
			}
		}
		if err != nil {
			s.apiError(w, http.StatusBadRequest, "invalid query")
			return
		}
		handler(w, r)
	}
}

// invalid answers a request with a parameter that is unknown or cannot be read.
func (s *server) invalid(w http.ResponseWriter, parameter string) {
	s.json(w, http.StatusBadRequest, map[string]string{"error": "invalid parameter", "parameter": parameter})
}

func (s *server) json(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *server) apiError(w http.ResponseWriter, code int, message string) {
	s.json(w, code, map[string]string{"error": message})
}

func (s *server) apiFail(w http.ResponseWriter, err error) {
	if refused(err) {
		s.apiError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	if !errors.Is(err, context.Canceled) {
		slog.Error("api", "err", err)
	}
	s.apiError(w, http.StatusServiceUnavailable, "temporarily unavailable")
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
	ValidationGas          int64           `json:"validationGas,omitempty"`
	PaymasterValidationGas int64           `json:"paymasterValidationGas,omitempty"`
	ValidationCalls        []aa.CallStat   `json:"validationCalls,omitempty"`
	Verifier               string          `json:"verifier,omitempty"` // known contract that checked the signature
	Scheme                 string          `json:"scheme,omitempty"`   // signature scheme it accepted
	SignatureBytes         int             `json:"signatureBytes"`
	Call                   *aa.Call        `json:"call,omitempty"`
	TokenTransfers         []transfer      `json:"tokenTransfers,omitempty"`     // the first maxTransfers
	TokenTransferCount     int             `json:"tokenTransferCount,omitempty"` // all of them
	TransactionHash        string          `json:"transactionHash"`
	Index                  int             `json:"index"`
	BundleOperations       int             `json:"bundleOperations"`
	FailedOperation        *int            `json:"failedOperation,omitempty"` // index that the revert of the bundle names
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
			UserOpHash: o.Hash, Outcome: o.Outcome, Reason: o.Reason,
			Sender: o.Sender, Nonce: o.Nonce, EntryPoint: o.EntryPoint, EntryPointVersion: o.Version,
			Paymaster: o.Paymaster, Factory: o.Factory,
			ActualGasUsed: o.GasUsed, ValidationGas: o.ValidationGas,
			PaymasterValidationGas: o.PaymasterValidationGas, SignatureBytes: o.SignatureBytes,
			Verifier: o.Verifier, Scheme: o.Scheme, Call: o.Call,
			TransactionHash: o.TxHash, Index: o.Index, BundleOperations: o.BundleOps, Bundler: o.Bundler,
			BlockNumber: o.Block, BlockTime: o.Time.UTC(), Finalized: o.Block <= finalized,
		}
		if o.GasUsed > 0 {
			out[i].ActualGasCost = o.GasCost
		}
		if o.FailedOp >= 0 {
			out[i].FailedOperation = &ops[i].FailedOp
		}
		if full {
			out[i].ValidationCalls, out[i].UserOperation = o.ValidationCalls, inOrder(o.UserOp)
		}
	}
	return out
}

func (s *server) apiStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	chain, err := s.db.Meta(r.Context(), store.Chain)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	entryPoints, err := cached(r.Context(), &s.cache, "entrypoints", s.db.EntryPoints)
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
		s.invalid(w, "limit")
		return
	}
	st, err := s.status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	blocks, err := s.db.Blocks(r.Context(), st.Head, limit)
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
	f, wrong := filter(q)
	limit, ok := pageSize(q)
	if !ok {
		wrong = "limit"
	}
	if wrong != "" {
		s.invalid(w, wrong)
		return
	}
	st, err := s.status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	ops, st, err := dated(r.Context(), s.filtered(f), st, fmt.Sprintf("api operations %d %q", limit, f), func(ctx context.Context) ([]store.Op, error) {
		return s.db.List(ctx, f, limit)
	})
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
		s.apiError(w, http.StatusBadRequest, "invalid hash")
		return nil, 0
	}
	st, err := s.status(r.Context())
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
		s.apiError(w, http.StatusNotFound, "not found")
	}
	return ops, st.Finalized
}

func (s *server) apiOp(w http.ResponseWriter, r *http.Request) {
	if s.apiPending(w, r) {
		return
	}
	ops, finalized := s.found(w, r, s.db.OpsByHash)
	if len(ops) == 0 {
		return
	}
	out := operations(ops, finalized, true)
	for i, o := range ops {
		moved, err := s.transfers(r.Context(), o)
		if err != nil {
			s.apiFail(w, err)
			return
		}
		out[i].TokenTransfers, out[i].TokenTransferCount = moved.List, moved.Total
	}
	s.json(w, http.StatusOK, map[string]any{"operations": out})
}

func (s *server) apiBundle(w http.ResponseWriter, r *http.Request) {
	ops, finalized := s.found(w, r, s.db.OpsByTx)
	if len(ops) == 0 {
		return
	}
	b := ops[0]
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

// The RPC answers the ERC-4337 methods that read, and hands the others to the
// bundler if there is one.

const (
	maxBody  = maxCalls*maxCall + 64<<10 // bytes, room for a full batch
	bodyTime = 10 * time.Second          // to receive them
	rpcTime  = 30 * time.Second          // to answer, but for a forwarded call that is running then
	maxBatch = 50                        // requests
	maxRead  = 2 << 20                   // bytes of operations and receipts in a batch
)

// rpcStorage is the part of *store.DB the RPC needs.
type rpcStorage interface {
	Meta(ctx context.Context, key string) (string, error)
	EntryPoints(ctx context.Context) ([]string, error)
	OpsByHash(ctx context.Context, hash string) ([]store.Op, error)
	Receipt(ctx context.Context, tx string) (json.RawMessage, error)
	PoolOp(ctx context.Context, hash string) (*store.PoolOp, error)
	Service(ctx context.Context, entryPoint string) (store.Service, error)
}

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (s *server) rpc(w http.ResponseWriter, r *http.Request) {
	conn := http.NewResponseController(w)
	conn.SetReadDeadline(time.Now().Add(bodyTime))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err == nil {
		conn.SetReadDeadline(time.Time{})
	}
	body = bytes.TrimSpace(body)
	ctx, cancel := context.WithTimeout(r.Context(), rpcTime)
	defer cancel()
	c := &caller{addr: clientOf(r)}
	refuse := func(code int, message string) {
		s.json(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": nil, "error": &aa.Rejection{Code: code, Message: message}})
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		refuse(-32600, fmt.Sprintf("the request is larger than %d bytes", maxBody))
	case err != nil || !json.Valid(body):
		refuse(-32700, "parse error")
	case body[0] != '[':
		if a := s.answer(ctx, c, body); a != nil {
			s.json(w, http.StatusOK, a)
		} else {
			noAnswer(w)
		}
	default:
		var batch []json.RawMessage
		if json.Unmarshal(body, &batch); len(batch) == 0 || len(batch) > maxBatch {
			refuse(-32600, fmt.Sprintf("expected 1 to %d requests", maxBatch))
			return
		}
		var out []map[string]any
		for _, q := range batch {
			if a := s.answer(ctx, c, q); a != nil {
				out = append(out, a)
			}
		}
		if out == nil {
			noAnswer(w)
			return
		}
		s.json(w, http.StatusOK, out)
	}
}

func noAnswer(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(http.StatusNoContent)
}

// answer returns nil for a notification, a request without an id. It is not
// carried out either: no method here is of use to a client that learns nothing.
func (s *server) answer(ctx context.Context, c *caller, raw json.RawMessage) map[string]any {
	var q rpcRequest
	if json.Unmarshal(raw, &q) != nil || q.Method == "" {
		return map[string]any{"jsonrpc": "2.0", "id": nil, "error": &aa.Rejection{Code: -32600, Message: "invalid request"}}
	}
	if len(q.ID) == 0 {
		return nil
	}
	res := map[string]any{"jsonrpc": "2.0", "id": q.ID}
	result, err := s.call(ctx, c, q)
	switch e := err.(type) {
	case nil:
		res["result"] = result
	case *aa.Rejection:
		res["error"] = e
	default:
		slog.Error("rpc", "method", q.Method, "err", err)
		res["error"] = &aa.Rejection{Code: -32603, Message: "temporarily unavailable, try again shortly"}
	}
	return res
}

func (s *server) call(ctx context.Context, c *caller, q rpcRequest) (any, error) {
	methods := "eth_chainId, eth_supportedEntryPoints, eth_getUserOperationByHash and eth_getUserOperationReceipt"
	if s.bundler != nil {
		switch q.Method {
		case "eth_sendUserOperation", "eth_estimateUserOperationGas", "opermit_simulateUserOperation", "pm_getPaymasterStubData":
			return s.bundler.forward(ctx, c, q)
		case "pm_getPaymasterData":
			return s.bundler.approve(ctx, c, q)
		case "pimlico_getUserOperationGasPrice":
			return s.gasPrice(ctx)
		case "eth_supportedEntryPoints":
			return []string{entryPoint}, nil
		}
		if status, err := s.bundlerStatus(ctx); err == nil && status.Sponsorship != nil {
			methods = "pm_getPaymasterStubData, pm_getPaymasterData, " + methods
		}
		methods = "eth_sendUserOperation, eth_estimateUserOperationGas, opermit_simulateUserOperation, pimlico_getUserOperationGasPrice, " + methods
	}
	switch q.Method {
	case "eth_chainId":
		return s.rpcDB.Meta(ctx, store.Chain)
	case "eth_supportedEntryPoints":
		return cached(ctx, &s.cache, "entrypoints", s.rpcDB.EntryPoints)
	case "eth_getUserOperationByHash", "eth_getUserOperationReceipt":
		return s.byHash(ctx, c, q)
	}
	return nil, &aa.Rejection{Code: -32601, Message: "method not available: this endpoint serves " + methods}
}

// byHash returns an operation or its receipt.
func (s *server) byHash(ctx context.Context, c *caller, q rpcRequest) (any, error) {
	var params []any
	json.Unmarshal(q.Params, &params)
	hash := ""
	if n := len(params); n == 1 || n == 2 && q.Method == "eth_getUserOperationReceipt" { // some clients add a block tag
		given, _ := params[0].(string)
		hash = strings.ToLower(given)
	}
	if !isHash.MatchString(hash) {
		return nil, &aa.Rejection{Code: -32602, Message: "missing/invalid userOpHash: expected 32 bytes in hex"}
	}
	tooMuch := &aa.Rejection{Code: -32600, Message: fmt.Sprintf("the batch returns more than %d bytes, ask for the rest in another", maxRead)}
	if c.read > maxRead {
		return nil, tooMuch
	}
	first := c.read == 0
	ops, err := s.rpcDB.OpsByHash(ctx, hash)
	if err != nil {
		return nil, err
	}
	for _, o := range ops {
		c.read += len(o.UserOp)
	}
	// An operation that only ever appeared in reverted bundles was never
	// included, so it has no receipt. A hash that does not follow the standard
	// formula proves nothing: any contract can emit the hash of an operation
	// that never ran.
	if len(ops) == 0 || !ops[0].Standard || ops[0].Outcome == aa.Reverted {
		if s.bundler == nil {
			return nil, nil
		}
		if q.Method == "eth_getUserOperationByHash" {
			return s.sent(ctx, hash)
		}
		return nil, s.gaveUp(ctx, hash)
	}
	o := ops[0]
	if q.Method == "eth_getUserOperationByHash" {
		return map[string]any{
			"userOperation": inOrder(o.UserOp), "entryPoint": aa.Checksum(o.EntryPoint),
			"blockNumber": quantity(o.Block), "blockHash": o.BlockHash, "transactionHash": o.TxHash,
		}, nil
	}
	if o.Outcome == aa.NotExecuted { // no event, so nothing a receipt could say
		return nil, nil
	}

	receipt, err := s.rpcDB.Receipt(ctx, o.TxHash)
	if err != nil {
		return nil, err
	}
	if string(receipt) == "null" {
		return nil, &aa.Rejection{Code: -32002, Message: "the receipt of this transaction is too large to serve", Data: map[string]string{"transactionHash": o.TxHash}}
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
	c.read += len(receipt)
	entries := make([]eth.Log, len(logs))
	for i, l := range logs { // returned on their own as well
		c.read += len(l)
		json.Unmarshal(l, &entries[i])
	}
	if c.read > maxRead && !first { // one reply alone may be a little larger
		return nil, tooMuch
	}
	nonce, _ := new(big.Int).SetString(o.Nonce, 10)
	cost, _ := new(big.Int).SetString(o.GasCost, 10)
	return map[string]any{
		"userOpHash": o.Hash, "entryPoint": aa.Checksum(o.EntryPoint), "sender": o.Sender,
		"nonce": "0x" + nonce.Text(16), "actualGasCost": "0x" + cost.Text(16),
		"actualGasUsed": quantity(o.GasUsed), "success": o.Outcome == aa.Success,
		"logs": logs, "receipt": receipt,
		// Some clients cannot read a receipt without these two.
		"paymaster": cmp.Or(o.Paymaster, "0x"+strings.Repeat("0", 40)),
		"reason":    eth.Hex(aa.RevertData(o.EntryPoint, o.Hash, entries)),
	}, nil
}

// sent returns an operation the bundler has sent and the index has yet to see.
// The rest of the pool is not shown: somebody else could get a pending
// operation included first, and the bundler would pay for a reverted bundle.
func (s *server) sent(ctx context.Context, hash string) (any, error) {
	o, err := s.rpcDB.PoolOp(ctx, hash)
	if err != nil || o == nil || o.State != store.Sent && o.State != store.Included {
		return nil, err
	}
	return map[string]any{
		"userOperation": inOrder(o.UserOp), "entryPoint": entryPoint,
		"blockNumber": nil, "blockHash": nil, "transactionHash": nil,
	}, nil
}

// gaveUp returns the error for the receipt of an operation that the bundler
// dropped, or nil. With null a client would wait for it until its own timeout.
// At first it is null: another bundle may have included the operation, and the
// index has yet to see it.
func (s *server) gaveUp(ctx context.Context, hash string) error {
	o, err := s.rpcDB.PoolOp(ctx, hash)
	if err != nil || o == nil || o.State != store.Dropped && o.State != store.Failed || time.Since(o.Updated) < 10*time.Second {
		return err
	}
	return &aa.Rejection{Code: -32001, Message: "the bundler dropped the operation: " + cmp.Or(o.Reason, "its bundle reverted")}
}

func quantity(n int64) string { return "0x" + strconv.FormatInt(n, 16) }
