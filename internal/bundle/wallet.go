package bundle

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"slices"
	"strings"

	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/eth"
	"github.com/Huginn-Tech/cupel/internal/store"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
)

const (
	replaceAfter = 2  // blocks without a receipt before the fees are raised
	cancelAfter  = 10 // blocks without a receipt or a replacement before the nonce is cancelled
	cancelCheap  = 5  // the same for a sponsored bundle, whose price is never raised

	// maxFee is the most the wallet pays for a unit of gas, in wei. The network
	// usually asks a twentieth of it.
	maxFee = 2_000_000_000

	// internalError is the JSON-RPC code that says nothing about the request.
	internalError = -32603
)

var (
	// ErrForeign means the wallet must stop until its key is used here only.
	// To resume after a nonce was lost, delete the sender's wallet_txs rows.
	ErrForeign = errors.New("used by a transaction this wallet did not send, another program has its key")

	// ErrFees means the network now asks more than the given ceiling or maxFee.
	ErrFees = errors.New("the fee ceiling is below the network's price")
)

// Outcomes of a nonce.
const (
	Included  = "included"
	Reverted  = "reverted"
	Cancelled = "cancelled"
)

type Outcome struct {
	Hash   string // of the attempt that was mined
	Status string
	Reason string // why the bundle reverted; empty if the node cannot trace it
	Lost   uint64 // wei it cost the wallet beyond what the EntryPoint paid
}

// storage is the part of *store.DB the wallet needs.
type storage interface {
	Sent(ctx context.Context, sender string) ([]store.SentTx, error)
	SaveSent(ctx context.Context, sender string, tx store.SentTx) error
	DropSent(ctx context.Context, hash string) error
}

// Wallet sends one bundle transaction at a time and follows it until its nonce
// is used. It is meant for a single loop, not for concurrent use.
type Wallet struct {
	Address string

	node    *eth.Client
	db      storage
	key     *secp256k1.PrivateKey
	chain   uint64
	sent    []store.SentTx // every attempt at the last nonce, oldest first
	settled bool           // Check has returned the outcome of that nonce
	since   uint64         // block at which the last attempt was broadcast
}

// LoadKey reads the wallet's private key from BUNDLER_KEY.
func LoadKey() (*secp256k1.PrivateKey, error) { return loadKey("BUNDLER_KEY") }

func loadKey(name string) (*secp256k1.PrivateKey, error) {
	b, err := hex.DecodeString(strings.TrimPrefix(os.Getenv(name), "0x"))
	var k secp256k1.ModNScalar
	if err != nil || len(b) != 32 || k.SetByteSlice(b) || k.IsZero() {
		return nil, errors.New(name + " must be a private key of 32 bytes in hex")
	}
	return secp256k1.NewPrivateKey(&k), nil
}

// OpenWallet takes up a transaction left from an earlier run and broadcasts it
// again, since the process may have stopped before the node had it.
func OpenWallet(ctx context.Context, node *eth.Client, db storage, key *secp256k1.PrivateKey) (*Wallet, error) {
	w := &Wallet{Address: eth.Address(key.PubKey()), node: node, db: db, key: key}
	var chain eth.Uint
	if err := node.Call(ctx, &chain, "eth_chainId"); err != nil {
		return nil, err
	}
	w.chain = uint64(chain)
	var err error
	if w.sent, err = db.Sent(ctx, w.Address); err != nil || len(w.sent) == 0 {
		return w, err
	}
	quote, err := node.Quote(ctx)
	if err != nil {
		return nil, err
	}
	w.since = quote.Block
	if err := w.broadcast(ctx, w.last()); err != nil {
		slog.Warn("stored transaction not broadcast", "tx", w.last().Hash, "err", err)
	}
	return w, nil
}

// Outstanding reports whether a transaction still waits for its outcome. After
// a restart it is true until Check has returned the outcome, possibly again.
func (w *Wallet) Outstanding() bool { return len(w.sent) > 0 && !w.settled }

// Input returns the calldata of the bundle the last nonce was signed for, or
// nil if the wallet has sent none.
func (w *Wallet) Input() []byte {
	if len(w.sent) == 0 {
		return nil
	}
	return w.sent[0].Input // later attempts are the same bundle or a cancellation
}

