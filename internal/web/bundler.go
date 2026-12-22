package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/Huginn-Tech/cupel/internal/aa"
)

// entryPoint is bundle.EntryPoint as EIP-55 writes it.
const entryPoint = "0x0000000071727De22E5E9d8BAf0edAc6f37da032"

// Limits on the calls that go to the bundler, which itself has none.
const (
	maxRunning = 2 // calls at a time
	maxWaiting = 8 // calls until one of those is done

	// What a call takes from its client's budget: the most simulations it can
	// make the node run. A send of an operation already in the pool runs none.
	estimateCost = 5
	sendCost     = 1

	clientBudget = 30     // a minute
	maxClients   = 10_000 // with a budget in one minute

	maxCalls = 5                // in one batch
	maxCall  = 64 << 10         // bytes, as much as the bundler reads
	maxReply = 64 << 10         // bytes
	callTime = 20 * time.Second // the bundler gives up after 15
)

// bundler forwards calls to the listener of the bundle process.
type bundler struct {
	url    string
	client *http.Client
	places chan struct{} // one for each call running or waiting
	slots  chan struct{} // one for each call running

	mu     sync.Mutex
	minute time.Time             // when the present minute began
	spent  map[netip.Prefix]int  // in it, by client
	active map[netip.Prefix]bool // clients with a call running or waiting
}

func newBundler(url string) *bundler {
	return &bundler{
		url:    url,
		client: &http.Client{},
		places: make(chan struct{}, maxRunning+maxWaiting),
		slots:  make(chan struct{}, maxRunning),
		active: map[netip.Prefix]bool{},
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
	if f := r.Header.Get("X-Forwarded-For"); f != "" && (addr.IsLoopback() || addr.IsPrivate()) {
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
		return nil, rpcError{Code: -32600, Message: fmt.Sprintf("a batch may hold at most %d calls that send or estimate", maxCalls)}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": q.Method, "params": q.Params})
	if err != nil {
		return nil, err
	}
	if len(body) > maxCall {
		return nil, rpcError{Code: aa.InvalidFields, Message: fmt.Sprintf("the call is larger than %d bytes", maxCall)}
	}

	busy := rpcError{Code: aa.Throttled, Message: "the bundler is busy, try again shortly"}
	if ctx.Err() != nil { // the select on a free slot below might not notice
		return nil, busy
	}
	select {
	case b.places <- struct{}{}:
		defer func() { <-b.places }()
	default:
		return nil, busy
	}
	cost := sendCost
	if q.Method == "eth_estimateUserOperationGas" {
		cost = estimateCost
	}
	if !b.enter(c.addr, cost) {
		return nil, rpcError{Code: aa.Throttled, Message: "too many requests, try again in a minute"}
	}
	defer b.leave(c.addr)
	select {
	case b.slots <- struct{}{}:
		defer func() { <-b.slots }()
	case <-ctx.Done():
		return nil, busy
	}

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
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxReply))
	if err != nil {
		return nil, err
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *rpcError       `json:"error"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, fmt.Errorf("reply of the bundler: %w", err)
	}
	if reply.Error != nil {
		return nil, *reply.Error
	}
	if len(reply.Result) == 0 {
		return nil, errors.New("the bundler answered neither a result nor an error")
	}
	return reply.Result, nil
}

// enter takes cost from what a client may spend this minute. It reports false
// when there is too little left, and while the client's last call is not done:
// one client could hold every place otherwise.
func (b *bundler) enter(client netip.Prefix, cost int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := time.Now(); now.Sub(b.minute) >= time.Minute {
		b.minute, b.spent = now, map[netip.Prefix]int{}
	}
	spent, known := b.spent[client]
	if b.active[client] || spent+cost > clientBudget || !known && len(b.spent) >= maxClients {
		return false
	}
	b.spent[client] = spent + cost
	b.active[client] = true
	return true
}

func (b *bundler) leave(client netip.Prefix) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.active, client)
}
