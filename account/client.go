package account

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// What an account pays at most, whatever its endpoints answer: the gas one
// transaction can use (EIP-7825), at a thousand times the usual price.
const (
	maxGas = 1 << 24
	maxFee = 100_000_000_000
)

// creationGas is a little more than the operation needs that creates an account.
const creationGas = 8_000_000

// Client reads the chain from a node and sends operations to a bundler. It
// trusts neither with a key, a hash or an address.
type Client struct {
	node, bundler *eth.Client
}

// NewClient takes the URLs of a node and of a bundler.
func NewClient(node, bundler string) *Client {
	c := &Client{eth.New(node), eth.New(bundler)}
	c.node.HTTP.Timeout, c.bundler.HTTP.Timeout = time.Minute, time.Minute
	return c
}

// call asks for one result and says who did not answer.
func call(ctx context.Context, c *eth.Client, out any, method string, params ...any) error {
	return reached(c, c.Call(ctx, out, method, params...))
}

func reached(c *eth.Client, err error) error {
	var answered *eth.Error
	if err == nil || errors.As(err, &answered) {
		return err
	}
	return fmt.Errorf("no usable response from %s: %w", c.URL, err)
}

// State is what the chain says of an account.
type State struct {
	Exists     bool
	KeyExists  bool // the contract of the file's key
	HasFactory bool
	Balance    *big.Int // wei
	Deposit    *big.Int // wei in the EntryPoint, which pays for operations as well
	Nonce      *big.Int

	// Of an account that exists.
	Signs    bool     // the file's key signs for it now
	Both     bool     // an ECDSA key has to sign as well
	Recovery [32]byte // Hash of the signer that may recover it, or zero
	Epoch    uint64   // rises with every key change
	Pending  [32]byte // Takeover of the recovery under way, or zero
	ReadyAt  int64    // when that can finish
}

// State reads the account from the chain, once both endpoints are on it.
func (c *Client) State(ctx context.Context, a *Account) (*State, error) {
	for _, e := range []*eth.Client{c.node, c.bundler} {
		var chain eth.Uint
		if err := call(ctx, e, &chain, "eth_chainId"); err != nil {
			return nil, err
		}
		if uint64(chain) != a.Chain {
			return nil, fmt.Errorf("%s is on chain %d, the account on chain %d", e.URL, chain, a.Chain)
		}
	}
	signer, err := a.Key.Signer(a.Factory)
	if err != nil {
		return nil, err
	}
	out, err := c.read(ctx,
		code(a.Address), code(signer.Key), code(a.Factory), balance(a.Address),
		view(EntryPoint, "balanceOf(address)", a.Address), nonce(a.Address),
		view(a.Address, "signer()"), view(a.Address, "recovery()"), view(a.Address, "pending()"),
		view(a.Address, "epoch()"), view(a.Address, "readyAt()"),
	)
	if err != nil {
		return nil, err
	}
	s := &State{
		Exists: len(out[0]) > 0, KeyExists: len(out[1]) > 0, HasFactory: len(out[2]) > 0,
		Balance: number(out[3]), Deposit: number(out[4]), Nonce: number(out[5]),
	}
	if s.Exists {
		if len(out[6]) != 128 || len(out[7]) != 32 || len(out[8]) != 32 {
			return nil, fmt.Errorf("%s is not an ML-DSA-44 account", Checksum(a.Address))
		}
		if by := eth.Hex(out[6][12:32]); aa.ReadsKey(by) {
			signer.Verifier = by
		}
		s.Signs, s.Both = bytes.Equal(out[6], encode(signer)), signer.ECDSA != "" || number(out[6][96:]).Sign() != 0
		s.Recovery, s.Pending = [32]byte(out[7]), [32]byte(out[8])
		s.Epoch, s.ReadyAt = number(out[9]).Uint64(), number(out[10]).Int64()
	}
	return s, nil
}

func number(b []byte) *big.Int { return new(big.Int).SetBytes(b) }

func code(at string) eth.Request {
	return eth.Request{Method: "eth_getCode", Params: []any{at, "latest"}}
}

