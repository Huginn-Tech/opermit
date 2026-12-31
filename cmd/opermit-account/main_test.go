package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// fake is a node and a bundler in one. It includes each operation at once and
// keeps of the chain what the command reads.
type fake struct {
	t        *testing.T
	chain    string
	accounts map[string]*state
	keys     map[string]bool // key contracts
	ops      []aa.Op         // accepted, without repeats
	receipts map[string]bool
	record   string // what the API has of an operation
	sponsor  bool

	answer func(method string) (any, bool) // stands in for a reply when it returns true
	tamper func(method string, reply any) any
}

type state struct {
	exists          bool
	signer          []byte
	recovery        []byte
	pending         []byte
	epoch, ready, n int64
	wei             int64
}

const (
	paymaster = "0x00000000000000000000000000000000000000fe"
	beef      = "0x000000000000000000000000000000000000bEEF"
)

func selector(f string) string {
	return hex.EncodeToString(eth.Keccak([]byte(f))[:4])
}

const signerType = "(address,address,bytes32,address)"

func newFake(t *testing.T) *fake {
	f := &fake{t: t, chain: "0x4c18", sponsor: true, accounts: map[string]*state{}, keys: map[string]bool{}, receipts: map[string]bool{}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	t.Setenv("RPC_URL", s.URL)
	t.Setenv("BUNDLER_URL", s.URL+"/rpc")
	t.Chdir(t.TempDir())
	return f
}

func (f *fake) account(address string) *state {
	if f.accounts[address] == nil {
		f.accounts[address] = &state{recovery: make([]byte, 32), pending: make([]byte, 32)}
	}
	return f.accounts[address]
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/operations/0x") {
			f.t.Errorf("unexpected request of %s", r.URL)
		}
		fmt.Fprint(w, cmp.Or(f.record, `{"operations":[],"pool":{"state":"dropped","reason":"expired"}}`))
		return
	}
	var reqs []struct {
		ID     int
		Method string
		Params []json.RawMessage
	}
	if err := json.NewDecoder(r.Body).Decode(&reqs); err != nil {
		f.t.Error(err)
	}
	var out []map[string]any
	for _, q := range reqs {
		reply, replaced := any(nil), false
		if f.answer != nil {
			reply, replaced = f.answer(q.Method)
		}
		if !replaced {
			reply = f.call(q.Method, q.Params)
		}
		if f.tamper != nil {
			reply = f.tamper(q.Method, reply)
		}
		m := map[string]any{"id": q.ID, "result": reply}
		if e, refused := reply.(*eth.Error); refused {
			m = map[string]any{"id": q.ID, "error": map[string]any{"code": e.Code, "message": e.Message}}
		}
		out = append(out, m)
	}
	json.NewEncoder(w).Encode(out)
}

