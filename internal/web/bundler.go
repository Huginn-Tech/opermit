package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// entryPoint is bundle.EntryPoint as EIP-55 writes it.
var entryPoint = aa.Checksum(bundle.EntryPoint)

// limitExceeded is EIP-1474's code for a client that has to wait. Clients take
// aa.Throttled for the paymaster's fault.
const limitExceeded = -32005

// Limits on the calls that go to the bundler, which itself has none.
const (
	maxRunning  = 2  // calls of a kind at a time
	maxWaiting  = 38 // calls until one of those is done
	clientCalls = 4  // of one client, running or waiting: a page asks for several things at once

	// What a call takes from its client's budget: about the simulations it can
	// make the node run.
	estimateCost = 5
	sendCost     = 2
	sponsorCost  = 1

	clientBudget = 120    // a minute
	maxClients   = 10_000 // with a budget in one minute

	maxCalls = 5                // in one batch
	maxCall  = 64 << 10         // bytes, as much as the bundler reads
	maxReply = 64 << 10         // bytes
	callTime = 20 * time.Second // the bundler gives up after 15
	turnTime = 20 * time.Second // in line for a call

	// What the sponsor approves for one client in a day.
	clientApprovals   = 100
	clientNewAccounts = 20
)

// bundler forwards calls to the listener of the bundle process.
type bundler struct {
	url    string
	client *http.Client

	// Apart, so that clients who only estimate cannot hold up a send or an approval.
	sends, sponsors, estimates queue

	mu     sync.Mutex
	minute time.Time            // when the present minute began
	spent  map[netip.Prefix]int // in it, by client
	active map[netip.Prefix]int // calls running or waiting, by client

	day      time.Time                   // when the present day of approvals began
	approved map[netip.Prefix]*approvals // by household
}

// approvals is what the sponsor approved for one client.
type approvals struct {
	count       int
	newAccounts map[string]int // approvals for each
}

// household is the client a day's approvals are counted for: an IPv6 /48, since
// tunnels give 65,536 networks of 64 bits to one person for nothing.
func household(client netip.Prefix) netip.Prefix {
	if client.Addr().Is6() {
		client, _ = client.Addr().Prefix(48)
	}
	return client
}

type queue struct {
	places chan struct{} // one for each call running or waiting
	slots  chan struct{} // one for each call running
}

func newQueue() queue {
	return queue{make(chan struct{}, maxRunning+maxWaiting), make(chan struct{}, maxRunning)}
}

func newBundler(url string) *bundler {
	return &bundler{
		url:       url,
		client:    &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 100}},
		sends:     newQueue(),
		sponsors:  newQueue(),
		estimates: newQueue(),
		active:    map[netip.Prefix]int{},
	}
}

// caller is the client behind one HTTP request.
type caller struct {
	addr  netip.Prefix
	calls int // of this request that were for the bundler
	read  int // bytes of operations and receipts, for this request
}

// clientOf returns the address a request comes from, or its /64 for IPv6. The
// last X-Forwarded-For entry is believed only from a peer on a loopback or
// private address, which is a reverse proxy of ours and wrote that entry.
func clientOf(r *http.Request) netip.Prefix {
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	addr := peer.Addr().Unmap()
	if f := strings.Join(r.Header.Values("X-Forwarded-For"), ","); f != "" && (addr.IsLoopback() || addr.IsPrivate()) {
		if a, err := netip.ParseAddr(strings.TrimSpace(f[strings.LastIndexByte(f, ',')+1:])); err == nil {
			addr = a.Unmap()
		}
	}
	bits := 32
	if addr.Is6() {
		bits = 64
	}
	p, _ := addr.Prefix(bits)
	return p
}

