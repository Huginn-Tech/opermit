package account

import (
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/Huginn-Tech/opermit/internal/eth"
)

// file is a key file. It keeps the account's address and how it was created,
// because neither follows from the key once that has been replaced.
type file struct {
	ChainID     uint64 `json:"chainId"`
	Account     string `json:"account"`
	Factory     string `json:"factory"`
	FactoryData string `json:"factoryData,omitempty"` // not known after a recovery
	Epoch       uint64 `json:"epoch,omitempty"`
	Recovery    string `json:"recovery,omitempty"` // left out: the one in FactoryData, or none
	MLDSASeed   string `json:"mldsaSeed"`
	ECDSAKey    string `json:"ecdsaKey,omitempty"`
	Wallet      string `json:"ecdsa,omitempty"` // address of a second key that a wallet holds
}

// Save writes the account to a new file that only its owner can read. It never
// replaces a file, which could hold the only copy of a key. A key of KeyOf is not
// there to be saved.
func (a *Account) Save(name string) (err error) {
	secret, ok := a.Key.mldsa.(*mldsa.PrivateKey)
	if !ok {
		return errors.New("the key is in its signer and cannot be saved")
	}
	f := file{ChainID: a.Chain, Account: Checksum(a.Address), Factory: Checksum(a.Factory), Epoch: a.Epoch}
	if len(a.Create) > 0 {
		f.FactoryData = eth.Hex(a.Create)
	}
	if a.Recovery != [32]byte{} {
		f.Recovery = eth.Hex(a.Recovery[:])
	}
	f.MLDSASeed = hex.EncodeToString(secret.Bytes())
	if a.Key.ecdsa != nil {
		f.ECDSAKey = hex.EncodeToString(a.Key.ecdsa.Serialize())
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s exists already and may hold a key: choose another name", name)
	} else if err != nil {
		return err
	}
	_, err = out.Write(append(b, '\n'))
	// The key has to be on the disk before the chain hears of it.
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		os.Remove(name)
	}
	return err
}

// Load reads a key file and checks that its account is the one its factory
// data creates.
func Load(name string) (*Account, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s is not a key file", name) // the parser's message could quote it
	}
	if f.Wallet != "" {
		return nil, fmt.Errorf("%s is for an account that a wallet signs for as well. Open it in the live demo or use the JavaScript module", name)
	}
	bad := func(field string) (*Account, error) {
		return nil, fmt.Errorf("%s is damaged: its %s is not valid. Use a copy of the file", name, field)
	}
	a := &Account{Chain: f.ChainID, Create: eth.Bytes(f.FactoryData), Epoch: f.Epoch}
	if a.Address, err = ParseAddress(f.Account); err != nil {
		return bad("account")
	}
	if a.Factory, err = ParseAddress(f.Factory); err != nil {
		return bad("factory")
	}
	if f.MLDSASeed == "" {
		return nil, fmt.Errorf("%s holds no private key. Use the JavaScript module with its signer", name)
	}
	if a.Key, err = parseKey(f.MLDSASeed, f.ECDSAKey); err != nil {
		return bad("key")
	}
	if made, err := a.address(); f.FactoryData != "" && (err != nil || made != a.Address) {
		return bad("factoryData or account")
	}
	recovery := eth.Bytes(f.Recovery)
	if f.Recovery == "" && len(a.Create) > 0 {
		recovery = a.Create[4+96 : 4+128]
	}
	if len(recovery) == 32 {
		a.Recovery = [32]byte(recovery)
	} else if f.Recovery != "" {
		return bad("recovery")
	}
	return a, nil
}
