package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
)

const (
	SponsorBudget = 40_000_000_000_000_000 // wei a day, less than the paymaster's deposit
	SponsorOps    = 30                     // a day for one account

	// SponsorLife is how long an approval holds: longer than PoolLife, so that
	// it does not end while its operation still waits.
	SponsorLife = 40 * time.Minute

	// MaxSponsorGas is the most the transaction of one sponsored operation may
	// ask for. Publishing an ML-DSA-44 key and creating its account take 7M.
	MaxSponsorGas = 10_000_000

	// sponsorTip is what a sponsored operation pays on top of the base fee, in
	// wei. The EntryPoint pays the price an operation offers to whoever sends
	// it, so at any higher one the budget could be collected by sending
	// approved operations oneself.
	sponsorTip = 1

	// maxSponsorFee is the highest price sponsored, in wei. Whoever sends an
	// approved operation directly gains what it pays for gas it does not use. At
	// the usual base fee of 7 wei that is worth nothing.
	maxSponsorFee = 1_000_000_000

	// MaxOwn is how many operations with our own factory or paymaster the pool
	// holds. They may cost their senders nothing, and must leave room for others.
	MaxOwn = 100

	// sponsorGas is the paymaster's verification limit unless the client sets
	// another. Most of it is for the EntryPoint handing over the operation.
	sponsorGas = 100_000

	// sponsorPause is how long no sponsored operation is sent after the network
	// left one waiting, which holds up all the others, or the node had no room
	// for one.
	sponsorPause = 10 * time.Minute
)

// Sponsor approves operations for a SponsorPaymaster, see contracts/src, which
// then pays for them. It does so for any account.
type Sponsor struct {
	Paymaster string
	key       *secp256k1.PrivateKey
}

// LoadSponsor reads SPONSOR_KEY and SPONSOR_PAYMASTER. It returns nil when
// neither is set.
func LoadSponsor() (*Sponsor, error) {
	s := &Sponsor{Paymaster: strings.ToLower(os.Getenv("SPONSOR_PAYMASTER"))}
	if os.Getenv("SPONSOR_KEY") == "" && s.Paymaster == "" {
		return nil, nil
	}
	var err error
	if s.key, err = loadKey("SPONSOR_KEY"); err != nil {
		return nil, err
	}
	if !isAddress.MatchString(s.Paymaster) {
		return nil, errors.New("SPONSOR_PAYMASTER must be an address")
	}
	return s, nil
}

// pays reports whether a paymaster is the sponsor's. Without a sponsor none is.
func (s *Sponsor) pays(paymaster string) bool { return s != nil && paymaster == s.Paymaster }

// owns reports whether a factory is our own.
func (s *Sponsor) owns(factory string) bool { return s != nil && factory == account.Factory }

// price returns the least fees an operation has to offer, at which its bundle
// is sent.
func (b *Bundler) price(quote *eth.Quote, paymaster string) eth.Fees {
	if b.sponsor.pays(paymaster) {
		return eth.Fees{Max: quote.Max - quote.Tip + sponsorTip, Tip: sponsorTip}
	}
	return quote.Fees
}

// sponsorMax is the maxFeePerGas proposed for a sponsored operation. A higher
// one is taken too, since the base fee may fall before the operation arrives.
func sponsorMax(quote *eth.Quote) uint64 { return min(2*quote.Base+sponsorTip, maxSponsorFee) }

