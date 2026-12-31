// Command opermit-account creates and uses ERC-4337 accounts on QMS that an
// ML-DSA-44 key controls.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

const usage = `opermit-account creates and uses ML-DSA-44 smart accounts on QMS Testnet.

  new [--ecdsa] [--recovery recovery.json] key.json     make a key and its account
  send [--wait] [--json] key.json [to amount [data]]    make a call; the first creates the account
  show [--json] key.json                                read the account from the chain
  doctor [key.json [to amount [data]]]                  check whether that send would succeed, without sending
  rotate [--recovery recovery.json] key.json new.json   replace the account's key
  recover account recovery.json new.json                replace a lost key, with a delay of two days
  check account public-key                              compare a public key with the account's
  deploy-key key.json                                   publish its public key; the wallet WALLET_KEY pays
  placeholder [--ecdsa]                                 print a signature to estimate gas with

amount is in QMS and data in hex. public-key is hex, a file with it, or a key file.
With --ecdsa an ECDSA key must sign as well as the ML-DSA-44 key.
RPC_URL and BUNDLER_URL replace the public endpoints.
`

const (
	chain    = 19480           // QMS Testnet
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
	if wrong := misuse(""); errors.As(err, &wrong) {
		fmt.Fprintf(os.Stderr, "%s\n\n%s", wrong, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", explain(err))
		os.Exit(1)
	}
}

// misuse is what is wrong with the arguments. The usage follows it.
type misuse string

func (m misuse) Error() string { return string(m) }

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return misuse("expected a command")
	}
	t := &tool{Client: account.NewClient(
		env("RPC_URL", "https://rpc.testnet.qms.finance"), env("BUNDLER_URL", "https://opermit.huginn.tech/rpc"))}
	name, rest := args[0], args[1:]
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard) // main prints the usage
	least, most := 1, 1
	action := map[string]func(context.Context, []string) error{
		"new": t.create, "send": t.send, "show": t.show, "doctor": t.doctor, "rotate": t.rotate,
		"recover": t.recover, "check": t.check, "deploy-key": t.deployKey, "placeholder": t.placeholder,
	}[name]
	switch name {
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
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
		least, most = 0, 4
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
	if action == nil {
		return misuse("unknown command " + name)
	}
	// Flags may stand anywhere, also behind the names.
	var names []string
	for len(rest) > 0 {
		switch err := flags.Parse(rest); {
		case errors.Is(err, flag.ErrHelp):
			fmt.Print(usage)
			return nil
		case err != nil:
			return misuse(err.Error())
		}
		if rest = flags.Args(); len(rest) > 0 {
			names, rest = append(names, rest[0]), rest[1:]
		}
	}
	switch {
	case len(names) < least:
		return misuse("too few arguments for " + name)
	case len(names) > most:
		return misuse("too many arguments for " + name)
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
		return "go run github.com/Huginn-Tech/opermit/cmd/opermit-account@latest"
	}
	return "opermit-account"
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
		return none, fmt.Errorf("%s has no ECDSA key, which the recovery of this account needs too: create it with new --ecdsa", t.recovery)
	}
	return s.Hash(), err
}

// parseHex returns nil for anything but whole bytes in hex.
func parseHex(s string) []byte {
	if b := eth.Bytes(s); len(b)*2 == len(strings.TrimPrefix(s, "0x")) {
		return b
	}
	return nil
}

// parseCall reads what stands behind a key file: an address, an amount and
// data, or nothing.
func parseCall(args []string) (calls []account.Call, err error) {
	switch len(args) {
	case 0:
		return nil, nil
	case 1:
		return nil, misuse("expected an amount after the address")
	}
	var c account.Call
	if c.To, err = account.ParseAddress(args[0]); err != nil {
		return nil, err
	}
	if c.Value, err = account.ParseAmount(args[1]); err != nil {
		return nil, err
	}
	if len(args) == 3 {
		if c.Data = parseHex(args[2]); len(c.Data) == 0 {
			return nil, fmt.Errorf("%q is not data in hex", args[2])
		}
	}
	return []account.Call{c}, nil
}

