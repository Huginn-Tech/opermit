// Command cupel-account creates and uses ERC-4337 accounts on QMS that an
// ML-DSA-44 key controls.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"github.com/Huginn-Tech/cupel/account"
	"github.com/Huginn-Tech/cupel/internal/eth"
)

const usage = `cupel-account creates and uses ML-DSA-44 smart accounts on QMS Testnet.

  new [--ecdsa] [--recovery recovery.json] key.json     make a key and its account
  send [--wait] [--json] key.json [to amount [data]]    make a call; the first creates the account
  show [--json] key.json                                read the account from the chain
  doctor [key.json]                                     say what is missing and what to do next
  rotate [--recovery recovery.json] key.json new.json   replace the account's key
  recover account recovery.json new.json                replace a lost key, with a delay of two days
  check account public-key                              compare a public key with the account's
  deploy-key key.json                                   publish the key from the wallet WALLET_KEY
  placeholder [--ecdsa]                                 print a signature to estimate gas with

amount is in QMS and data in hex. public-key is hex or a file that holds it.
With --ecdsa an ECDSA key has to sign next to the ML-DSA-44 key.
RPC_URL and BUNDLER_URL replace the public endpoints.
`

const (
	chain = 19480 // QMS Testnet
	page  = "https://cupel.huginn.tech/op/"

	waitTime = 5 * time.Minute // for one operation
)

// tool is one run of the command.
type tool struct {
	*account.Client
	both     bool   // --ecdsa
	recovery string // --recovery
	wait     bool
	json     bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err := run(ctx, os.Args[1:])
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", explain(err))
		os.Exit(1)
	}
}

var errUsage = errors.New("usage")

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	t := &tool{Client: account.NewClient(
		env("RPC_URL", "https://rpc.testnet.qms.finance"), env("BUNDLER_URL", "https://cupel.huginn.tech/rpc"))}
	name, rest := args[0], args[1:]
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.Usage = func() {} // main prints it
	least, most := 1, 1
	action := map[string]func(context.Context, []string) error{
		"new": t.create, "send": t.send, "show": t.show, "doctor": t.doctor, "rotate": t.rotate,
		"recover": t.recover, "check": t.check, "deploy-key": t.deployKey, "placeholder": t.placeholder,
	}[name]
	switch name {
	case "new":
		flags.BoolVar(&t.both, "ecdsa", false, "")
		flags.StringVar(&t.recovery, "recovery", "", "")
	case "send":
		most = 4
		flags.BoolVar(&t.wait, "wait", false, "")
		flags.BoolVar(&t.json, "json", false, "")
	case "show":
		flags.BoolVar(&t.json, "json", false, "")
	case "doctor":
		least = 0
	case "rotate":
		least, most = 2, 2
		flags.StringVar(&t.recovery, "recovery", "", "")
	case "recover":
		least, most = 3, 3
	case "check":
		least, most = 2, 2
	case "placeholder":
		least, most = 0, 0
		flags.BoolVar(&t.both, "ecdsa", false, "")
	}
	// Flags may stand anywhere, also behind the names.
	var names []string
	for len(rest) > 0 {
		if flags.Parse(rest) != nil {
			return errUsage // the flag package has said why
		}
		if rest = flags.Args(); len(rest) > 0 {
			names, rest = append(names, rest[0]), rest[1:]
		}
	}
	if action == nil || len(names) < least || len(names) > most {
		return errUsage
	}
	return action(ctx, names)
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// self is how the user starts this command.
func self() string {
	if strings.Contains(os.Args[0], "go-build") {
		return "go run github.com/Huginn-Tech/cupel/cmd/cupel-account@latest"
	}
	return "cupel-account"
}

func load(name string) (*account.Account, error) {
	if info, err := os.Stat(name); err == nil && runtime.GOOS != "windows" && info.Mode()&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "Others can read %s. Run: chmod 600 %s\n", name, name)
	}
	return account.Load(name)
}