// sponsorData answers the ERC-7677 methods: the paymaster fields for an
// operation. Those to estimate with hold no signature. The final ones are an
// approval of the operation as it is. The account's signature comes later and
// is no part of it.
func (b *Bundler) sponsorData(ctx context.Context, raw json.RawMessage, final bool) (any, error) {
	if err := b.checkOpen(ctx); err != nil {
		return nil, err
	}
	op, err := b.parseToSponsor(raw, final)
	if err != nil {
		return nil, err
	}
	if err := checkSize(op); err != nil {
		return nil, err
	}
	// First of all, since no other field helps an account that is not sponsored.
	of := store.Nonce{Sender: op.Sender, Nonce: op.Nonce.String()}
	if err := b.checkSponsored(ctx, of, op.Factory()); err != nil {
		return nil, err
	}
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return nil, err
	}
	fees, least, most := feesOf(op), b.price(quote, b.sponsor.Paymaster), min(3*quote.Base+sponsorTip, maxSponsorFee)
	if least.Max > most {
		return nil, &aa.Rejection{Code: aa.Throttled, Message: "the network's price is above what is sponsored"}
	}
	// Clients ask for the stub with a placeholder of 1 as well.
	if (final || fees != eth.Fees{}) && (fees.Tip != sponsorTip || final && fees.Max < least.Max || fees.Max > most) {
		return nil, refuse("a sponsored operation must have maxPriorityFeePerGas %d wei and maxFeePerGas from %d to %d wei", sponsorTip, least.Max, most)
	}
	until := uint64(1<<48 - 1)
	if final {
		gas, err := transactionGas(b.input(op), op)
		if err != nil {
			return nil, err
		}
		if gas > MaxSponsorGas {
			return nil, refuse("the gas limits of a sponsored operation need a transaction of %d gas, at most %d are sponsored", gas, MaxSponsorGas)
		}
		// There is no postOp, and a tenth of this limit would be charged.
		if _, postOp := op.PaymasterGas(); postOp.Sign() != 0 {
			return nil, refuse("paymasterPostOpGasLimit of a sponsored operation must be 0")
		}
		// This gas is paid in full whatever the operation does. Without the
		// signature the bound allows for one of 4,096 bytes.
		padded := op
		if len(op.Signature) == 0 {
			padded.Signature = slices.Repeat([]byte{0xff}, 4096)
		}
		if most := padded.MinPreVerificationGas(0, 0) * 3 / 2; op.PreVerificationGas.Cmp(new(big.Int).SetUint64(most)) > 0 {
			return nil, refuse("preVerificationGas of a sponsored operation must be at most %d", most)
		}
		end := time.Now().Add(SponsorLife)
		if err := b.grant(ctx, of, sponsorCost(fees), end); err != nil {
			return nil, err
		}
		until = uint64(end.Unix())
	}
	b.sponsor.approve(&op, b.wallet.chain, until, final)
	all, fields := op.Fields("0.7"), map[string]any{}
	for _, name := range []string{"paymaster", "paymasterData", "paymasterVerificationGasLimit", "paymasterPostOpGasLimit"} {
		fields[name] = all[name]
	}
	if !final {
		fields["sponsor"] = map[string]string{"name": "Opermit"} // for a wallet to show
	}
	return fields, nil
}

// parseToSponsor reads an operation that has no signature yet and may have the
// paymaster's gas limits without the paymaster. It returns it with ours.
func (b *Bundler) parseToSponsor(raw json.RawMessage, final bool) (aa.Op, error) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return aa.Op{}, refuse("expected a user operation object")
	}
	m["paymaster"] = json.RawMessage(strconv.Quote(b.sponsor.Paymaster))
	delete(m, "paymasterData")
	if !final {
		delete(m, "paymasterPostOpGasLimit")
	}
	for name, value := range map[string]string{
		"signature":                     "0x",
		"paymasterVerificationGasLimit": hexGas(sponsorGas),
		"paymasterPostOpGasLimit":       "0x0",
	} {
		if len(m[name]) == 0 || string(m[name]) == "null" {
			m[name] = json.RawMessage(strconv.Quote(value))
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return aa.Op{}, err
	}
	if final {
		return aa.ParseOp(raw)
	}
	return aa.ParseOpToEstimate(raw)
}

var budgetSpent = &aa.Rejection{Code: aa.Throttled, Message: "sponsorship for today is used up"}

// grants are the approvals given out, by the nonce they are for, which is good
// for one operation. Whoever has an approval can send its operation
// directly to the EntryPoint, so until its end the budget counts it like an
// operation of the pool. A restart forgets them.
type grants struct {
	sync.Mutex
	all map[store.Nonce]grant
}

type grant struct {
	cost uint64 // the most, in wei
	end  time.Time
}

// grant records an approval, or refuses it like the pool would.
func (b *Bundler) grant(ctx context.Context, of store.Nonce, cost uint64, end time.Time) error {
	b.mu.Lock() // no other approval and no operation of the pool comes in between
	defer b.mu.Unlock()
	live, err := b.db.LivePool(ctx)
	if err != nil {
		return err
	}
	left, err := b.sponsorToday(ctx, of, live)
	if err != nil {
		return err
	}
	if cost > left {
		return budgetSpent
	}
	b.granted.Lock()
	defer b.granted.Unlock()
	b.granted.all[of] = grant{max(cost, b.granted.all[of].cost), end} // an earlier one may still be used
	return nil
}