func (f *fake) call(method string, params []json.RawMessage) any {
	text := func(i int) (s string) {
		json.Unmarshal(params[i], &s)
		return s
	}
	code := func(exists bool) string {
		if exists {
			return "0x00"
		}
		return "0x"
	}
	switch method {
	case "eth_chainId":
		return f.chain
	case "eth_getCode":
		at := text(0)
		return code(at == account.Factory || f.keys[at] || f.account(at).exists)
	case "eth_getBalance":
		return fmt.Sprintf("%#x", f.account(text(0)).wei)
	case "eth_getBlockByNumber":
		return map[string]string{"number": "0x10", "baseFeePerGas": "0x7"}
	case "eth_maxPriorityFeePerGas":
		return "0x989680"
	case "eth_call":
		var tx struct{ To, Input string }
		json.Unmarshal(params[0], &tx)
		return f.view(tx.To, tx.Input[2:])
	case "eth_estimateUserOperationGas":
		var op struct{ Sender, CallData string }
		json.Unmarshal(params[0], &op)
		if args, ok := strings.CutPrefix(op.CallData, "0x"+selector("execute(address,uint256,bytes)")); ok {
			value := new(big.Int).SetBytes(eth.Bytes(args[64:128]))
			if value.Cmp(big.NewInt(f.account(strings.ToLower(op.Sender)).wei)) > 0 {
				return &eth.Error{Code: -32521, Message: "execution reverted"}
			}
		}
		return map[string]string{
			"preVerificationGas": "0x20000", "verificationGasLimit": "0x700000", "callGasLimit": "0x10000",
			"paymasterVerificationGasLimit": "0x9999", "paymasterPostOpGasLimit": "0x9999",
		}
	case "pm_getPaymasterStubData", "pm_getPaymasterData":
		if !f.sponsor {
			return &eth.Error{Code: -32601, Message: "method not available"}
		}
		var op map[string]any
		json.Unmarshal(params[0], &op)
		if op["maxPriorityFeePerGas"] != "0x1" || op["signature"] != nil || text(1) != account.EntryPoint || text(2) != f.chain {
			f.t.Errorf("%s of %v, %s, %s", method, op, text(1), text(2))
		}
		if method == "pm_getPaymasterStubData" {
			return map[string]string{"paymaster": paymaster, "paymasterData": "0x0000", "paymasterVerificationGasLimit": "0x7530", "paymasterPostOpGasLimit": "0x0"}
		}
		if op["callGasLimit"] != "0x10000" || op["paymasterVerificationGasLimit"] != "0x7530" {
			f.t.Errorf("approval asked for %v", op)
		}
		return map[string]string{"paymaster": paymaster, "paymasterData": "0xabcd"}
	case "eth_estimateGas":
		return "0x43e6f0"
	case "eth_getTransactionCount":
		return "0x0"
	case "eth_sendRawTransaction":
		raw := eth.Bytes(text(0))
		_, args, _ := bytes.Cut(raw, eth.Bytes(selector("deployKey(bytes)")))
		f.key(args[64:64+20545], make([]byte, 32))
		hash := eth.Hex(eth.Keccak(raw))
		f.receipts[hash] = true
		return hash
	case "eth_getTransactionReceipt":
		if !f.receipts[text(0)] {
			f.t.Errorf("no transaction %s", text(0))
		}
		return map[string]string{"status": "0x1"}
	case "eth_sendUserOperation":
		op, err := aa.ParseOp(params[0])
		if err != nil {
			f.t.Error(err)
		}
		return f.include(op)
	case "eth_getUserOperationReceipt":
		if !f.receipts[text(0)] {
			return nil
		}
		return map[string]any{"success": true, "actualGasUsed": "0x10", "receipt": map[string]string{"transactionHash": "0x01", "blockNumber": "0x11"}}
	}
	f.t.Errorf("unexpected call of %s", method)
	return nil
}

func (f *fake) view(to, input string) string {
	number := func(n int64) string { return fmt.Sprintf("0x%064x", n) }
	s := f.account(to)
	if to == account.EntryPoint {
		if input[:8] == selector("getNonce(address,uint192)") {
			return number(f.account("0x" + input[32:72]).n)
		}
		return number(0)
	}
	if to == "" {
		return "0x00" // the code of an account
	}
	if !s.exists {
		return "0x"
	}
	return map[string]string{
		selector("signer()"): eth.Hex(s.signer), selector("recovery()"): eth.Hex(s.recovery), selector("pending()"): eth.Hex(s.pending),
		selector("epoch()"): number(s.epoch), selector("readyAt()"): number(s.ready),
	}[input]
}