func balance(of string) eth.Request {
	return eth.Request{Method: "eth_getBalance", Params: []any{of, "latest"}}
}

func nonce(of string) eth.Request {
	return view(EntryPoint, "getNonce(address,uint192)", of, 0)
}

func view(to, function string, args ...any) eth.Request {
	tx := map[string]string{"to": to, "input": eth.Hex(calldata(function, args...)), "gas": "0xf4240"} // anybody's contract
	return eth.Request{Method: "eth_call", Params: []any{tx, "latest"}}
}

// read asks the node for several values at once.
func (c *Client) read(ctx context.Context, reqs ...eth.Request) ([][]byte, error) {
	res, err := c.node.Batch(ctx, reqs)
	out := make([][]byte, len(res))
	for i := range out {
		var s string
		if err == nil {
			err = json.Unmarshal(res[i], &s)
		}
		s = strings.TrimPrefix(s, "0x")
		out[i] = eth.Bytes(strings.Repeat("0", len(s)%2) + s) // a number can have an odd length
	}
	return out, reached(c.node, err)
}

// Operation is a signed operation that was not sent yet.
type Operation struct {
	Hash      string
	Sponsored bool // a paymaster pays its gas
	op        aa.Op
}

// Unfunded is the error for an operation nobody can pay for.
type Unfunded struct {
	Address string
	Missing *big.Int // wei
	Refused error    // why the endpoint's paymaster does not pay, if it has one
}

func (e *Unfunded) Error() string {
	why := ""
	if e.Refused != nil {
		why = " The paymaster does not pay for it: " + e.Refused.Error() + "."
	}
	return fmt.Sprintf("the account cannot pay for this operation.%s Send at least %s QMS to %s, then run the command again", why, Amount(e.Missing), Checksum(e.Address))
}

// Prepare builds and signs an operation that makes the account do these calls,
// and creates the account if it does not exist. The account pays if it can,
// else the endpoint's paymaster.
func (c *Client) Prepare(ctx context.Context, a *Account, calls ...Call) (*Operation, error) {
	calls = slices.Clone(calls)
	for i := range calls {
		x := &calls[i]
		var err error
		if x.To, err = ParseAddress(x.To); err != nil {
			return nil, fmt.Errorf("call %d: %w", i+1, err)
		}
		if v := x.value(); v.Sign() < 0 || v.BitLen() > 256 {
			return nil, fmt.Errorf("call %d: %v is not an amount", i+1, v)
		}
	}
	s, err := c.State(ctx, a)
	if err != nil {
		return nil, err
	}
	op := aa.Op{Sender: a.Address, Nonce: s.Nonce, CallData: callData(calls), Signature: PlaceholderFor(a.Key.ecdsa != nil)}.WithGas(aa.Gas{})
	switch {
	case s.Exists && !s.Signs:
		return nil, fmt.Errorf("this key does not sign for %s any more: use the file with the key that replaced it", Checksum(a.Address))
	case !s.Exists && !s.HasFactory:
		return nil, errNoFactory(a)
	case !s.Exists && len(a.Create) == 0:
		return nil, fmt.Errorf("there is no account at %s, and the key file does not say how to create it", Checksum(a.Address))
	case !s.Exists:
		if op.InitCode, err = a.initCode(s.KeyExists); err != nil {
			return nil, err
		}
	}

	fees, base, err := c.fees(ctx)
	if err != nil {
		return nil, err
	}

	spent := new(big.Int)
	for _, x := range calls {
		spent.Add(spent, x.value())
	}
	// missing is what the account lacks to pay for the operation itself.
	missing := func(op aa.Op) *big.Int {
		n := new(big.Int).Sub(cost(op), s.Deposit)
		if n.Sign() < 0 {
			n.SetInt64(0)
		}
		return n.Add(n, spent).Sub(n, s.Balance)
	}
	// Rounded up to 0.0001 QMS, which also leaves room for the price to rise.
	unfunded := func(n *big.Int, refused error) error {
		step := big.NewInt(1e14)
		n.Div(n, step).Add(n, big.NewInt(1)).Mul(n, step)
		return &Unfunded{a.Address, n, refused}
	}
	// An estimate would only say that the first call reverts. Later ones can
	// send what the calls before them brought in.
	if len(calls) > 0 && calls[0].value().Cmp(s.Balance) > 0 {
		return nil, unfunded(missing(withFees(op.WithGas(aa.Gas{Verification: creationGas}), fees)), nil)
	}
	own := withFees(op, fees)
	funded := s.Balance.Sign() > 0 || s.Deposit.Sign() > 0
	if funded {
		if own, err = c.estimate(ctx, own); err != nil {
			return nil, err
		}
		if missing(own).Sign() <= 0 {
			return a.sign(own, false)
		}
	}

	// A paymaster approves the clearing price only, so that nobody gains from
	// the operations it pays for.
	sponsored, refused := c.sponsor(ctx, a.Chain, withFees(op, eth.Fees{Max: base + base/2 + 1, Tip: 1}))
	if refused == nil {
		return a.sign(sponsored, true)
	}
	var e *eth.Error
	if !errors.As(refused, &e) {
		return nil, refused
	}
	if e.Code == methodNotFound {
		refused = nil
	} else {
		refused = errors.New(e.Message)
	}
	if !funded {
		if own, err = c.estimate(ctx, own); err != nil {
			return nil, err
		}
	}
	return nil, unfunded(missing(own), refused)
}