// checkSponsored returns why an operation is not sponsored now. factory is the
// one that creates its account, or empty when that exists.
func (b *Bundler) checkSponsored(ctx context.Context, of store.Nonce, factory string) error {
	banned, err := b.db.Banned(ctx, EntryPoint, of.Sender, "", "")
	if err != nil {
		return err
	}
	if banned != "" {
		return throttled("sender", of.Sender, afterReverts)
	}
	if factory == "" {
		var code string
		if err := b.node.Call(ctx, &code, "eth_getCode", of.Sender, "latest"); err != nil {
			return err
		}
		if code == "0x" {
			return refuse("there is no account at %s yet: its first operation needs factory and factoryData", of.Sender)
		}
	}
	live, err := b.db.LivePool(ctx)
	if err != nil {
		return err
	}
	_, err = b.sponsorToday(ctx, of, live)
	return err
}

// sponsorToday returns what is left of the day's budget for an operation, and
// refuses when that is nothing or its account has used its operations for today,
// those that wait included. Approvals take from the budget alone: anyone can ask
// for one in the name of an account.
func (b *Bundler) sponsorToday(ctx context.Context, of store.Nonce, live []store.PoolOp) (left uint64, err error) {
	ops, err := b.db.SponsoredOps(ctx, EntryPoint, b.sponsor.Paymaster, of.Sender)
	if err != nil {
		return 0, err
	}
	for _, o := range live {
		if o.Sender == of.Sender && o.Nonce != of.Nonce && b.sponsor.pays(o.Paymaster) {
			ops++
		}
	}
	if ops >= SponsorOps {
		return 0, throttled("sender", of.Sender, fmt.Sprintf("has used its %d sponsored operations for today", SponsorOps))
	}
	open, err := b.unspent(ctx, of, live)
	if err != nil {
		return 0, err
	}
	if left, err = b.sponsorLeft(ctx, open); err == nil && left == 0 {
		err = budgetSpent
	}
	return left, err
}

// unspent returns the most that each sponsored operation can cost that is in no
// block yet: those of the pool and those approved, but for the one that is asked
// about.
func (b *Bundler) unspent(ctx context.Context, of store.Nonce, live []store.PoolOp) (map[store.Nonce]uint64, error) {
	open, now := map[store.Nonce]uint64{}, time.Now()
	b.granted.Lock()
	maps.DeleteFunc(b.granted.all, func(_ store.Nonce, g grant) bool { return now.After(g.end) })
	for u, g := range b.granted.all {
		open[u] = g.cost
	}
	b.granted.Unlock()
	if len(open) > 0 {
		used, err := b.db.SponsoredNonces(ctx, EntryPoint, b.sponsor.Paymaster)
		if err != nil {
			return nil, err
		}
		for _, u := range used {
			delete(open, u)
		}
	}
	for _, o := range live {
		if b.sponsor.pays(o.Paymaster) {
			u := store.Nonce{Sender: o.Sender, Nonce: o.Nonce}
			open[u] = max(open[u], sponsorCost(o.Fees))
		}
	}
	delete(open, of)
	return open, nil
}

// sponsorLeft returns what is left of the day's budget, in wei: what was
// charged is taken off, and the most that can still come.
func (b *Bundler) sponsorLeft(ctx context.Context, open map[store.Nonce]uint64) (uint64, error) {
	spent, err := b.db.SponsorSpent(ctx, EntryPoint, b.sponsor.Paymaster)
	if err != nil {
		return 0, err
	}
	for _, cost := range open {
		spent = min(spent, SponsorBudget) + cost
	}
	return SponsorBudget - min(spent, SponsorBudget), nil
}

// sponsorCost is the most a sponsored operation can cost.
func sponsorCost(fees eth.Fees) uint64 { return MaxSponsorGas * min(fees.Max, maxSponsorFee) }