// include does what the EntryPoint and the contracts would.
func (f *fake) include(op aa.Op) any {
	hash := op.Hash("0.7", account.EntryPoint, big.NewInt(19480))
	if f.receipts[hash] {
		return hash
	}
	s := f.account(op.Sender)
	if op.Nonce.Int64() != s.n {
		return &eth.Error{Code: -32500, Message: "AA25 invalid account nonce"}
	}
	f.receipts[hash], f.ops, s.n = true, append(f.ops, op), s.n+1
	if len(op.InitCode) > 20545 { // createAccountWithKey(code, ecdsa, recovery, salt)
		args := op.InitCode[24:]
		s.exists, s.signer, s.recovery = true, f.key(args[160:160+20545], args[32:64]), args[64:96]
	} else if len(op.InitCode) > 0 { // createAccount(key, keyHash, ecdsa, recovery, salt)
		args := op.InitCode[24:]
		s.exists, s.recovery = true, args[96:128]
		s.signer = append(append(make([]byte, 12), eth.Bytes(account.Verifier)...), args[:96]...)
	}
	at := func(function string) []byte {
		_, args, _ := bytes.Cut(op.CallData, eth.Bytes(selector(function)))
		return args
	}
	if args := at("deployKey(bytes)"); args != nil {
		f.key(args[64:64+20545], make([]byte, 32))
	}
	if args := at("replaceKeys(" + signerType + ",bytes32,bytes)"); args != nil {
		s.signer, s.recovery, s.epoch = args[:128], args[128:160], s.epoch+1
	}
	for to, s := range f.accounts {
		if !bytes.Contains(op.CallData, eth.Bytes(to)) {
			continue
		}
		if args := at("startRecovery(" + signerType + ",bytes," + signerType + ",bytes32,bytes)"); args != nil {
			next := args[160:320] // the signer and the recovery
			s.pending, s.ready = eth.Keccak(next), time.Now().Add(48*time.Hour).Unix()
		}
		if args := at("finishRecovery(" + signerType + ",bytes32)"); args != nil {
			s.signer, s.pending, s.epoch = args[:128], make([]byte, 32), s.epoch+1
		}
	}
	return hash
}

// key deploys a key contract and returns the signer that uses it.
func (f *fake) key(code, ecdsa []byte) []byte {
	for _, name := range []string{"key.json", "new.json", "newer.json", "recovery.json", "third.json"} {
		a, err := account.Load(name)
		if err != nil {
			continue
		}
		if own, _ := account.Expand(a.Key.Public()); bytes.Equal(own, code) {
			s, _ := a.Key.Signer(a.Factory)
			f.keys[s.Key] = true
			b := append(make([]byte, 12), eth.Bytes(s.Verifier)...)
			b = append(append(b, make([]byte, 12)...), eth.Bytes(s.Key)...)
			return append(append(b, s.KeyHash[:]...), ecdsa...)
		}
	}
	f.t.Error("a key was sent that no file holds")
	return nil
}

// command runs the command and returns what it prints.
func command(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	err = run(context.Background(), args)
	os.Stdout, os.Stderr = stdout, stderr
	w.Close()
	out := <-done
	// Nothing the command prints may hold a secret.
	files, _ := filepath.Glob("*.json")
	for _, name := range files {
		b, _ := os.ReadFile(name)
		var f map[string]any
		json.Unmarshal(b, &f)
		if seed, _ := f["mldsaSeed"].(string); seed != "" && strings.Contains(out+fmt.Sprint(err), seed) {
			t.Errorf("%v printed the seed of %s", args, name)
		}
	}
	return out, err
}

