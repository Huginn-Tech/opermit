package web

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The API page describes every endpoint in api.html and shows a request for
// each with its answer. The answers are not written down anywhere: the API
// itself is asked, with records of the index that show something.

// apiRequest is one example. Base is left out of what is kept: it comes from the
// visitor's Host header.
type apiRequest struct {
	Path   string
	Body   string // of a POST, JSON
	Answer string // JSON, empty when there is none to show
	Op     *store.Op
	Base   string
}

func (q apiRequest) URL() string { return q.Base + q.Path }

// Curl is the request as a command. A body has a line for each field.
func (q apiRequest) Curl() string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	if q.Body == "" {
		if strings.ContainsAny(q.Path, "?&") {
			return "curl " + quote(q.URL())
		}
		return "curl " + q.URL()
	}
	return "curl " + q.URL() + " \\\n  -H 'content-type: application/json' -d " + quote(indent(q.Body))
}

func (q apiRequest) Shown() template.HTML { return cutBytes(q.Curl()) }

var (
	jsonKey  = regexp.MustCompile(`(?m)^( *)(&#34;[\w$]+&#34;:)`)
	manyHex  = regexp.MustCompile(`"(0x[0-9a-f]{64})[0-9a-f]{86,}"`)
	maxShown = 64 << 10 // bytes of an answer: a receipt can be far larger
)

// JSON is the answer with quiet names.
func (q apiRequest) JSON() template.HTML {
	return template.HTML(jsonKey.ReplaceAllString(escaped(q.Answer), `$1<span class="k">$2</span>`))
}

func indent(text string) string {
	var b bytes.Buffer
	if json.Indent(&b, []byte(text), "", "  ") != nil {
		return text
	}
	return b.String()
}

// recorder keeps what a handler writes.
type recorder struct {
	bytes.Buffer
	header http.Header
	code   int
}

func (r *recorder) Header() http.Header  { return r.header }
func (r *recorder) WriteHeader(code int) { r.code = code }

// ask fills in the answer the API gives to a request now. Anything but a
// result is left out: the page describes the errors in a list.
func (s *server) ask(ctx context.Context, q apiRequest) apiRequest {
	mux := http.NewServeMux()
	s.api(mux)
	method := http.MethodGet
	if q.Body != "" {
		method = http.MethodPost
	}
	r, err := http.NewRequestWithContext(ctx, method, q.Path, strings.NewReader(q.Body))
	if err != nil {
		return q
	}
	w := &recorder{header: http.Header{}, code: http.StatusOK}
	mux.ServeHTTP(w, r)
	var failed struct{ Error json.RawMessage }
	json.Unmarshal(w.Bytes(), &failed)
	text := manyHex.ReplaceAllString(indent(strings.TrimSpace(w.String())), `"$1…"`)
	if w.code == http.StatusOK && failed.Error == nil && len(text) <= maxShown {
		q.Answer = text
	}
	return q
}

func call4337(method string, params ...any) apiRequest {
	if params == nil {
		params = []any{}
	}
	b, _ := json.Marshal(struct {
		Version string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  []any  `json:"params"`
	}{"2.0", 1, method, params})
	return apiRequest{Path: "/rpc", Body: string(b)}
}

func (s *server) apiPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	kept, err := kept(ctx, &s.cache, status, "examples", s.examples)
	if err != nil {
		s.fail(w, err)
		return
	}
	examples := maps.Clone(kept)
	if s.bundler != nil {
		maps.Copy(examples, s.runs(ctx))
	}
	for name, q := range examples {
		q.Base = "https://" + r.Host
		examples[name] = q
	}
	s.render(w, r, http.StatusOK, "api", page{
		Title: "API · Opermit", Heading: "Developers", Menu: "Developers", Tab: "API", Bare: true, Status: status,
		Description: "Bundler and REST methods of Opermit with parameters and example responses.",
		Data:        apiData{examples, limits(), s.bundlerAddress(ctx)},
	})
}