// approve appends the expiry and the signature to an operation's paymaster and
// gas limits. The signature is over what SponsorPaymaster.approvalHash returns.
// For an estimate it is one that costs as much and matches nothing.
func (s *Sponsor) approve(op *aa.Op, chain, until uint64, final bool) {
	signed := append(op.PaymasterAndData[:52:52], new(big.Int).SetUint64(until).FillBytes(make([]byte, 6))...)
	if !final {
		op.PaymasterAndData = append(append(signed, slices.Repeat([]byte{0x55}, 64)...), 27)
		return
	}
	sig := ecdsa.SignCompact(s.key, approvalHash(*op, chain, signed), false) // v, r and s
	op.PaymasterAndData = append(append(signed, sig[1:]...), sig[0])
}

func approvalHash(op aa.Op, chain uint64, signed []byte) []byte {
	bytes := func(n *big.Int, size int) []byte { return n.FillBytes(make([]byte, size)) }
	hash := eth.Keccak(slices.Concat(
		bytes(new(big.Int).SetUint64(chain), 32),
		make([]byte, 12), eth.Bytes(op.Sender),
		bytes(op.Nonce, 32),
		eth.Keccak(op.InitCode),
		eth.Keccak(op.CallData),
		bytes(op.VerificationGasLimit, 16), bytes(op.CallGasLimit, 16),
		bytes(op.PreVerificationGas, 32),
		bytes(op.MaxPriorityFeePerGas, 16), bytes(op.MaxFeePerGas, 16),
		eth.Keccak(signed)))
	return eth.Keccak(append([]byte("\x19Ethereum Signed Message:\n32"), hash...))
}

// Status is what the bundler tells the web process about itself. Amounts are
// decimal strings, in wei.
type Status struct {
	Address     string       `json:"address"`
	Paused      string       `json:"paused,omitempty"` // why it takes no operations now
	Fees        Fees         `json:"fees"`             // the least it takes
	Sponsorship *Sponsorship `json:"sponsorship,omitempty"`
}

type Fees struct {
	Max string `json:"maxFeePerGas"`
	Tip string `json:"maxPriorityFeePerGas"`
}

// Sponsorship is what the paymaster offers now.
type Sponsorship struct {
	Paymaster string `json:"paymaster"`
	Fees      Fees   `json:"fees"` // proposed for a sponsored operation
	Budget    string `json:"dailyBudget"`
	Left      string `json:"remainingToday"`
}

// SponsorDecision says whether an account is sponsored now.
type SponsorDecision struct {
	Sender    string `json:"sender"`
	Sponsored bool   `json:"sponsored"`
	Reason    string `json:"reason,omitempty"` // why not
}

func (b *Bundler) status(ctx context.Context) (*Status, error) {
	quote, err := b.node.Quote(ctx)
	if err != nil {
		return nil, err
	}
	fees := func(max, tip uint64) Fees {
		return Fees{strconv.FormatUint(max, 10), strconv.FormatUint(tip, 10)}
	}
	s := &Status{Address: b.wallet.Address, Fees: fees(quote.Max, quote.Tip)}
	var paused *aa.Rejection
	if err := b.checkOpen(ctx); errors.As(err, &paused) {
		s.Paused = paused.Message
	} else if err != nil {
		return nil, err
	}
	if b.sponsor == nil {
		return s, nil
	}
	live, err := b.db.LivePool(ctx)
	if err != nil {
		return nil, err
	}
	open, err := b.unspent(ctx, store.Nonce{}, live)
	if err != nil {
		return nil, err
	}
	left, err := b.sponsorLeft(ctx, open)
	if err != nil {
		return nil, err
	}
	s.Sponsorship = &Sponsorship{
		Paymaster: b.sponsor.Paymaster, Fees: fees(sponsorMax(quote), sponsorTip),
		Budget: strconv.FormatUint(SponsorBudget, 10), Left: strconv.FormatUint(left, 10),
	}
	return s, nil
}

func (b *Bundler) decide(ctx context.Context, sender, factory string) (*SponsorDecision, error) {
	if b.sponsor == nil {
		return &SponsorDecision{Sender: sender, Reason: noSponsor.Message}, nil
	}
	err := b.checkSponsored(ctx, store.Nonce{Sender: sender}, factory)
	var refused *aa.Rejection
	if errors.As(err, &refused) {
		return &SponsorDecision{Sender: sender, Reason: refused.Message}, nil
	}
	if err != nil {
		return nil, err
	}
	return &SponsorDecision{Sender: sender, Sponsored: true}, nil
}

var noSponsor = &aa.Rejection{Code: -32601, Message: "this bundler sponsors no operations"}