// must runs a command that has to succeed and print the given words.
func must(t *testing.T, words string, args ...string) string {
	t.Helper()
	out, err := command(t, args...)
	if err != nil || !strings.Contains(out, words) {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// refused runs a command that has to fail with an explanation.
func refused(t *testing.T, words string, args ...string) {
	t.Helper()
	if out, err := command(t, args...); err == nil || !strings.Contains(explain(err), words) {
		t.Fatalf("%v: got %v, want %q\n%s", args, err, words, out)
	}
}

func signedBy(t *testing.T, op aa.Op, file string) {
	t.Helper()
	a, err := account.Load(file)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := mldsa.NewPublicKey(mldsa.MLDSA44(), a.Key.Public())
	if err != nil {
		t.Fatal(err)
	}
	hash := eth.Bytes(op.Hash("0.7", account.EntryPoint, big.NewInt(19480)))
	if err := mldsa.Verify(pub, hash, op.Signature, nil); err != nil {
		t.Errorf("signature of %s: %v", file, err)
	}
}

func TestFirstUse(t *testing.T) {
	f := newFake(t)
	must(t, "send --wait key.json", "new", "key.json")
	before, _ := os.ReadFile("key.json")
	if info, _ := os.Stat("key.json"); runtime.GOOS != "windows" && info.Mode() != 0o600 {
		t.Errorf("key file mode %v", info.Mode())
	}
	refused(t, "exists already", "new", "key.json")
	if after, _ := os.ReadFile("key.json"); !bytes.Equal(before, after) {
		t.Error("new changed a key file")
	}
	must(t, "paid by the paymaster", "doctor", "key.json")
	if len(f.ops) != 0 {
		t.Fatal("doctor sent an operation")
	}

	// The first operation creates the account and is paid for.
	out := must(t, "", "send", "key.json", beef, "0", "--wait", "--json")
	var res map[string]any
	if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &res); err != nil {
		t.Fatal(err)
	}
	op := f.ops[0]
	if res["success"] != true || res["sponsored"] != true || res["userOpHash"] != op.Hash("0.7", account.EntryPoint, big.NewInt(19480)) {
		t.Errorf("got %v", res)
	}
	signedBy(t, op, "key.json")
	if op.Paymaster() != paymaster || !bytes.HasSuffix(op.PaymasterAndData, []byte{0xab, 0xcd}) || len(op.InitCode) < 20545 {
		t.Errorf("paymaster %x, %d bytes of initCode", op.PaymasterAndData, len(op.InitCode))
	}

	// An account with a balance pays for itself.
	f.account(op.Sender).wei = 1e18
	must(t, "paid by the account", "send", "key.json", beef, "0.5", "0x1234")
	op = f.ops[1]
	signedBy(t, op, "key.json")
	value, _ := new(big.Int).SetString("500000000000000000", 10)
	if len(op.InitCode)+len(op.PaymasterAndData) != 0 || !bytes.Equal(op.CallData[36:68], value.FillBytes(make([]byte, 32))) {
		t.Errorf("second operation %v", op.Fields("0.7"))
	}
	must(t, "this file's key signs for it", "show", "key.json")

	// The file is read whole or not at all.
	os.WriteFile("bad.json", bytes.Replace(before, []byte(`"factoryData": "0x`), []byte(`"factoryData": "0x00`), 1), 0o600)
	refused(t, "damaged", "show", "bad.json")
	os.WriteFile("bad.json", bytes.Replace(before, []byte("mldsaSeed"), []byte("noSeed"), 1), 0o600)
	refused(t, "holds no private key", "show", "bad.json")

	// Of an account with a wallet the file has only one of the two keys.
	os.WriteFile("wallet.json", bytes.Replace(before, []byte(`"mldsaSeed"`), []byte(`"ecdsa": "`+beef+`", "mldsaSeed"`), 1), 0o600)
	for _, args := range [][]string{{"show", "wallet.json"}, {"send", "wallet.json"}, {"rotate", "wallet.json", "next.json"}, {"new", "--recovery", "wallet.json", "next.json"}} {
		refused(t, "a wallet signs for as well", args...)
	}
}

func TestRotate(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "key.json")
	refused(t, "does not exist yet", "rotate", "key.json", "new.json")
	must(t, "Included", "send", "--wait", "key.json")

	// The new key is on the disk before the operation leaves, and a second run
	// takes it up.
	f.answer = func(method string) (any, bool) {
		return &eth.Error{Code: -32504, Message: "too many requests, try again in a minute"}, method == "eth_sendUserOperation"
	}
	refused(t, "too many requests", "rotate", "key.json", "new.json")
	saved, err := account.Load("new.json")
	if err != nil {
		t.Fatal(err)
	}
	f.answer = nil
	must(t, "new.json signs for "+account.Checksum(saved.Address), "rotate", "key.json", "new.json")
	signedBy(t, f.ops[1], "key.json")
	must(t, "new.json signs", "rotate", "key.json", "new.json")
	if len(f.ops) != 2 {
		t.Errorf("%d operations", len(f.ops))
	}

	refused(t, "does not sign", "send", "key.json")
	must(t, account.Checksum(saved.Address), "send", "--json", "new.json")
	signedBy(t, f.ops[2], "new.json")

	must(t, "", "new", "third.json")
	refused(t, "another account", "rotate", "new.json", "third.json")
	refused(t, "choose another name", "rotate", "new.json", "new.json")
	refused(t, "a key must not return", "rotate", "new.json", "key.json")
	must(t, "", "rotate", "new.json", "newer.json")
	refused(t, "a key must not return", "rotate", "newer.json", "new.json")
}