func (t *tool) create(ctx context.Context, names []string) error {
	key, err := account.NewKey(t.both)
	if err != nil {
		return err
	}
	recovery, err := t.recoveryHash(t.both)
	if err != nil {
		return err
	}
	a, err := account.New(chain, account.Factory, key, recovery)
	if err != nil {
		return err
	}
	if err := a.Save(names[0]); err != nil {
		return err
	}
	fmt.Printf("Account   %s\n", account.Checksum(a.Address))
	fmt.Printf("Key file  %s, the only copy of its key: keep it safe\n", names[0])
	fmt.Printf("Next      %s send --wait %s\n", self(), names[0])
	return nil
}

// recoveryHash reads the file of --recovery, if there is one.
func (t *tool) recoveryHash(both bool) (none [32]byte, err error) {
	if t.recovery == "" {
		return none, nil
	}
	a, err := load(t.recovery)
	if err != nil {
		return none, err
	}
	s, err := a.Key.Signer(a.Factory)
	if err == nil && both && s.ECDSA == "" {
		return none, fmt.Errorf("%s has no ECDSA key, and the account asks for one in a recovery too: make it with new --ecdsa", t.recovery)
	}
	return s.Hash(), err
}

func (t *tool) send(ctx context.Context, names []string) error {
	if len(names) == 2 { // an address without an amount
		return errUsage
	}
	a, err := load(names[0])
	if err != nil {
		return err
	}
	var calls []account.Call
	if names = names[1:]; len(names) > 0 {
		var c account.Call
		if c.To, err = account.ParseAddress(names[0]); err != nil {
			return err
		}
		if c.Value, err = account.ParseAmount(names[1]); err != nil {
			return err
		}
		if len(names) == 3 {
			if c.Data = eth.Bytes(names[2]); len(c.Data) == 0 || len(c.Data)*2 != len(strings.TrimPrefix(names[2], "0x")) {
				return fmt.Errorf("%q is not data in hex", names[2])
			}
		}
		calls = append(calls, c)
	}
	op, err := t.deliver(ctx, a, calls...)
	if err != nil {
		return err
	}
	payer := "the account"
	if op.Sponsored {
		payer = "the paymaster"
	}
	out := map[string]any{"account": account.Checksum(a.Address), "userOpHash": op.Hash, "sponsored": op.Sponsored, "url": page + op.Hash}
	if !t.json {
		fmt.Printf("Account    %s\nOperation  %s\nGas        paid by %s\nPage       %s\n", account.Checksum(a.Address), op.Hash, payer, page+op.Hash)
	}
	if t.wait {
		var r *account.Receipt
		if r, err = t.included(ctx, op); r != nil {
			out["success"], out["transactionHash"], out["block"], out["gasUsed"] = r.Success, r.Tx.Hash, r.Tx.Block, r.GasUsed
			if !t.json && r.Success {
				fmt.Printf("Included   in block %d with %d gas\n", r.Tx.Block, r.GasUsed)
			}
		}
	}
	if t.json {
		json.NewEncoder(os.Stdout).Encode(out)
	}
	return err
}

// deliver prepares an operation and hands it to the bundler. When the price
// rose in between it does so once more: only one of the two can be included,
// since they have the same nonce.
func (t *tool) deliver(ctx context.Context, a *account.Account, calls ...account.Call) (*account.Operation, error) {
	for try := 1; ; try++ {
		op, err := t.Prepare(ctx, a, calls...)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(os.Stderr, "Sending operation %s\n", op.Hash)
		if err = t.Send(ctx, op); err == nil {
			return op, nil
		}
		if try == 2 || !strings.HasPrefix(refusal(err), "maxFeePerGas must be") {
			return nil, err
		}
	}
}