const methodNotFound = -32601

func errNoFactory(a *Account) error {
	return fmt.Errorf("there is no account factory at %s on this chain", Checksum(a.Factory))
}

// fees returns what to pay for a unit of gas, with room for the price to move
// until the operation is included, and the present base fee.
func (c *Client) fees(ctx context.Context) (eth.Fees, uint64, error) {
	quote, err := c.node.Quote(ctx)
	if err != nil {
		return eth.Fees{}, 0, reached(c.node, err)
	}
	tip := quote.Tip + quote.Tip/10
	f := eth.Fees{Max: 2*quote.Base + tip, Tip: tip}
	if quote.Tip > maxFee || quote.Base > maxFee || f.Max > maxFee {
		return f, 0, fmt.Errorf("%s asks for %d wei per gas, far above the usual price: try again later", c.node.URL, f.Max)
	}
	return f, quote.Base, nil
}

func withFees(op aa.Op, f eth.Fees) aa.Op {
	op.MaxFeePerGas, op.MaxPriorityFeePerGas = new(big.Int).SetUint64(f.Max), new(big.Int).SetUint64(f.Tip)
	return op
}

// cost is the most an operation can take from who pays for it.
func cost(op aa.Op) *big.Int { return new(big.Int).Mul(gasOf(op), op.MaxFeePerGas) }

func gasOf(op aa.Op) *big.Int {
	n, postOp := op.PaymasterGas()
	for _, x := range []*big.Int{postOp, op.PreVerificationGas, op.VerificationGasLimit, op.CallGasLimit} {
		n.Add(n, x)
	}
	return n
}

func (c *Client) estimate(ctx context.Context, op aa.Op) (aa.Op, error) {
	var g struct {
		PreVerification       eth.Uint `json:"preVerificationGas"`
		Verification          eth.Uint `json:"verificationGasLimit"`
		Call                  eth.Uint `json:"callGasLimit"`
		PaymasterVerification eth.Uint `json:"paymasterVerificationGasLimit"`
		PostOp                eth.Uint `json:"paymasterPostOpGasLimit"`
	}
	if err := call(ctx, c.bundler, &g, "eth_estimateUserOperationGas", op.Fields("0.7"), EntryPoint); err != nil {
		return op, err
	}
	op = op.WithGas(aa.Gas{
		PreVerification: uint64(g.PreVerification), Verification: uint64(g.Verification), Call: uint64(g.Call),
		PaymasterVerification: uint64(g.PaymasterVerification), PostOp: uint64(g.PostOp),
	})
	if gas := gasOf(op); gas.Cmp(big.NewInt(maxGas)) > 0 {
		return op, fmt.Errorf("the operation would need %d gas, more than one transaction can use", gas)
	}
	return op, nil
}