func TestRecover(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "recovery.json")
	refused(t, "no ECDSA key", "new", "--ecdsa", "--recovery", "recovery.json", "key.json")
	must(t, "", "new", "--recovery", "recovery.json", "key.json")
	must(t, "", "send", "key.json")
	lost, _ := account.Load("key.json")
	must(t, "", "new", "third.json")
	refused(t, "the key in third.json is not the recovery key of ", "recover", lost.Address, "third.json", "new.json")

	must(t, "The recovery has started", "recover", lost.Address, "recovery.json", "new.json")
	if len(f.ops) != 4 { // the first one, the account of the recovery key, the new key, the start
		t.Errorf("%d operations", len(f.ops))
	}
	must(t, "under way", "recover", lost.Address, "recovery.json", "new.json")
	must(t, "another key takes over", "show", "key.json")
	f.account(lost.Address).ready = 1
	must(t, "new.json signs", "recover", lost.Address, "recovery.json", "new.json")
	must(t, "new.json signs", "recover", lost.Address, "recovery.json", "new.json")
	must(t, "", "send", "new.json")
	refused(t, "does not sign", "send", "key.json")
	refused(t, "a key must not return", "recover", lost.Address, "recovery.json", "key.json")

	// The files after a recovery do not say how to create the account.
	must(t, "", "rotate", "new.json", "newer.json")
	must(t, "", "send", "newer.json")
	delete(f.accounts, lost.Address)
	refused(t, "does not say how to create it", "send", "newer.json")
}

// The recovery key is the one of the key file or of --recovery, also when the
// first run did not get through.
func TestRotateRecovery(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "recovery.json")
	must(t, "", "new", "third.json")
	must(t, "", "new", "key.json")
	must(t, "", "send", "key.json")
	a, _ := account.Load("key.json")
	f.answer = func(method string) (any, bool) {
		return &eth.Error{Code: -32504, Message: "too many"}, method == "eth_sendUserOperation"
	}
	refused(t, "too many", "rotate", "--recovery", "recovery.json", "key.json", "new.json")
	f.answer = nil
	refused(t, "was made for another recovery key", "rotate", "--recovery", "third.json", "key.json", "new.json")
	must(t, "new.json signs", "rotate", "key.json", "new.json")
	r, _ := account.Load("recovery.json")
	s, _ := r.Key.Signer(r.Factory)
	want := s.Hash()
	if !bytes.Equal(f.account(a.Address).recovery, want[:]) {
		t.Error("the second run lost the recovery key")
	}
	must(t, "new.json signs", "rotate", "--recovery", "recovery.json", "key.json", "new.json")
	must(t, "newer.json signs", "rotate", "new.json", "newer.json")
	if !bytes.Equal(f.account(a.Address).recovery, want[:]) {
		t.Error("the next key has no recovery key")
	}
	refused(t, "does not sign for", "rotate", "key.json", "fourth.json")
	if _, err := os.Stat("fourth.json"); err == nil {
		t.Error("a replaced key left a file for the next one")
	}
}

// states runs do before the nth reading of an account's state.
func states(f *fake, do func(n int)) {
	asked := 0
	f.answer = func(method string) (any, bool) {
		if method == "eth_chainId" { // twice a state: node and bundler
			if asked++; asked%2 == 1 {
				do(asked/2 + 1)
			}
		}
		return nil, false
	}
}

// What a key signs about the next one follows the key files, not the node.
func TestRotateFollowsFile(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "--ecdsa", "key.json")
	must(t, "", "send", "key.json")
	a, _ := account.Load("key.json")
	s := f.account(a.Address)
	none := s.recovery
	s.recovery = bytes.Repeat([]byte{0xee}, 32)
	refused(t, "names another recovery key", "rotate", "key.json", "new.json")
	if len(f.ops) != 1 {
		t.Error("the replacement was sent")
	}
	s.recovery = none

	both := s.signer
	states(f, func(n int) {
		s.signer = both
		if n == 1 {
			s.signer = append(bytes.Clone(both[:96]), make([]byte, 32)...)
		}
	})
	refused(t, "does not sign for", "rotate", "key.json", "new.json")
	f.answer, s.signer = nil, both
	must(t, "new.json signs", "rotate", "key.json", "new.json")
	if bytes.Equal(s.signer[96:], make([]byte, 32)) {
		t.Error("the account lost its ECDSA key")
	}
	must(t, "", "new", "--ecdsa", "recovery.json")
	must(t, "newer.json signs", "rotate", "--recovery", "recovery.json", "new.json", "newer.json")
}

