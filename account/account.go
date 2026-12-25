package account

import (
	"bytes"
	_ "embed"
	"errors"
	"math/big"
	"slices"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

const (
	// EntryPoint is the canonical EntryPoint v0.7.
	EntryPoint = "0x0000000071727de22e5e9d8baf0edac6f37da032"

	// Verifier checks an ML-DSA-44 signature against the code of a key contract.
	Verifier = "0xdc1ccdcebaff06356563a85489f329dda01be18c"

	// Factory creates the accounts.
	Factory = "0x2ff1bfbaa9c6816bb3a8ecdc77a15ee9b95164bc"

	create        = "createAccount(address,bytes32,address,bytes32,uint256)"
	createWithKey = "createAccountWithKey(bytes,address,bytes32,uint256)"
)

// creation is the creation code of MLDSA44Account in hex. An account's address
// follows from it.
//
//go:embed account.hex
var creation string

// Signer is what has to sign for an account, as its contract stores it.
type Signer struct {
	Verifier string
	Key      string   // the contract whose code is the expanded key
	KeyHash  [32]byte // of that code
	ECDSA    string   // the address that has to sign as well, or ""
}

// Hash names the signer in the recovery field of an account.
func (s Signer) Hash() [32]byte { return [32]byte(eth.Keccak(encode(s))) }

// Account is a smart account with the key that signs for it now.
type Account struct {
	Chain   uint64
	Address string
	Factory string
	Create  []byte // the call of the factory that creates it
	Key     *Key
	Epoch   uint64 // of the account from when Key signs for it: 0 for its first key

	Recovery [32]byte // Hash of the signer that may replace a lost key, or zero
}

// New returns the account that starts with a key. recovery is the Hash of the
// signer that may replace the key, or zero. If key has an ECDSA key, that signer
// must have one too: the account refuses a recovery by less than it asks for.
func New(chain uint64, factory string, key *Key, recovery [32]byte) (*Account, error) {
	factory, err := ParseAddress(factory)
	if err != nil {
		return nil, err
	}
	s, err := key.Signer(factory)
	if err != nil {
		return nil, err
	}
	a := &Account{Chain: chain, Factory: factory, Key: key, Recovery: recovery}
	a.Create = calldata(create, s.Key, s.KeyHash, s.ECDSA, recovery, 0)
	a.Address, err = a.address()
	return a, err
}

// address computes the account's address from the call that creates it, so
// that nobody has to be asked for it.
func (a *Account) address() (string, error) {
	args, ok := bytes.CutPrefix(a.Create, calldata(create))
	if !ok || len(args) != 160 {
		return "", errors.New("the factory data is not a createAccount call")
	}
	made := slices.Concat(eth.Bytes(strings.TrimSpace(creation)), encode(EntryPoint, Verifier), args[:128])
	return create2(a.Factory, eth.Keccak(word(new(big.Int).SetUint64(a.Chain)), args[128:]), made), nil
}

// initCode creates the account in its first operation, together with the
// contract of its key if that does not exist.
func (a *Account) initCode(keyExists bool) ([]byte, error) {
	call := a.Create
	if !keyExists {
		code, err := Expand(a.Key.Public())
		if err != nil {
			return nil, err
		}
		args := a.Create[4:]
		call = calldata(createWithKey, code, eth.Hex(args[76:96]), [32]byte(args[96:128]), new(big.Int).SetBytes(args[128:]))
	}
	return append(eth.Bytes(a.Factory), call...), nil
}

// callData makes the account do these calls.
func callData(calls []Call) []byte {
	switch len(calls) {
	case 0:
		return nil
	case 1:
		return calldata("execute(address,uint256,bytes)", calls[0].To, calls[0].value(), calls[0].Data)
	}
	return calldata("executeBatch((address,uint256,bytes)[])", calls)
}

var (
	proofTag    = [32]byte(eth.Keccak([]byte("MLDSA44Account.proof")))
	approvalTag = [32]byte(eth.Keccak([]byte("MLDSA44Account.approval")))
)

// bound returns what a signer signs about the next one: a hash that is good
// for this account, on this chain, until its keys change.
func (a *Account) bound(tag [32]byte, epoch uint64, next Signer, recovery [32]byte) [32]byte {
	n := func(x uint64) *big.Int { return new(big.Int).SetUint64(x) }
	return [32]byte(eth.Keccak(encode(tag, n(a.Chain), a.Address, n(epoch), next, recovery)))
}

// DeployKey returns the call that stores the account's public key on the chain.
func (a *Account) DeployKey() (Call, error) {
	code, err := Expand(a.Key.Public())
	return Call{To: a.Factory, Data: calldata("deployKey(bytes)", code)}, err
}

// Replace returns the call that gives the account the key of a. The account
// makes it, signed by its present key. epoch is State.Epoch.
func (a *Account) Replace(epoch uint64, recovery [32]byte) (Call, error) {
	s, proof, err := a.prove(epoch, recovery)
	return Call{To: a.Address, Data: calldata("replaceKeys("+signerType+",bytes32,bytes)", s, recovery, proof)}, err
}

// StartRecovery returns the call that starts replacing a lost key with the key
// of a. Anyone can make it. by has the key that was named for the recovery.
func (a *Account) StartRecovery(by *Account, epoch uint64, recovery [32]byte) (Call, error) {
	s, proof, err := a.prove(epoch, recovery)
	if err != nil {
		return Call{}, err
	}
	approval, err := by.Key.Sign(a.bound(approvalTag, epoch, s, recovery))
	if err != nil {
		return Call{}, err
	}
	signer, err := by.Key.Signer(by.Factory)
	return Call{To: a.Address, Data: calldata("startRecovery("+signerType+",bytes,"+signerType+",bytes32,bytes)", signer, approval, s, recovery, proof)}, err
}

// FinishRecovery returns the call that ends a recovery once its delay is over.
// Anyone can make it.
func (a *Account) FinishRecovery(recovery [32]byte) (Call, error) {
	s, err := a.Key.Signer(a.Factory)
	return Call{To: a.Address, Data: calldata("finishRecovery("+signerType+",bytes32)", s, recovery)}, err
}

// Takeover returns what State.Pending is while a recovery to the key of a is
// under way.
func (a *Account) Takeover(recovery [32]byte) ([32]byte, error) {
	s, err := a.Key.Signer(a.Factory)
	return [32]byte(eth.Keccak(encode(s, recovery))), err
}

const signerType = "(address,address,bytes32,address)"

// prove signs that the account's new key works, so that a wrong one cannot
// lock the account.
func (a *Account) prove(epoch uint64, recovery [32]byte) (Signer, []byte, error) {
	s, err := a.Key.Signer(a.Factory)
	if err != nil {
		return s, nil, err
	}
	proof, err := a.Key.Sign(a.bound(proofTag, epoch, s, recovery))
	return s, proof, err
}