// sponsor asks the endpoint's paymaster to pay for an operation (ERC-7677):
// first for data to estimate with, then for its approval of the final gas.
func (c *Client) sponsor(ctx context.Context, chain uint64, op aa.Op) (aa.Op, error) {
	var stub, approval struct {
		Paymaster    string    `json:"paymaster"`
		Data         string    `json:"paymasterData"`
		Verification *eth.Uint `json:"paymasterVerificationGasLimit"`
		PostOp       *eth.Uint `json:"paymasterPostOpGasLimit"`
		Final        bool      `json:"isFinal"`
	}
	ask := func(method string, reply any) error {
		fields := op.Fields("0.7")
		for _, unknown := range []string{"signature", "paymaster", "paymasterData"} {
			delete(fields, unknown)
		}
		return call(ctx, c.bundler, reply, method, fields, EntryPoint, fmt.Sprintf("%#x", chain), struct{}{})
	}
	if err := ask("pm_getPaymasterStubData", &stub); err != nil {
		return op, err
	}
	paymaster, err := ParseAddress(stub.Paymaster)
	if err != nil {
		return op, fmt.Errorf("the paymaster's reply: %w", err)
	}
	op.PaymasterAndData = slices.Concat(eth.Bytes(paymaster), make([]byte, 32), eth.Bytes(stub.Data))
	if op, err = c.estimate(ctx, op); err != nil {
		return op, err
	}
	for i, limit := range []*eth.Uint{stub.Verification, stub.PostOp} {
		if limit != nil { // the paymaster knows better than an estimate
			big.NewInt(0).SetUint64(uint64(*limit)).FillBytes(op.PaymasterAndData[20+16*i : 36+16*i])
		}
	}
	if stub.Final {
		return op, nil
	}
	if err := ask("pm_getPaymasterData", &approval); err != nil {
		return op, err
	}
	if !strings.EqualFold(approval.Paymaster, paymaster) {
		return op, errors.New("the paymaster's two replies name different contracts")
	}
	op.PaymasterAndData = append(op.PaymasterAndData[:52:52], eth.Bytes(approval.Data)...)
	return op, nil
}

func (a *Account) sign(op aa.Op, sponsored bool) (*Operation, error) {
	hash := op.Hash("0.7", EntryPoint, new(big.Int).SetUint64(a.Chain))
	var err error
	op.Signature, err = a.Key.Sign([32]byte(eth.Bytes(hash)))
	return &Operation{hash, sponsored, op}, err
}

// Send hands an operation to the bundler. The bundler takes the same operation
// only once, so it is sent again when no clear answer came.
func (c *Client) Send(ctx context.Context, o *Operation) error {
	for try := 1; ; try++ {
		var hash string
		err := call(ctx, c.bundler, &hash, "eth_sendUserOperation", o.op.Fields("0.7"), EntryPoint)
		var e *eth.Error
		switch {
		case err == nil && !strings.EqualFold(hash, o.Hash):
			return fmt.Errorf("%s accepted the operation under another hash, %q", c.bundler.URL, hash)
		case err == nil || errors.As(err, &e) && e.Code != internalError:
			return err
		case try < 3:
			select {
			case <-time.After(2 * time.Second):
				continue
			case <-ctx.Done():
			}
		}
		return fmt.Errorf("%w. The bundler may still have operation %s: look it up before you send again", err, o.Hash)
	}
}

// internalError can come from a bundler that has taken the operation.
const internalError = -32603