func TestRecoverFollowsFile(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "recovery.json")
	must(t, "", "new", "--recovery", "recovery.json", "key.json")
	must(t, "", "send", "key.json")
	lost, _ := account.Load("key.json")
	s := f.account(lost.Address)
	own, other := s.recovery, bytes.Repeat([]byte{0xee}, 32)
	states(f, func(n int) {
		s.recovery = own
		if n == 2 {
			s.recovery = other
		}
	})
	must(t, "The recovery has started", "recover", lost.Address, "recovery.json", "new.json")
	last := f.ops[len(f.ops)-1].CallData
	if !bytes.Contains(last, eth.Bytes(selector("startRecovery("+signerType+",bytes,"+signerType+",bytes32,bytes)"))) {
		t.Fatal("the last operation starts no recovery")
	}
	if bytes.Contains(last, other) {
		t.Error("the recovery key approved a recovery that only the node named")
	}
}

func TestUnfunded(t *testing.T) {
	f := newFake(t)
	f.sponsor = false
	must(t, "", "new", "key.json")
	a, _ := account.Load("key.json")
	// 7,536,640 gas at about 10^7 wei, rounded up
	want := "end at least 0.0001 QMS to " + account.Checksum(a.Address)
	refused(t, want, "send", "key.json")
	must(t, want, "doctor", "key.json")
	refused(t, "end at least 2.0001 QMS", "send", "key.json", beef, "2")
	must(t, "end at least 2.0001 QMS", "doctor", "key.json", beef, "2")
	f.account(a.Address).wei = 1e18
	refused(t, "end at least 1.0001 QMS", "send", "key.json", beef, "2")
	must(t, "send --wait key.json "+beef+" 0.5", "doctor", "key.json", beef, "0.5")
	f.account(a.Address).wei = 0
	f.answer = func(method string) (any, bool) {
		return &eth.Error{Code: -32504, Message: "sponsorship for today is used up, more within 24 hours"}, method == "pm_getPaymasterStubData"
	}
	refused(t, "sponsorship for today is used up, more within 24 hours", "send", "key.json", beef, "0")
	must(t, "not sponsored: sponsorship for today is used up, more within 24 hours", "doctor", "key.json")
	if len(f.ops) != 0 {
		t.Error("an operation was sent that nobody pays for")
	}

	// What it asks for is enough, at the price of QMS Testnet.
	refuse := f.answer
	f.answer = func(method string) (any, bool) {
		if method == "eth_maxPriorityFeePerGas" {
			return "0x5f5e106", true
		}
		return refuse(method)
	}
	refused(t, "end at least 2.0008 QMS", "send", "key.json", beef, "2")
	f.account(a.Address).wei = 2_000_800_000_000_000_000
	must(t, "paid by the account", "send", "key.json", beef, "2")
}

// A call may send what the one before it brings in, such as unwrapped QMS.
func TestBatch(t *testing.T) {
	newFake(t)
	must(t, "", "new", "key.json")
	a, _ := account.Load("key.json")
	five, _ := account.ParseAmount("5")
	unwrap, pay := account.Call{To: beef, Data: eth.Bytes("0x2e1a7d4d")}, account.Call{To: beef, Value: five}
	c := account.NewClient(os.Getenv("RPC_URL"), os.Getenv("BUNDLER_URL"))
	if op, err := c.Prepare(context.Background(), a, unwrap, pay); err != nil || !op.Sponsored {
		t.Errorf("%+v, %v", op, err)
	}
	var unfunded *account.Unfunded
	if _, err := c.Prepare(context.Background(), a, pay, unwrap); !errors.As(err, &unfunded) {
		t.Error(err)
	}
}