// Send signs, stores and broadcasts a bundle at the network's price, or with
// the tip of the ceiling if that is less. The price may later be raised up to
// the ceiling, or to maxFee if that is less. After an
// error nothing is outstanding, unless a reorg brought the previous transaction
// back. Without one the bundle is outstanding, even if the node could not be
// reached.
func (w *Wallet) Send(ctx context.Context, input string, gas uint64, ceiling eth.Fees) (string, error) {
	if w.Outstanding() {
		return "", errors.New("a transaction is still outstanding")
	}
	latest, err := w.node.Nonce(ctx, w.Address, "latest")
	if err != nil {
		return "", err
	}
	pending, err := w.node.Nonce(ctx, w.Address, "pending")
	if err != nil {
		return "", err
	}
	if len(w.sent) > 0 {
		used := w.last().Nonce
		if latest <= used {
			w.settled = false
			return "", fmt.Errorf("transaction %s is no longer in a block", w.last().Hash)
		}
		if latest > used+1 {
			return "", fmt.Errorf("nonce %d: %w", used+1, ErrForeign)
		}
	}
	if pending != latest {
		return "", fmt.Errorf("nonce %d: %w", latest, ErrForeign)
	}
	quote, err := w.node.Quote(ctx)
	if err != nil {
		return "", err
	}
	ceiling.Max = min(ceiling.Max, maxFee)
	ceiling.Tip = min(ceiling.Tip, ceiling.Max)
	fees := eth.Fees{Tip: min(quote.Tip, ceiling.Tip)}
	fees.Max = quote.Max - quote.Tip + fees.Tip
	if !fees.Within(ceiling) {
		return "", ErrFees
	}
	err = w.submit(ctx, store.SentTx{
		Nonce: latest, Input: eth.Bytes(input), Gas: gas, Fees: fees, Ceiling: ceiling,
	}, quote.Block)
	if err != nil {
		return "", err
	}
	return w.last().Hash, nil
}

// Check is called once per block while a transaction is outstanding. It
// returns the outcome once there is one. Until then it returns nil and
// replaces a transaction that waits too long. A caller that then finds the
// bundle no longer valid calls Cancel.
func (w *Wallet) Check(ctx context.Context) (*Outcome, error) {
	if len(w.sent) == 0 {
		return nil, nil
	}
	last := w.last()
	nonce, err := w.node.Nonce(ctx, w.Address, "latest")
	if err != nil {
		return nil, err
	}
	if nonce > last.Nonce {
		return w.settle(ctx)
	}
	if nonce < last.Nonce {
		return nil, fmt.Errorf("the node expects nonce %d, before the outstanding %d", nonce, last.Nonce)
	}
	quote, err := w.node.Quote(ctx)
	if err != nil || quote.Block < w.since+replaceAfter {
		return nil, err
	}
	patience := uint64(cancelAfter)
	if last.Ceiling.Tip == sponsorTip {
		patience = cancelCheap
	}
	if !last.Cancel && quote.Block >= w.since+patience {
		return nil, w.cancel(ctx, quote)
	}
	limit := last.Ceiling
	if last.Cancel {
		limit = eth.Fees{Max: maxFee, Tip: maxFee} // the wallet pays for this one
	}
	next := last
	next.Fees = raised(last.Fees, quote.Fees, 8)
	if !next.Within(limit) {
		return nil, w.broadcast(ctx, last) // the node may have dropped it
	}
	return nil, w.submit(ctx, next, quote.Block)
}

// Cancel replaces an outstanding bundle with an empty transfer. The bundle can
// still be mined first; Check tells which one was.
func (w *Wallet) Cancel(ctx context.Context) error {
	if !w.Outstanding() || w.last().Cancel {
		return nil
	}
	quote, err := w.node.Quote(ctx)
	if err != nil {
		return err
	}
	return w.cancel(ctx, quote)
}

func (w *Wallet) cancel(ctx context.Context, quote *eth.Quote) error {
	last := w.last()
	fees := raised(last.Fees, quote.Fees, 2)
	fees.Max, fees.Tip = min(fees.Max, maxFee), min(fees.Tip, maxFee)
	if !raised(last.Fees, eth.Fees{}, 10).Within(fees) {
		return w.broadcast(ctx, last) // too close to maxFee for the node to replace it
	}
	return w.submit(ctx, store.SentTx{Nonce: last.Nonce, Gas: 21_000, Fees: fees, Cancel: true}, quote.Block)
}

// raised adds one part in d to both fees, rounded up and at least 1 wei, and
// more where the network asks more. Nodes want 10% for a replacement.
func raised(f, network eth.Fees, d uint64) eth.Fees {
	up := func(v, floor uint64) uint64 { return max(v+max((v+d-1)/d, 1), floor) }
	return eth.Fees{Max: up(f.Max, network.Max), Tip: up(f.Tip, network.Tip)}
}

func (w *Wallet) last() store.SentTx { return w.sent[len(w.sent)-1] }