func (t *tool) send(ctx context.Context, names []string) error {
	calls, err := parseCall(names[1:])
	if err != nil {
		return err
	}
	a, err := load(names[0])
	if err != nil {
		return err
	}
	op, err := t.deliver(ctx, a, calls...)
	if err != nil {
		return err
	}
	payer := "the account"
	if op.Sponsored {
		payer = "the paymaster"
	}
	out := map[string]any{"account": account.Checksum(a.Address), "userOpHash": op.Hash, "sponsored": op.Sponsored}
	page := t.Page(op.Hash)
	if page != "" {
		out["url"] = page
	}
	if !t.json {
		fmt.Printf("Account    %s\nOperation  %s\nGas        paid by %s\n", account.Checksum(a.Address), op.Hash, payer)
		if page != "" {
			fmt.Printf("Page       %s\n", page)
		}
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
	at := cmp.Or(t.Page(op.Hash), op.Hash)
	switch {
	case errors.Is(err, account.ErrDropped):
		return nil, fmt.Errorf("%w. Run the command again", err)
	case r == nil:
		return nil, fmt.Errorf("the operation was accepted, but no receipt came (%v). Look up %s before you send again", err, at)
	case !r.Success:
		return r, fmt.Errorf("the operation was included, but its call failed: %s. See %s", r.Reason, at)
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

func when(unix int64) string { return time.Unix(unix, 0).UTC().Format("2 January 15:04:05 UTC") }

// doctor goes through a send up to the point where it would leave.
func (t *tool) doctor(ctx context.Context, names []string) error {
	name := "key.json"
	var a *account.Account
	var err error
	var calls []account.Call
	if len(names) > 0 {
		if calls, err = parseCall(names[1:]); err != nil {
			return err
		}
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
	fmt.Printf("Endpoints  both respond, on chain %d\n", a.Chain)
	fmt.Printf("Factory    %s, deployed: %s\n", account.Checksum(a.Factory), yes[s.HasFactory])
	if len(names) > 0 {
		fmt.Printf("Account    %s, created: %s\n", account.Checksum(a.Address), yes[s.Exists])
		fmt.Printf("Balance    %s QMS\n", account.Amount(s.Balance))
	}
	op, err := t.Prepare(ctx, a, calls...)
	var unfunded *account.Unfunded
	switch {
	case errors.As(err, &unfunded):
		if unfunded.Refused != nil {
			fmt.Printf("Gas        not sponsored: %s\n", unfunded.Refused)
		} else if len(names) == 0 {
			fmt.Println("Gas        paid by the account")
		}
		if len(names) > 0 {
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
	next := strings.Join(append([]string{"send --wait"}, names...), " ")
	if len(names) == 0 {
		next = "new " + name
	}
	fmt.Printf("Next       %s %s\n", self(), next)
	return nil
}

// successor loads or makes the file with the key an account is to get. The
// file is there before anything is sent: a key that was only in memory when
// the chain accepted it would lock the account. A second run takes it up again.
func (t *tool) successor(ctx context.Context, name string, of *account.Account, s *account.State, recovery [32]byte) (*account.Account, *account.State, error) {
	next, err := load(name)
	if errors.Is(err, fs.ErrNotExist) {
		copied := *of
		next = &copied
		next.Epoch, next.Recovery = s.Epoch+1, recovery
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
	// A new file made from an old one would not name a recovery key set since.
	if _, err := os.Stat(names[1]); !s.Signs && errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the key in %s does not sign for %s any more: use the file with the key that replaced it", names[0], account.Checksum(a.Address))
	}
	recovery := a.Recovery
	if t.recovery != "" {
		if recovery, err = t.recoveryHash(s.Both); err != nil {
			return err
		}
	} else if s.Signs && s.Recovery != recovery {
		return fmt.Errorf("the chain names another recovery key for %s than %s. Name the right one with --recovery", account.Checksum(a.Address), names[0])
	}
	next, n, err := t.successor(ctx, names[1], a, s, recovery)
	if err != nil {
		return err
	}
	if t.recovery != "" && next.Recovery != recovery {
		return fmt.Errorf("%s was made for another recovery key: choose another name", names[1])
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
		replace, err := next.Replace(s.Epoch, next.Recovery)
		if err != nil {
			return err
		}
		if err := t.do(ctx, "Replacing the key", a, append(calls, replace)...); err != nil {
			return err
		}
	} else if s.Signs {
		return fmt.Errorf("%s holds the key the account has now: choose another name", names[1])
	}
	fmt.Printf("%s signs for %s now. The key in %s no longer does\n", names[1], account.Checksum(a.Address), names[0])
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
	recovery := signer.Hash()
	if s.Recovery != recovery {
		return fmt.Errorf("the key in %s is not the recovery key of %s", names[1], account.Checksum(address))
	}
	next, s, err := t.successor(ctx, names[2], lost, s, recovery)
	if err != nil {
		return err
	}
	takeover, err := next.Takeover(recovery)
	if err != nil {
		return err
	}
	switch {
	case s.Signs:
	case s.Pending == takeover && time.Now().Unix() < s.ReadyAt:
		fmt.Printf("The recovery is under way: run the same command again from %s\n", when(s.ReadyAt))
		return nil
	case s.Pending == takeover:
		finish, err := next.FinishRecovery(recovery)
		if err != nil {
			return err
		}
		if err := t.do(ctx, "Finishing the recovery", by, finish); err != nil {
			return err
		}
	case s.Pending != [32]byte{}:
		return fmt.Errorf("a recovery for a key that is not in %s is under way", names[2])
	default:
		return t.startRecovery(ctx, by, next, s, recovery)
	}
	fmt.Printf("%s signs for %s now\n", names[2], account.Checksum(address))
	return nil
}

// startRecovery sends from the account of the recovery key, so that no wallet
// is needed. One operation has no room for two keys, so each goes in its own.
func (t *tool) startRecovery(ctx context.Context, by, next *account.Account, s *account.State, recovery [32]byte) error {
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
		if err := t.do(ctx, "Publishing the new public key", by, deploy); err != nil {
			return err
		}
	}
	start, err := next.StartRecovery(by, s.Epoch, recovery)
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
	key := parseHex(names[1])
	if b, err := os.ReadFile(names[1]); err == nil {
		key = parseHex(strings.TrimSpace(string(b)))
		if a, err := account.Load(names[1]); err == nil {
			key = a.Key.Public()
		}
	}
	if len(key) == 0 {
		return fmt.Errorf("%s is neither a public key in hex nor a file that holds one", names[1])
	}
	signer, err := t.Check(ctx, address, key)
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
	fmt.Printf("The public key of %s is on the chain\n", account.Checksum(a.Address))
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

const callFails = -32521 // of an estimate

// explain adds what to do to the refusals a user can do something about.
func explain(err error) string {
	var e *eth.Error
	why := refusal(err)
	has := func(s string) bool { return strings.Contains(why, s) }
	switch {
	case has("maxFeePerGas must be"):
		return "the price of gas is rising: " + why + ". Run the command again in a minute"
	case has("replacement underpriced"), has("already being included"), has("AA25"):
		return "an earlier operation of this account is not settled yet. Run the command again in a minute"
	case errors.As(err, &e) && e.Code == callFails:
		return "the call would fail: " + why
	case has("operation is larger than"):
		return why + ". Publish the public key first with deploy-key, or use another BUNDLER_URL"
	}
	return err.Error()
}