// An interrupt ends the pause before the next try.
func TestInterrupt(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "key.json")
	a, _ := account.Load("key.json")
	c := account.NewClient(os.Getenv("RPC_URL"), os.Getenv("BUNDLER_URL"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	op, err := c.Prepare(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	f.answer = func(method string) (any, bool) {
		time.AfterFunc(100*time.Millisecond, cancel)
		return &eth.Error{Code: -32603, Message: "internal error"}, true
	}
	start := time.Now()
	err = c.Send(ctx, op)
	if err == nil || !strings.Contains(err.Error(), "may still have operation "+op.Hash) || time.Since(start) > time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

// A bundler with a lower limit gets the key from a wallet instead.
func TestDeployKey(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "key.json")
	refused(t, "WALLET_KEY is not a private key", "deploy-key", "key.json")
	t.Setenv("WALLET_KEY", "0x"+strings.Repeat("11", 32))
	refused(t, "the wallet 0x19E7E376E7C213B7E7e7e46cc70A5dD086DAff2A lacks", "deploy-key", "key.json")
	f.account("0x19e7e376e7c213b7e7e7e46cc70a5dd086daff2a").wei = 1e18
	must(t, "Transaction  0x", "deploy-key", "key.json")
	if out := must(t, "is on the chain", "deploy-key", "key.json"); strings.Contains(out, "Transaction") {
		t.Error("the key was deployed twice")
	}
	must(t, "", "send", "key.json")
	if n := len(f.ops[0].InitCode); n != 20+4+160 {
		t.Errorf("%d bytes of initCode", n)
	}
	must(t, "this file's key signs for it", "show", "key.json")
}

func TestEndpointLies(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "key.json")
	f.chain = "0x1"
	refused(t, "is on chain 1, the account on chain 19480", "send", "key.json")
	f.chain = "0x4c18"
	f.tamper = func(method string, reply any) any {
		if method == "eth_maxPriorityFeePerGas" {
			return "0xffffffffffff"
		}
		return reply
	}
	refused(t, "far above the usual price", "send", "key.json")
	if len(f.ops) != 0 {
		t.Fatal("an operation was sent")
	}
	f.tamper = func(method string, reply any) any {
		if method == "eth_sendUserOperation" {
			return "0x01"
		}
		return reply
	}
	refused(t, "under another hash", "send", "key.json")
}

// The price rises between the estimate and the send, and then an answer is
// lost. Each time one operation is included.
func TestSendAgain(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "key.json")
	sends := 0
	f.answer = func(method string) (any, bool) {
		if method == "eth_sendUserOperation" {
			sends++
		}
		return &eth.Error{Code: -32602, Message: "maxFeePerGas must be at least 9 and maxPriorityFeePerGas at least 1"}, method == "eth_sendUserOperation" && sends == 1
	}
	must(t, "", "send", "key.json")
	f.answer, sends = nil, 0
	f.tamper = func(method string, reply any) any {
		if method == "eth_sendUserOperation" {
			if sends++; sends == 1 {
				return &eth.Error{Code: -32603, Message: "internal error"}
			}
		}
		return reply
	}
	must(t, "", "send", "key.json")
	if len(f.ops) != 2 || sends != 2 {
		t.Errorf("%d operations, %d sends", len(f.ops), sends)
	}
}

// What send and doctor say when an operation is refused, fails, is dropped or
// cannot be estimated.
func TestSendFails(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "key.json")
	f.answer = func(method string) (any, bool) {
		return &eth.Error{Code: -32500, Message: "AA25 invalid account nonce"}, method == "eth_sendUserOperation"
	}
	refused(t, "not settled yet", "send", "key.json")
	for _, c := range []struct{ reason, record, words string }{
		{"0x4e487b71" + fmt.Sprintf("%064x", 0x11), "", "its call failed: panic 0x11"},
		{"", `{"operations":[{"outcome":"failed","reason":"out of gas"}]}`, "its call failed: out of gas"},
		{"", "", "it gave no reason"},
	} {
		f.record = c.record
		f.answer = func(method string) (any, bool) {
			return map[string]any{"success": false, "reason": c.reason}, method == "eth_getUserOperationReceipt"
		}
		refused(t, c.words, "send", "--wait", "key.json")
	}
	for _, receipt := range []any{nil, &eth.Error{Code: -32001, Message: "dropped"}} {
		f.answer = func(method string) (any, bool) { return receipt, method == "eth_getUserOperationReceipt" }
		refused(t, "dropped the operation: expired", "send", "--wait", "key.json")
	}
	f.answer = func(method string) (any, bool) {
		return &eth.Error{Code: -32521, Message: "ERC20: transfer amount exceeds balance"}, method == "eth_estimateUserOperationGas"
	}
	refused(t, "the call would fail: ERC20", "doctor", "key.json", beef, "0", "0x1234")
}