// bundlerAddress is the wallet that sends the bundles.
func (s *server) bundlerAddress(ctx context.Context) string {
	if s.bundler != nil {
		if status, err := s.bundlerStatus(ctx); err == nil {
			return status.Address
		}
	}
	return aa.Opermit
}

type apiData struct {
	Examples map[string]apiRequest
	Limits   map[string]int
	Bundler  string
}

// apiGroup is a card of the API page, as the map beside it lists it.
type apiGroup struct {
	ID, Name string
	Methods  [][2]string // name in the page's address, and in the text
}

func apiGroups(bundler bool) []apiGroup {
	groups := []apiGroup{
		{"bundler", "Bundler API", [][2]string{
			{"eth_sendUserOperation"}, {"eth_estimateUserOperationGas"}, {"opermit_simulateUserOperation"}, {"pimlico_getUserOperationGasPrice"},
			{"pm_getPaymasterStubData"}, {"pm_getPaymasterData"},
		}},
		{"rpc", "RPC", [][2]string{
			{"eth_getUserOperationReceipt"}, {"eth_getUserOperationByHash"}, {"eth_supportedEntryPoints"}, {"eth_chainId"},
		}},
		{"rest", "REST API", [][2]string{
			{"operations", "/operations"}, {"operation", "/operations/{userOpHash}"}, {"bundle", "/bundles/{transactionHash}"},
			{"account", "/accounts/{address}"}, {"key", "/accounts/{address}/key"}, {"validation", "/validation"}, {"lists", "/{list}"},
			{"reasons", "/reasons"}, {"blocks", "/blocks"}, {"limits", "/bundler"}, {"status", "/status"},
		}},
		{"fields", "Fields", nil}, {"errors", "Errors", nil},
	}
	for _, g := range groups[:2] {
		for i := range g.Methods {
			g.Methods[i][1] = g.Methods[i][0]
		}
	}
	if bundler { // one card, first the methods that send
		groups[0].Methods = append(groups[0].Methods, groups[1].Methods...)
		groups = slices.Delete(groups, 1, 2)
	} else {
		groups = groups[1:]
		groups[1].Methods = slices.DeleteFunc(groups[1].Methods, func(m [2]string) bool { return m[0] == "key" || m[0] == "limits" })
	}
	return groups
}

// limits are what the bundler takes, and how many reads one client may run at
// once. How many a second is for the proxy to limit, see docs/self-hosting.md.
func limits() map[string]int {
	return map[string]int{
		"bytes": bundle.MaxOpSize, "validation": bundle.MaxValidationGas, "shared": sharedLimit, "transaction": bundle.MaxTransactionGas,
		"sender": bundle.MaxPerSender, "entity": bundle.MaxPerEntity, "own": bundle.MaxOwn, "minutes": int(bundle.PoolLife.Minutes()),
		"sends": clientBudget / sendCost, "estimates": clientBudget / estimateCost, "calls": maxCalls, "atOnce": clientCalls, "batch": maxBatch, "reads": clientLoads,
		"sponsored": bundle.SponsorOps, "clientSponsored": clientApprovals, "newAccounts": clientNewAccounts,
		"approval": int(bundle.SponsorLife.Minutes()), "sponsoredGas": bundle.MaxSponsorGas, "key": account.PublicKeySize,
	}
}