// submit signs and stores an attempt, then broadcasts it. After an error the
// attempt is forgotten and earlier ones stand.
func (w *Wallet) submit(ctx context.Context, tx store.SentTx, block uint64) error {
	to := EntryPoint
	if tx.Cancel {
		to = w.Address
	}
	tx.Raw, tx.Hash = eth.UnsignedTx{
		ChainID: w.chain, Nonce: tx.Nonce, Fees: tx.Fees, Gas: tx.Gas, To: to, Input: tx.Input,
	}.Sign(w.key)
	if err := w.db.SaveSent(ctx, w.Address, tx); err != nil {
		return err
	}
	w.sent = slices.DeleteFunc(w.sent, func(old store.SentTx) bool { return old.Nonce != tx.Nonce })
	w.sent = append(w.sent, tx)
	w.settled = false

	err := w.broadcast(ctx, tx)
	var e *eth.Error
	if answered(err, "replacement transaction underpriced") {
		// The node holds one that pays more. The next Check raises these fees.
		block -= replaceAfter
	} else if errors.As(err, &e) && e.Code != internalError {
		// Refused, so it cannot be mined.
		if w.db.DropSent(ctx, tx.Hash) == nil {
			w.sent = w.sent[:len(w.sent)-1]
			return err
		}
	}
	w.since = block
	if err != nil {
		slog.Warn("transaction may not be with the node", "tx", tx.Hash, "err", err)
	} else {
		slog.Info("transaction sent", "tx", tx.Hash, "nonce", tx.Nonce, "max_fee", tx.Max, "tip", tx.Tip, "cancel", tx.Cancel)
	}
	return nil
}

// broadcast hands a stored transaction to the node. When its nonce turns out
// to be used, Check finds out by which transaction.
func (w *Wallet) broadcast(ctx context.Context, tx store.SentTx) error {
	err := w.node.SendRaw(ctx, tx.Raw)
	if answered(err, "already known") || answered(err, "nonce too low") {
		return nil
	}
	return err
}

func answered(err error, text string) bool {
	var e *eth.Error
	return errors.As(err, &e) && strings.Contains(e.Message, text)
}

// settle finds the attempt that used the nonce.
func (w *Wallet) settle(ctx context.Context) (*Outcome, error) {
	for _, tx := range w.sent {
		rc, err := w.node.Receipt(ctx, tx.Hash)
		if err != nil {
			return nil, err
		}
		if rc == nil {
			continue
		}
		out := &Outcome{Hash: tx.Hash, Status: Included, Lost: lostIn(tx, rc)}
		if tx.Cancel {
			out.Status = Cancelled
		} else if rc.Status != 1 {
			out.Status = Reverted
			if out.Reason, err = w.revertReason(ctx, tx.Hash); err != nil {
				return nil, err
			}
		}
		w.settled = true
		return out, nil
	}
	return nil, fmt.Errorf("nonce %d: %w", w.last().Nonce, ErrForeign)
}

// lostIn returns what a mined transaction cost beyond what the EntryPoint paid
// for it. A reverted bundle or a cancellation brings in nothing.
func lostIn(tx store.SentTx, rc *eth.Receipt) uint64 {
	lost := hexInt(rc.GasPrice)
	lost.Mul(lost, new(big.Int).SetUint64(uint64(rc.GasUsed)))
	if r, err := aa.Analyze(EntryPoint, new(big.Int), eth.Hex(tx.Input), rc, nil); err == nil {
		for _, o := range r.Ops {
			if o.GasCost != nil {
				lost.Sub(lost, o.GasCost)
			}
		}
	}
	if lost.Sign() < 0 {
		return 0
	}
	return lost.Uint64()
}

// hexInt reads a hex quantity of any size, or zero from anything else.
func hexInt(s string) *big.Int {
	n, ok := new(big.Int).SetString(strings.TrimPrefix(s, "0x"), 16)
	if !ok {
		return new(big.Int)
	}
	return n
}

// topCall traces a transaction without the calls in it. eth.Tracer runs at each
// of them, and an operation that makes enough of them could take it past its
// timeout: with no reason known, nobody is blamed.
var topCall = map[string]any{"tracer": "callTracer", "tracerConfig": map[string]bool{"onlyTopCall": true}}

func (w *Wallet) revertReason(ctx context.Context, hash string) (string, error) {
	var call eth.Call
	err := w.node.Call(ctx, &call, "debug_traceTransaction", hash, topCall)
	var e *eth.Error
	if errors.As(err, &e) {
		slog.Warn("reverted bundle not traced", "tx", hash, "err", err)
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return whyReverted(&call), nil
}

// whyReverted reads the top call of a trace.
func whyReverted(call *eth.Call) string {
	if _, reason := aa.DecodeRevert(eth.Bytes(call.Output)); reason != "" {
		return reason
	}
	return call.Error // such as "out of gas"
}