// poll repeats a question every two seconds until the answer is true. An error
// may pass, so it is only reported when the time is over.
func poll(ctx context.Context, ask func() (bool, error)) error {
	for {
		done, err := ask()
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return cmp.Or(err, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

// Receipt is the outcome of an included operation.
type Receipt struct {
	Success bool     `json:"success"`
	Reason  string   `json:"reason"` // why its call failed, in words
	GasUsed eth.Uint `json:"actualGasUsed"`
	Tx      struct {
		Hash  string   `json:"transactionHash"`
		Block eth.Uint `json:"blockNumber"`
	} `json:"receipt"`
}

// Wait returns the receipt of an operation, once it is included and the node
// has seen it too, so that the next one can follow.
func (c *Client) Wait(ctx context.Context, o *Operation) (*Receipt, error) {
	var r *Receipt
	var dropped error
	err := poll(ctx, func() (bool, error) {
		err := call(ctx, c.bundler, &r, "eth_getUserOperationReceipt", o.Hash)
		if r == nil { // Opermit answers with an error, others may not
			dropped = c.dropped(ctx, o.Hash)
		}
		return err == nil && r != nil || dropped != nil, err
	})
	if err = cmp.Or(dropped, err); err != nil {
		return nil, err
	}
	if !r.Success { // ERC-7769 has the bytes the call reverted with, so none when it ran out of gas
		_, reason := aa.DecodeRevert(eth.Bytes(r.Reason))
		if reason == "" {
			if known := c.lookUp(ctx, o.Hash).Operations; len(known) > 0 {
				reason = known[0].Reason
			}
		}
		r.Reason = cmp.Or(reason, "it gave no reason")
	}
	return r, poll(ctx, func() (bool, error) {
		out, err := c.read(ctx, nonce(o.op.Sender))
		return err == nil && number(out[0]).Cmp(o.op.Nonce) > 0, err
	})
}

// site is the address of the Opermit that the bundler belongs to, or "" for
// another bundler.
func (c *Client) site() string {
	site, ok := strings.CutSuffix(c.bundler.URL, "/rpc")
	if !ok {
		return ""
	}
	return site
}

// Page returns the address of the page about an operation, or "" if the bundler
// is not an Opermit.
func (c *Client) Page(hash string) string {
	if site := c.site(); site != "" {
		return site + "/op/" + hash
	}
	return ""
}

// ErrDropped is the error for an operation that the bundler gave up.
var ErrDropped = errors.New("the bundler dropped the operation")

// lookUp asks Opermit's API what became of an operation. JSON-RPC has no method
// for that, so of other bundlers it says nothing.
func (c *Client) lookUp(ctx context.Context, hash string) (reply struct {
	Operations []struct{ Reason string }
	Pool       struct{ State, Reason string }
}) {
	site := c.site()
	if site == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, site+"/api/v1/operations/"+hash, nil)
	if err != nil {
		return
	}
	res, err := c.bundler.HTTP.Do(req)
	if err != nil {
		return
	}
	defer res.Body.Close()
	json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply)
	return
}

// dropped reports whether an operation will not be included any more.
func (c *Client) dropped(ctx context.Context, hash string) error {
	if p := c.lookUp(ctx, hash).Pool; p.State == "dropped" || p.State == "failed" {
		return fmt.Errorf("%w: %s", ErrDropped, p.Reason)
	}
	return nil
}

// What Check finds, other than no answer.
var (
	ErrOtherKey  = errors.New("another key signs for")
	ErrNoAccount = errors.New("there is no ML-DSA-44 account at")
)

// Check reports an error unless the public key signs for the account now. It
// expands the key itself and compares it with what the account stores. The
// Signer it returns shows whether an ECDSA key has to sign as well.
func (c *Client) Check(ctx context.Context, account string, publicKey []byte) (*Signer, error) {
	expanded, err := Expand(publicKey)
	if err != nil {
		return nil, err
	}
	out, err := c.read(ctx, code(account), view(account, "signer()"))
	var refused *eth.Error
	reverted := errors.As(err, &refused) && refused.Code == 3 // a contract without signer()
	if err != nil && !reverted {
		return nil, err
	}
	if reverted || len(out[0]) == 0 {
		return nil, fmt.Errorf("%w %s", ErrNoAccount, Checksum(account))
	}
	// Any contract can claim to have a signer. An account has the code that the
	// creation code returns.
	made := slices.Concat(eth.Bytes(strings.TrimSpace(creation)), encode(EntryPoint), out[1], make([]byte, 32))
	runtime, err := c.read(ctx, eth.Request{Method: "eth_call", Params: []any{map[string]string{"input": eth.Hex(made)}, "latest"}})
	switch {
	case err != nil:
		return nil, err
	case len(out[1]) != 128 || !bytes.Equal(out[0], runtime[0]) || !aa.ReadsKey(eth.Hex(out[1][12:32])):
		return nil, fmt.Errorf("%w %s", ErrNoAccount, Checksum(account))
	case !bytes.Equal(out[1][64:96], eth.Keccak(expanded)):
		return nil, fmt.Errorf("%w %s", ErrOtherKey, Checksum(account))
	}
	s := &Signer{Verifier: eth.Hex(out[1][12:32]), Key: eth.Hex(out[1][44:64]), KeyHash: [32]byte(out[1][64:96])}
	if ecdsa := out[1][108:]; number(ecdsa).Sign() != 0 {
		s.ECDSA = eth.Hex(ecdsa)
	}
	return s, nil
}

// PublishKey stores the account's public key on the chain with a transaction of an
// ordinary wallet, for a bundler that does not take the 20,545 bytes in an
// operation. It returns the transaction's hash, or "" if the key is there.
func (c *Client) PublishKey(ctx context.Context, a *Account, walletKey string) (string, error) {
	wallet, err := parseECDSA(walletKey)
	if err != nil {
		return "", fmt.Errorf("WALLET_KEY is %w", err)
	}
	s, err := c.State(ctx, a)
	if err != nil || s.KeyExists {
		return "", err
	}
	if !s.HasFactory {
		return "", errNoFactory(a)
	}
	deploy, err := a.DeployKey()
	if err != nil {
		return "", err
	}
	from := eth.Address(wallet.PubKey())
	tx := map[string]string{"from": from, "to": deploy.To, "input": eth.Hex(deploy.Data)}
	fees, _, err := c.fees(ctx)
	if err != nil {
		return "", err
	}
	out, err := c.read(ctx, balance(from), eth.Request{Method: "eth_estimateGas", Params: []any{tx}})
	if err != nil {
		return "", err
	}
	gas := number(out[1]).Uint64()
	gas = min(gas+gas/10, maxGas)
	price := new(big.Int).SetUint64(gas * fees.Max) // both have a limit
	if lacks := price.Sub(price, number(out[0])); lacks.Sign() > 0 {
		return "", fmt.Errorf("the wallet %s lacks %s QMS for the transaction", Checksum(from), Amount(lacks))
	}
	n, err := c.node.Nonce(ctx, from, "pending")
	if err != nil {
		return "", reached(c.node, err)
	}
	raw, hash := eth.UnsignedTx{ChainID: a.Chain, Nonce: n, Fees: fees, Gas: gas, To: deploy.To, Input: deploy.Data}.Sign(wallet)
	if err := c.node.SendRaw(ctx, raw); err != nil {
		return "", reached(c.node, err)
	}
	var rc *eth.Receipt
	err = poll(ctx, func() (bool, error) {
		rc, err = c.node.Receipt(ctx, hash)
		return err == nil && rc != nil, err
	})
	if err == nil && rc.Status != 1 {
		err = fmt.Errorf("transaction %s reverted", hash)
	}
	return hash, err
}

// Amount writes wei as QMS.
func Amount(wei *big.Int) string {
	s := fmt.Sprintf("%019d", wei)
	return strings.TrimSuffix(strings.TrimRight(s[:len(s)-18]+"."+s[len(s)-18:], "0"), ".")
}

// ParseAmount reads an amount of QMS, such as 0.05, as wei.
func ParseAmount(s string) (*big.Int, error) {
	whole, part, _ := strings.Cut(s, ".")
	n, ok := new(big.Int).SetString(whole+part+strings.Repeat("0", max(0, 18-len(part))), 10)
	if !ok || strings.ContainsAny(s, "+-_") || whole == "" || len(part) > 18 || n.BitLen() > 128 {
		return nil, fmt.Errorf("%q is not an amount of QMS, such as 0.05", s)
	}
	return n, nil
}