func (t *tool) included(ctx context.Context, op *account.Operation) (*account.Receipt, error) {
	fmt.Fprintln(os.Stderr, "Waiting for a block")
	ctx, cancel := context.WithTimeout(ctx, waitTime)
	defer cancel()
	r, err := t.Wait(ctx, op)
	switch {
	case errors.Is(err, account.ErrDropped):
		return nil, fmt.Errorf("%w. Run the command again", err)
	case r == nil:
		return nil, fmt.Errorf("the operation was accepted, but no receipt came (%v). See %s before you send again", err, page+op.Hash)
	case !r.Success:
		return r, fmt.Errorf("the operation was included, but its call failed: %s. See %s", r.Reason, page+op.Hash)
	}
	return r, err
}

// do sends an operation and waits until it is included.
func (t *tool) do(ctx context.Context, what string, a *account.Account, calls ...account.Call) error {
	fmt.Println(what)
	op, err := t.deliver(ctx, a, calls...)
	if err != nil {
		return err
	}
	_, err = t.included(ctx, op)
	return err
}

func (t *tool) show(ctx context.Context, names []string) error {
	a, err := load(names[0])
	if err != nil {
		return err
	}
	s, err := t.State(ctx, a)
	if err != nil {
		return err
	}
	if t.json {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"account": account.Checksum(a.Address), "chainId": a.Chain, "factory": account.Checksum(a.Factory),
			"publicKey": eth.Hex(a.Key.Public()), "exists": s.Exists, "signs": s.Signs, "ecdsa": s.Both, "balance": s.Balance.String(),
			"deposit": s.Deposit.String(), "nonce": s.Nonce.String(), "epoch": s.Epoch, "recovery": eth.Hex(s.Recovery[:]), "recoveryReadyAt": s.ReadyAt,
		})
	}
	fmt.Printf("Account   %s\n", account.Checksum(a.Address))
	fmt.Printf("Balance   %s QMS\n", account.Amount(s.Balance))
	if s.Deposit.Sign() > 0 {
		fmt.Printf("Deposit   %s QMS in the EntryPoint, for gas\n", account.Amount(s.Deposit))
	}
	if !s.Exists {
		fmt.Println("State     not created yet: the first send does that")
		return nil
	}
	signs := "this file's key signs for it"
	if !s.Signs {
		signs = "another key signs for it, not this file's"
	}
	fmt.Printf("State     created, %s\n", signs)
	fmt.Printf("Changes   %d\n", s.Epoch)
	recovery := "none"
	if s.Recovery != [32]byte{} {
		recovery = "set"
	}
	if s.Pending != [32]byte{} {
		recovery = fmt.Sprintf("another key takes over from %s. Stop it with rotate --recovery", when(s.ReadyAt))
	}
	fmt.Printf("Recovery  %s\n", recovery)
	return nil
}

func when(unix int64) string { return time.Unix(unix, 0).UTC().Format("2 January 15:04 UTC") }

// doctor goes through a send up to the point where it would leave.
func (t *tool) doctor(ctx context.Context, names []string) error {
	name := "key.json"
	var a *account.Account
	var err error
	if len(names) == 1 {
		name = names[0]
		a, err = load(name)
	} else {
		var key *account.Key
		if key, err = account.NewKey(false); err == nil {
			a, err = account.New(chain, account.Factory, key, [32]byte{})
		}
	}
	if err != nil {
		return err
	}
	s, err := t.State(ctx, a)
	if err != nil {
		return err
	}
	yes := map[bool]string{true: "yes", false: "no"}
	fmt.Printf("Endpoints  both answer, on chain %d\n", a.Chain)
	fmt.Printf("Factory    %s, deployed: %s\n", account.Checksum(a.Factory), yes[s.HasFactory])
	if len(names) == 1 {
		fmt.Printf("Account    %s, created: %s\n", account.Checksum(a.Address), yes[s.Exists])
		fmt.Printf("Balance    %s QMS\n", account.Amount(s.Balance))
	}
	op, err := t.Prepare(ctx, a)
	var unfunded *account.Unfunded
	switch {
	case errors.As(err, &unfunded):
		fmt.Println("Gas        paid by the account")
		if len(names) == 1 {
			fmt.Printf("Next       send at least %s QMS to %s\n", account.Amount(unfunded.Missing), account.Checksum(a.Address))
			return nil
		}
	case err != nil:
		return err
	case op.Sponsored:
		fmt.Println("Gas        paid by the paymaster")
	default:
		fmt.Println("Gas        paid by the account")
	}
	next := "send --wait " + name
	if len(names) == 0 {
		next = "new " + name
	}
	fmt.Printf("Next       %s %s\n", self(), next)
	return nil
}