// examples asks every endpoint once.
func (s *server) examples(ctx context.Context) (map[string]apiRequest, error) {
	newest := func(f store.Filter) (*store.Op, error) {
		ops, err := s.db.List(ctx, f, 1)
		if err != nil || len(ops) == 0 {
			return nil, err
		}
		return &ops[0], nil
	}
	op, err := newest(store.Filter{Outcome: aa.Success, EntryPoint: bundle.EntryPoint, Scheme: store.AnyScheme})
	if err == nil && op == nil {
		op, err = newest(store.Filter{Outcome: aa.Success, EntryPoint: bundle.EntryPoint})
	}
	if err != nil {
		return nil, err
	}
	out := map[string]apiRequest{
		"operations": {Path: "/api/v1/operations?outcome=failed&limit=1"},
		"blocks":     {Path: "/api/v1/blocks?limit=2"},
		"validation": {Path: "/api/v1/validation?by=scheme"},
		"list":       {Path: "/api/v1/paymasters?limit=1"},
		"reasons":    {Path: "/api/v1/reasons?limit=1"},
		"status":     {Path: "/api/v1/status"},
		"points":     call4337("eth_supportedEntryPoints"),
		"chain":      call4337("eth_chainId"),
	}
	if s.bundler != nil {
		out["bundler"] = apiRequest{Path: "/api/v1/bundler"}
		out["price"] = call4337("pimlico_getUserOperationGasPrice")
	}
	if op != nil {
		out["operation"] = apiRequest{Path: "/api/v1/operations/" + op.Hash}
		out["bundle"] = apiRequest{Path: "/api/v1/bundles/" + op.TxHash}
		out["account"] = apiRequest{Path: "/api/v1/accounts/" + op.Sender}
		out["receipt"] = call4337("eth_getUserOperationReceipt", op.Hash)
		out["byHash"] = call4337("eth_getUserOperationByHash", op.Hash)
	}
	if op != nil && s.bundler != nil {
		// A new key every time, so what the account answers is that another signs.
		key, err := account.NewKey(false)
		if err != nil {
			return nil, err
		}
		out["key"] = apiRequest{Path: "/api/v1/accounts/" + op.Sender + "/key", Body: `{"publicKey":"` + eth.Hex(key.Public()) + `"}`}
	}
	for name, q := range out {
		out[name] = s.ask(ctx, q)
	}
	if s.bundler == nil {
		return out, nil
	}
	// A send cannot be repeated, and an approval takes from the day's budget.
	// The answer of a send is known: the hash of the operation.
	sent, err := s.lastSent(ctx)
	if err != nil || sent == nil {
		return out, err
	}
	q := call4337("eth_sendUserOperation", inOrder(sent.UserOp), entryPoint)
	q.Answer, q.Op = indent(`{"id":1,"jsonrpc":"2.0","result":"`+sent.Hash+`"}`), sent
	out["send"] = q
	bundler, err := s.bundlerStatus(ctx)
	if err != nil || bundler.Sponsorship == nil {
		return out, nil // the page describes the methods without an example
	}
	return out, s.sponsored(ctx, out, *sent, bundler.Sponsorship)
}

// sponsored adds the requests to the sponsor: for the latest operation it paid
// for, or until there is one for another. They have the fees it takes now.
func (s *server) sponsored(ctx context.Context, out map[string]apiRequest, op store.Op, by *bundle.Sponsorship) error {
	paid, err := s.toCopy(ctx, store.Filter{Outcome: aa.Success, EntryPoint: bundle.EntryPoint, Paymaster: by.Paymaster})
	if err != nil {
		return err
	}
	if paid != nil {
		op = *paid
	}
	var fields map[string]string
	if err := json.Unmarshal(op.UserOp, &fields); err != nil {
		return err
	}
	chain, none := quantity(chainID), map[string]any{}
	out["stub"] = s.ask(ctx, call4337("pm_getPaymasterStubData",
		writeOp(map[string]string{"sender": fields["sender"], "nonce": fields["nonce"], "callData": fields["callData"]}), entryPoint, chain, none))
	maps.DeleteFunc(fields, func(name, _ string) bool { return name == "signature" || strings.HasPrefix(name, "paymaster") })
	fields["maxFeePerGas"], fields["maxPriorityFeePerGas"] = feesHex(by.Fees)
	out["approval"] = call4337("pm_getPaymasterData", writeOp(fields), entryPoint, chain, none)
	return nil
}

func feesHex(f bundle.Fees) (highest, tip string) {
	a, _ := strconv.ParseInt(f.Max, 10, 64)
	b, _ := strconv.ParseInt(f.Tip, 10, 64)
	return quantity(a), quantity(b)
}

