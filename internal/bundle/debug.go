package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// debugStake is the least that counts as staked in the public tests: they lock
// 1 ETH for two seconds.
var debugStake = aa.Stake{Wei: aa.DefaultStake.Wei, Delay: 1}

// debugger answers the methods of ERC-7769 that the public bundler tests use to
// steer a bundler. They list the pool and empty it, so they are not among the
// methods of Run.
type debugger struct {
	b     *Bundler
	mu    sync.Mutex // the wallet is for one caller at a time
	reads *eth.Client
	clear func(context.Context) error
}

// RunDebug takes the place of Run for the public bundler tests. It answers
// every method on addr, a loopback address, and hands those that only read to
// the web process at rpc. It sends a bundle when it is told to.
func (b *Bundler) RunDebug(ctx context.Context, addr, rpc string, clear func(context.Context) error) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); !ip.IsLoopback() {
		return fmt.Errorf("the debug methods listen on a loopback address only, not on %q", host)
	}
	b.minStake = debugStake
	d := &debugger{b: b, reads: eth.New(rpc), clear: clear}
	srv := &http.Server{Addr: addr, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveCall(w, r, d.call)
	})}
	defer context.AfterFunc(ctx, func() { srv.Shutdown(context.Background()) })()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (d *debugger) call(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	var params []any
	if len(raw) > 0 && json.Unmarshal(raw, &params) != nil {
		return nil, refuse("expected a list of parameters")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch method {
	case "eth_sendUserOperation", "eth_estimateUserOperationGas":
		return d.b.call(ctx, method, raw)
	case "debug_bundler_clearState":
		return "ok", d.clear(ctx)
	case "debug_bundler_dumpMempool":
		return d.dumpMempool(ctx)
	case "debug_bundler_sendBundleNow":
		return d.sendBundleNow(ctx)
	case "debug_bundler_setBundlingMode":
		if len(params) != 1 || params[0] != "manual" {
			return nil, refuse("the only bundling mode is manual")
		}
		return "ok", nil
	case "debug_bundler_getStakeStatus":
		if len(params) == 0 {
			return nil, refuse("expected an address")
		}
		return d.stakeStatus(ctx, strings.ToLower(fmt.Sprint(params[0])))
	}
	if strings.HasPrefix(method, "debug_") {
		return nil, &aa.Rejection{Code: -32601, Message: "method not available"}
	}
	res, err := d.reads.Batch(ctx, []eth.Request{{Method: method, Params: params}})
	var e *eth.Error
	if errors.As(err, &e) {
		return nil, &aa.Rejection{Code: e.Code, Message: e.Message}
	}
	if err != nil {
		return nil, err
	}
	return res[0], nil
}

// dumpMempool returns the pending operations, oldest first.
func (d *debugger) dumpMempool(ctx context.Context) (any, error) {
	live, err := d.b.db.LivePool(ctx)
	if err != nil {
		return nil, err
	}
	ops := []json.RawMessage{}
	for _, o := range live {
		full, err := d.b.db.PoolOp(ctx, o.Hash)
		if err != nil {
			return nil, err
		}
		ops = append(ops, full.UserOp)
	}
	return ops, nil
}

// sendBundleNow sends at most one bundle. It returns the transaction once that
// is mined and indexed, since its receipt is asked for next.
func (d *debugger) sendBundleNow(ctx context.Context) (string, error) {
	if _, err := d.b.sendNext(ctx); err != nil || !d.b.wallet.Outstanding() {
		return "ok", err
	}
	for {
		settled, err := d.b.settle(ctx)
		if err != nil {
			return "", err
		}
		if settled {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	var head eth.Uint
	if err := d.b.node.Call(ctx, &head, "eth_blockNumber"); err != nil {
		return "", err
	}
	for {
		v, err := d.b.db.Meta(ctx, store.Next)
		if err != nil {
			return "", err
		}
		if next, _ := strconv.ParseUint(v, 10, 64); next > uint64(head) {
			return d.b.wallet.last().Hash, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// stakeStatus is what an address has locked in the EntryPoint.
func (d *debugger) stakeStatus(ctx context.Context, address string) (any, error) {
	stakes, err := aa.ReadStakes(ctx, d.b.node, EntryPoint, "latest", address)
	if err != nil {
		return nil, err
	}
	s := stakes[address]
	if s.Wei == nil {
		s.Wei = new(big.Int)
	}
	return map[string]any{
		"stakeInfo": map[string]string{"addr": address, "stake": s.Wei.String(), "unstakeDelaySec": strconv.FormatUint(s.Delay, 10)},
		"isStaked":  s.Covers(d.b.minStake),
	}, nil
}