// forward sends one call to the bundler and returns its result or its error.
func (b *bundler) forward(ctx context.Context, c *caller, q rpcRequest) (json.RawMessage, error) {
	if c.calls++; c.calls > maxCalls {
		return nil, &aa.Rejection{Code: -32600, Message: fmt.Sprintf("a batch may hold at most %d calls for the bundler", maxCalls)}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": q.Method, "params": q.Params})
	if err != nil {
		return nil, err
	}
	if len(body) > maxCall {
		return nil, &aa.Rejection{Code: aa.InvalidFields, Message: fmt.Sprintf("the call is larger than %d bytes", maxCall)}
	}

	line, cost := b.estimates, estimateCost
	switch q.Method {
	case "eth_sendUserOperation":
		line, cost = b.sends, sendCost
	case "pm_getPaymasterStubData", "pm_getPaymasterData":
		line, cost = b.sponsors, sponsorCost
	}
	done, err := b.turn(ctx, c.addr, line, cost)
	if err != nil {
		return nil, err
	}
	defer done()

	// A client that hangs up does not free the slot: the node may still be at
	// work on its call.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := b.client.Do(req)
	if err != nil { // as while it is started again
		slog.Error("rpc", "method", q.Method, "err", err)
		return nil, &aa.Rejection{Code: -32603, Message: "the bundler does not respond, try again shortly"}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	if err != nil {
		return nil, err
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *aa.Rejection   `json:"error"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, fmt.Errorf("reply of the bundler: %w", err)
	}
	if reply.Error != nil {
		return nil, reply.Error
	}
	if len(reply.Result) == 0 {
		return nil, errors.New("the bundler answered neither a result nor an error")
	}
	return reply.Result, nil
}

// turn waits for a slot in a line and takes cost from the client's budget. The
// caller has to give the slot back with done.
func (b *bundler) turn(ctx context.Context, client netip.Prefix, line queue, cost int) (done func(), err error) {
	busy := &aa.Rejection{Code: limitExceeded, Message: "the bundler is busy, try again shortly"}
	if ctx.Err() != nil { // the select on a free slot below might not notice
		return nil, busy
	}
	select {
	case line.places <- struct{}{}:
	default:
		return nil, busy
	}
	if err := b.enter(client, cost); err != nil {
		<-line.places
		return nil, err
	}
	leave := func() {
		b.leave(client)
		<-line.places
	}
	select {
	case line.slots <- struct{}{}:
		return func() { <-line.slots; leave() }, nil
	case <-ctx.Done():
	case <-time.After(turnTime):
	}
	leave()
	return nil, busy
}

// approve forwards a call for the sponsor's approval unless its client has had
// enough of them today.
func (b *bundler) approve(ctx context.Context, c *caller, q rpcRequest) (json.RawMessage, error) {
	var params []json.RawMessage
	var op map[string]json.RawMessage // as the bundler reads it, with the case of the names
	var account string
	if json.Unmarshal(q.Params, &params) == nil && len(params) > 0 && json.Unmarshal(params[0], &op) == nil {
		if f := string(op["factory"]); f != "" && f != "null" && f != `"0x"` {
			account = strings.ToLower(string(op["sender"]))
		}
	}
	giveBack, err := b.count(household(c.addr), account)
	if err != nil {
		return nil, err
	}
	res, err := b.forward(ctx, c, q)
	if err != nil {
		giveBack()
	}
	return res, err
}

// count takes an approval from what a client gets in a day, or says why there
// is none left. account is the one its operation creates, or empty.
func (b *bundler) count(client netip.Prefix, account string) (giveBack func(), err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := time.Now(); now.Sub(b.day) >= 24*time.Hour {
		b.day, b.approved = now, map[netip.Prefix]*approvals{}
	}
	a := b.approved[client]
	if a == nil {
		a = &approvals{newAccounts: map[string]int{}}
		if len(b.approved) >= maxClients { // the one that had least makes room
			var least netip.Prefix
			for c, had := range b.approved {
				if of := b.approved[least]; of == nil || had.count < of.count {
					least = c
				}
			}
			delete(b.approved, least)
		}
		b.approved[client] = a
	}
	switch {
	case a.count >= clientApprovals:
		return nil, &aa.Rejection{Code: aa.Throttled, Message: fmt.Sprintf("at most %d sponsored operations a day from one IP address, more within 24 hours", clientApprovals)}
	case account != "" && a.newAccounts[account] == 0 && len(a.newAccounts) >= clientNewAccounts:
		return nil, &aa.Rejection{Code: aa.Throttled, Message: fmt.Sprintf("at most %d sponsored new accounts a day from one IP address, more within 24 hours", clientNewAccounts)}
	}
	a.count++
	if account != "" {
		a.newAccounts[account]++
	}
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		a.count--
		if a.newAccounts[account]--; a.newAccounts[account] <= 0 {
			delete(a.newAccounts, account)
		}
		if a.count == 0 && b.approved[client] == a {
			delete(b.approved, client)
		}
	}, nil
}

// get reads what the bundler says about itself under a path.
func (b *bundler) get(ctx context.Context, path string, v any) error {
	return b.ask(ctx, http.MethodGet, path, nil, v)
}

func (b *bundler) ask(ctx context.Context, method, path string, body []byte, v any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(b.url, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := b.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", path, res.Status)
	}
	return json.NewDecoder(io.LimitReader(res.Body, maxReply)).Decode(v)
}

// bundlerStatus returns the bundler's address, the fees it takes now and what
// it sponsors. There must be a bundler.
func (s *server) bundlerStatus(ctx context.Context) (*bundle.Status, error) {
	return cached(ctx, &s.cache, "bundler status", func(ctx context.Context) (*bundle.Status, error) {
		status := &bundle.Status{}
		return status, s.bundler.get(ctx, "/status", status)
	})
}

// gasPrice answers the method that many ERC-4337 clients ask for their fees:
// the least the bundler takes, with room for the price to rise until the send.
func (s *server) gasPrice(ctx context.Context) (map[string]map[string]string, error) {
	status, err := s.bundlerStatus(ctx)
	if err != nil {
		return nil, err
	}
	highest, _ := strconv.ParseInt(status.Fees.Max, 10, 64)
	tip, _ := strconv.ParseInt(status.Fees.Tip, 10, 64)
	prices := map[string]map[string]string{}
	for speed, percent := range map[string]int64{"slow": 110, "standard": 125, "fast": 150} {
		raise := func(v int64) string { return quantity((v*percent + 99) / 100) }
		prices[speed] = map[string]string{"maxFeePerGas": raise(highest), "maxPriorityFeePerGas": raise(tip)}
	}
	return prices, nil
}

// service is what the bundler did in the last day.
func (s *server) service(ctx context.Context) (store.Service, error) {
	return lookup(ctx, &s.cache, "service", time.Minute, func(ctx context.Context) (store.Service, error) { return s.rpcDB.Service(ctx, bundle.EntryPoint) })
}

// sponsorDecision says whether the operations of an account would be sponsored
// now. The factory is for one that does not exist yet, or empty.
func (s *server) sponsorDecision(ctx context.Context, sender, factory string) (*bundle.SponsorDecision, error) {
	d := &bundle.SponsorDecision{}
	return d, s.bundler.get(ctx, "/sponsorship/"+sender+"?factory="+factory, d)
}

// apiBundler serves the bundler's limits, its fees and its sponsorship, and
// with ?sender= whether that account is sponsored.
func (s *server) apiBundler(w http.ResponseWriter, r *http.Request) {
	if s.bundler == nil {
		s.apiError(w, http.StatusNotFound, "bundler not available")
		return
	}
	status, err := s.bundlerStatus(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	out := map[string]any{
		"entryPoint": entryPoint,
		"address":    status.Address,
		"fees":       status.Fees,
		"limits": map[string]int{
			"operationBytes":        bundle.MaxOpSize,
			"verificationGas":       bundle.MaxValidationGas,
			"transactionGas":        bundle.MaxTransactionGas,
			"operationsPerBundle":   bundle.MaxBundle,
			"pendingPerSender":      bundle.MaxPerSender,
			"pendingPerStaked":      bundle.MaxPerStaked,
			"pendingPerFactory":     bundle.MaxPerEntity,
			"pendingPerPaymaster":   bundle.MaxPerEntity,
			"pendingPerOwn":         bundle.MaxOwn,
			"poolSeconds":           int(bundle.PoolLife.Seconds()),
			"clientBudgetPerMinute": clientBudget,
			"estimateCost":          estimateCost,
			"sendCost":              sendCost,
		},
	}
	service, err := s.service(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	if service.Shows() {
		out["lastDay"] = map[string]int{"operations": service.Ops, "medianSecondsToBlock": service.Median}
	}
	if status.Paused != "" {
		out["paused"] = status.Paused
	}
	if sp := status.Sponsorship; sp != nil {
		out["sponsorship"] = map[string]any{
			"paymaster":      sp.Paymaster,
			"fees":           sp.Fees,
			"dailyBudget":    sp.Budget,
			"remainingToday": sp.Left,
			"limits": map[string]int{
				"transactionGas":            bundle.MaxSponsorGas,
				"operationsPerAccountDaily": bundle.SponsorOps,
				"operationsPerClientDaily":  clientApprovals,
				"newAccountsPerClientDaily": clientNewAccounts,
				"approvalSeconds":           int(bundle.SponsorLife.Seconds()),
			},
		}
	}
	if q := r.URL.Query(); q.Has("sender") || q.Has("factory") {
		if q.Get("sender") == "" {
			s.apiError(w, http.StatusBadRequest, "sender is missing")
			return
		}
		sender, factory := strings.ToLower(q.Get("sender")), strings.ToLower(q.Get("factory"))
		if !isAddress.MatchString(sender) || factory != "" && !isAddress.MatchString(factory) {
			s.apiError(w, http.StatusBadRequest, "sender and factory must be addresses")
			return
		}
		client := clientOf(r)
		if err := s.bundler.enter(client, sponsorCost); err != nil {
			s.apiError(w, http.StatusTooManyRequests, err.Error())
			return
		}
		defer s.bundler.leave(client)
		if out["account"], err = s.sponsorDecision(r.Context(), sender, factory); err != nil {
			s.apiFail(w, err)
			return
		}
	}
	s.json(w, http.StatusOK, out)
}

// pending returns where an operation stands that the bundler accepted, until
// the index can show it, or nil. The fields stay out: somebody else could get
// it included with them first, and the bundler would pay for a reverted bundle.
// The addresses of the account and of the paymaster are not enough for that.
func (s *server) pending(ctx context.Context, hash string) (*store.PoolOp, error) {
	o, err := s.rpcDB.PoolOp(ctx, hash)
	if err != nil || o == nil {
		return nil, err
	}
	ops, err := s.rpcDB.OpsByHash(ctx, hash)
	if err != nil {
		return nil, err
	}
	live := o.State == store.Pending || o.State == store.Sent
	if slices.ContainsFunc(ops, func(i store.Op) bool {
		// Any other EntryPoint could emit the hash of an operation it never ran.
		return i.EntryPoint == bundle.EntryPoint && !(live && i.Outcome == aa.Reverted)
	}) {
		return nil, nil
	}
	return &store.PoolOp{
		Hash: o.Hash, Sender: o.Sender, Paymaster: o.Paymaster, State: o.State, Reason: o.Reason, Received: o.Received, Updated: o.Updated,
	}, nil
}

// apiPending answers for such an operation in the REST API and reports whether
// it did.
func (s *server) apiPending(w http.ResponseWriter, r *http.Request) bool {
	hash := strings.ToLower(r.PathValue("hash"))
	if !isHash.MatchString(hash) {
		return false
	}
	o, err := s.pending(r.Context(), hash)
	if err != nil {
		s.apiFail(w, err)
		return true
	}
	if o == nil {
		return false
	}
	pool := map[string]any{"state": o.State, "sender": o.Sender, "received": o.Received.UTC(), "updated": o.Updated.UTC()}
	if o.Paymaster != "" {
		pool["paymaster"] = o.Paymaster
	}
	if o.Reason != "" {
		pool["reason"] = o.Reason
	}
	s.json(w, http.StatusOK, map[string]any{"operations": []operation{}, "pool": pool})
	return true
}

// What a client over a limit is refused with. Others are not over the limit.
var (
	errCalls = &aa.Rejection{Code: limitExceeded, Message: fmt.Sprintf("too many requests, %d at a time", clientCalls)}
	errLoads = &aa.Rejection{Code: limitExceeded, Message: fmt.Sprintf("too many requests, %d at a time", clientLoads)}
	errSpent = &aa.Rejection{Code: limitExceeded, Message: "too many requests, try again in a minute"}
)

// enter takes cost from what a client may spend this minute. It refuses when
// there is too little left, and a client with clientCalls that are not done:
// one client could hold every place otherwise.
func (b *bundler) enter(client netip.Prefix, cost int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := time.Now(); now.Sub(b.minute) >= time.Minute {
		b.minute, b.spent = now, map[netip.Prefix]int{}
	}
	spent, known := b.spent[client]
	if b.active[client] == clientCalls {
		return errCalls
	}
	if spent+cost > clientBudget || !known && len(b.spent) >= maxClients {
		return errSpent
	}
	b.spent[client] = spent + cost
	b.active[client]++
	return nil
}

func (b *bundler) leave(client netip.Prefix) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active[client]--; b.active[client] == 0 {
		delete(b.active, client)
	}
}