// successor loads or makes the file with the key an account is to get. The
// file is there before anything is sent: a key that was only in memory when
// the chain accepted it would lock the account. A second run takes it up again.
func (t *tool) successor(ctx context.Context, name string, of *account.Account, s *account.State) (*account.Account, *account.State, error) {
	next, err := load(name)
	if errors.Is(err, fs.ErrNotExist) {
		copied := *of
		next = &copied
		next.Epoch = s.Epoch + 1
		if next.Key, err = account.NewKey(s.Both); err == nil {
			err = next.Save(name)
		}
	}
	if err != nil {
		return nil, nil, err
	}
	if next.Address != of.Address {
		return nil, nil, fmt.Errorf("%s belongs to another account, %s: choose another name", name, account.Checksum(next.Address))
	}
	n, err := t.State(ctx, next)
	if err == nil && !n.Signs && next.Epoch != n.Epoch+1 {
		// An operation that this key signed and nobody included would count again.
		err = fmt.Errorf("%s holds a key from before the last change, and a key must not return: choose another name", name)
	}
	return next, n, err
}

func (t *tool) rotate(ctx context.Context, names []string) error {
	a, err := load(names[0])
	if err != nil {
		return err
	}
	s, err := t.State(ctx, a)
	if err != nil {
		return err
	}
	if !s.Exists {
		return errors.New("the account does not exist yet. Make a new key file instead")
	}
	recovery := s.Recovery
	if t.recovery != "" {
		if recovery, err = t.recoveryHash(s.Both); err != nil {
			return err
		}
	}
	next, n, err := t.successor(ctx, names[1], a, s)
	if err != nil {
		return err
	}
	if !n.Signs {
		var calls []account.Call
		if !n.KeyExists {
			deploy, err := next.DeployKey()
			if err != nil {
				return err
			}
			calls = append(calls, deploy)
		}
		replace, err := next.Replace(s.Epoch, recovery)
		if err != nil {
			return err
		}
		if err := t.do(ctx, "Replacing the key", a, append(calls, replace)...); err != nil {
			return err
		}
	} else if s.Signs {
		return fmt.Errorf("%s holds the key the account has now: choose another name", names[1])
	}
	fmt.Printf("%s signs for %s now. The key in %s does not any more\n", names[1], account.Checksum(a.Address), names[0])
	return nil
}

func (t *tool) recover(ctx context.Context, names []string) error {
	address, err := account.ParseAddress(names[0])
	if err != nil {
		return err
	}
	by, err := load(names[1])
	if err != nil {
		return err
	}
	lost := &account.Account{Chain: by.Chain, Address: address, Factory: by.Factory, Key: by.Key}
	s, err := t.State(ctx, lost)
	if err != nil {
		return err
	}
	signer, err := by.Key.Signer(by.Factory)
	if err != nil {
		return err
	}
	if !s.Exists {
		return fmt.Errorf("there is no account at %s", account.Checksum(address))
	}
	if s.Recovery != signer.Hash() {
		return fmt.Errorf("%s does not name the key in %s for its recovery", account.Checksum(address), names[1])
	}
	next, s, err := t.successor(ctx, names[2], lost, s)
	if err != nil {
		return err
	}
	takeover, err := next.Takeover(s.Recovery)
	if err != nil {
		return err
	}
	switch {
	case s.Signs:
	case s.Pending == takeover && time.Now().Unix() < s.ReadyAt:
		fmt.Printf("The recovery is under way: run the same command again from %s\n", when(s.ReadyAt))
		return nil
	case s.Pending == takeover:
		finish, err := next.FinishRecovery(s.Recovery)
		if err != nil {
			return err
		}
		if err := t.do(ctx, "Finishing the recovery", by, finish); err != nil {
			return err
		}
	case s.Pending != [32]byte{}:
		return fmt.Errorf("a recovery for a key that is not in %s is under way", names[2])
	default:
		return t.startRecovery(ctx, by, next, s)
	}
	fmt.Printf("%s signs for %s now\n", names[2], account.Checksum(address))
	return nil
}