func TestCheck(t *testing.T) {
	f := newFake(t)
	must(t, "", "new", "--ecdsa", "key.json")
	must(t, "Included", "send", "--wait", "key.json")
	if n := len(f.ops[0].Signature); n != 2420+65 {
		t.Errorf("signature of %d bytes", n)
	}
	a, _ := account.Load("key.json")
	s, _ := a.Key.Signer(a.Factory)
	public := a.Key.Public()
	must(t, "Yes, this ML-DSA-44 key signs for "+account.Checksum(a.Address)+", together with the ECDSA key of "+account.Checksum(s.ECDSA), "check", a.Address, eth.Hex(public))
	os.WriteFile("public.txt", []byte(eth.Hex(public)+"\n"), 0o600)
	must(t, "Yes", "check", a.Address, "public.txt")
	must(t, "Yes", "check", a.Address, "key.json")
	refused(t, "beef.txt is neither", "check", a.Address, "beef.txt")

	// The account moves to the second verifier with the same key.
	copy(f.account(a.Address).signer[12:], eth.Bytes("0x1a4906c229762b55c89c9bb945e3e123860d4d30"))
	must(t, "Yes", "check", a.Address, "key.json")
	must(t, "Included", "send", "--wait", "key.json")
	copy(f.account(a.Address).signer[12:], eth.Bytes(beef))
	refused(t, "no ML-DSA-44 account", "check", a.Address, "key.json")
	refused(t, "does not sign", "send", "key.json")
	copy(f.account(a.Address).signer[12:], eth.Bytes(account.Verifier))

	public[0] ^= 1
	refused(t, "another key", "check", a.Address, eth.Hex(public))
	refused(t, "degenerate", "check", a.Address, eth.Hex(append(public[:32:32], make([]byte, 1280)...)))
	refused(t, "no ML-DSA-44 account", "check", beef, eth.Hex(public))
}

func TestUsage(t *testing.T) {
	for why, args := range map[string][]string{
		"expected a command":                   nil,
		"unknown command nothing":              {"nothing", "--fast"},
		"too few arguments for new":            {"new"},
		"too many arguments for show":          {"show", "key.json", beef},
		"expected an amount after the address": {"send", "key.json", beef},
		"flag provided but not defined: -fast": {"send", "--fast", "key.json"},
	} {
		if err := run(context.Background(), args); err != misuse(why) {
			t.Errorf("%v: %v", args, err)
		}
	}
	must(t, usage, "--help")
	must(t, usage, "send", "--help")
	newFake(t)
	must(t, "", "new", "key.json")
	refused(t, "checksum", "send", "key.json", "0x000000000000000000000000000000000000bEeF", "0")
	refused(t, "not an amount", "send", "key.json", beef, "1e3")
	refused(t, "not data in hex", "send", "key.json", beef, "0", "0x123")
	if out := must(t, "0x5555", "placeholder"); len(out) != 2+2*2420+1 {
		t.Errorf("%d characters", len(out))
	}
}

// The link leads to the site of the bundler that took the operation.
func TestPage(t *testing.T) {
	newFake(t)
	must(t, "", "new", "key.json")
	must(t, "Page       "+strings.TrimSuffix(os.Getenv("BUNDLER_URL"), "rpc")+"op/0x", "send", "key.json")
	t.Setenv("BUNDLER_URL", os.Getenv("RPC_URL"))
	if out := must(t, "paid by", "send", "key.json"); strings.Contains(out, "Page") {
		t.Error(out)
	}
}