// starter is an account that anybody can estimate gas for without its key.
type starter struct {
	Sender    string `json:"sender"`
	Nonce     string `json:"nonce"`
	CallData  string `json:"callData"`
	Signature string `json:"signature"`
}

// starter prefers an account with an ML-DSA-44 key. The key of the nonce comes
// from the hash of its last operation, so an operation with it brings a new one.
func (s *server) starter(ctx context.Context) (*starter, error) {
	for _, made := range []struct {
		factory string
		bytes   int // of its signatures
	}{{account.Factory, len(account.Placeholder)}, {aa.SimpleFactory, 65}} {
		ops, err := s.db.List(ctx, store.Filter{Factory: made.factory, EntryPoint: bundle.EntryPoint, Outcome: aa.Success}, 1)
		if err != nil {
			return nil, err
		}
		if len(ops) > 0 {
			if ops, err = s.db.List(ctx, store.Filter{Sender: ops[0].Sender, EntryPoint: bundle.EntryPoint, Outcome: store.Included}, 1); err != nil {
				return nil, err
			}
		}
		if len(ops) > 0 && ops[0].SignatureBytes == made.bytes {
			key := strings.TrimLeft(ops[0].Hash[2:18], "0")
			return &starter{ops[0].Sender, "0x" + key + strings.Repeat("0", 16), "0x", eth.Hex(bundle.Placeholder(made.bytes))}, nil
		}
	}
	return nil, nil
}

const maxCommand = 16 << 10 // of the fields of an operation

const (
	runKept = 10 * time.Minute // answers or none: they hardly change
	runWait = 2 * time.Second  // then the page comes without them
)

// runs are the examples that the bundler runs on the chain, asked as a visitor
// would. They take it a moment, so the page does not wait for them long.
func (s *server) runs(ctx context.Context) map[string]apiRequest {
	done := make(chan map[string]apiRequest, 1)
	go func(ctx context.Context) {
		out, err := lookup(ctx, &s.cache, "example runs", runKept, s.run)
		if err != nil {
			slog.Warn("example", "err", err)
		}
		done <- out
	}(context.WithoutCancel(ctx))
	select {
	case out := <-done:
		return out
	case <-time.After(runWait):
		return nil
	}
}

func (s *server) run(ctx context.Context) (map[string]apiRequest, error) {
	out := map[string]apiRequest{}
	op, err := s.starter(ctx)
	if err != nil {
		return nil, err
	}
	if op != nil {
		out["estimate"] = s.ask(ctx, call4337("eth_estimateUserOperationGas", op, entryPoint))
	}
	sent, err := s.lastSent(ctx)
	if err != nil {
		return nil, err
	}
	if sent != nil {
		// On the block before its own the nonce is still free.
		out["simulate"] = s.ask(ctx, call4337("opermit_simulateUserOperation", inOrder(sent.UserOp), entryPoint, quantity(sent.Block-1)))
	}
	return out, nil
}

// lastSent is the latest operation that this bundler sent, with its fields.
func (s *server) lastSent(ctx context.Context) (*store.Op, error) {
	return s.toCopy(ctx, store.Filter{Outcome: aa.Success, EntryPoint: bundle.EntryPoint, Bundler: s.bundlerAddress(ctx)})
}

// toCopy returns the latest operation of a filter with its fields, or nil. It
// passes over those that bring a key: some systems have no room for one in a
// command.
func (s *server) toCopy(ctx context.Context, f store.Filter) (*store.Op, error) {
	ops, err := s.db.List(ctx, f, 25)
	if err != nil {
		return nil, err
	}
	for _, o := range ops {
		full, err := s.db.OpAt(ctx, o.TxHash, int32(o.Index))
		if err != nil {
			return nil, err
		}
		if len(full) > 0 && len(full[0].UserOp) < maxCommand {
			return &full[0], nil
		}
	}
	return nil, nil
}