// startRecovery sends from the account of the recovery key, so that no wallet
// is needed. One operation has no room for two keys, so each goes in its own.
func (t *tool) startRecovery(ctx context.Context, by, next *account.Account, s *account.State) error {
	own, err := t.State(ctx, by)
	if err != nil {
		return err
	}
	if !own.Exists {
		if err := t.do(ctx, "Creating the account of the recovery key", by); err != nil {
			return err
		}
	}
	if !s.KeyExists {
		deploy, err := next.DeployKey()
		if err != nil {
			return err
		}
		if err := t.do(ctx, "Publishing the new key", by, deploy); err != nil {
			return err
		}
	}
	start, err := next.StartRecovery(by, s.Epoch, s.Recovery)
	if err != nil {
		return err
	}
	if err := t.do(ctx, "Starting the recovery", by, start); err != nil {
		return err
	}
	if s, err = t.State(ctx, next); err != nil {
		return err
	}
	fmt.Printf("The recovery has started. To finish it, run the same command again from %s\n", when(s.ReadyAt))
	return nil
}

func (t *tool) check(ctx context.Context, names []string) error {
	address, err := account.ParseAddress(names[0])
	if err != nil {
		return err
	}
	text := names[1]
	if b, err := os.ReadFile(text); err == nil {
		text = strings.TrimSpace(string(b))
	}
	signer, err := t.Check(ctx, address, eth.Bytes(text))
	if err != nil {
		return err
	}
	with := ""
	if signer.ECDSA != "" {
		with = ", together with the ECDSA key of " + account.Checksum(signer.ECDSA)
	}
	fmt.Printf("Yes, this ML-DSA-44 key signs for %s%s\n", account.Checksum(address), with)
	return nil
}

func (t *tool) deployKey(ctx context.Context, names []string) error {
	a, err := load(names[0])
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, waitTime)
	defer cancel()
	tx, err := t.PublishKey(ctx, a, os.Getenv("WALLET_KEY"))
	if err != nil {
		return err
	}
	if tx != "" {
		fmt.Printf("Transaction  %s\n", tx)
	}
	fmt.Printf("The key of %s is on the chain\n", account.Checksum(a.Address))
	return nil
}

func (t *tool) placeholder(context.Context, []string) error {
	fmt.Println(eth.Hex(account.PlaceholderFor(t.both)))
	return nil
}

// refusal returns what an endpoint answered when it refused a call, or "".
func refusal(err error) string {
	var e *eth.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return ""
}

// explain adds what to do to the refusals a user can do something about.
func explain(err error) string {
	why := refusal(err)
	has := func(s string) bool { return strings.Contains(why, s) }
	switch {
	case has("maxFeePerGas must be"):
		return "the price of gas is rising: " + why + ". Run the command again in a minute"
	case has("replacement underpriced"), has("already being included"), has("AA25"):
		return "an earlier operation of this account is not settled yet. Run the command again in a minute"
	case has("operation is larger than"):
		return why + ". Publish the key first with deploy-key, or use another BUNDLER_URL"
	}
	return err.Error()
}
