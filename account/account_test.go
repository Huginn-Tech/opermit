package account

import (
	"encoding/json"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// The contracts gave the expected values, compiled to the code in account.hex.
func TestContracts(t *testing.T) {
	s := Signer{Verifier: "0x01", Key: "0x02", KeyHash: [32]byte{31: 3}, ECDSA: "0x04"}
	recovery := [32]byte{31: 5}

	a := &Account{Chain: 19480, Factory: Factory, Create: calldata(create, s.Key, s.KeyHash, s.ECDSA, recovery, 6)}
	address, err := a.address()
	if err != nil {
		t.Fatal(err)
	}
	a.Address = "0x00000000000000000000000000000000000000aa"
	proof, approval := a.bound(proofTag, 0, s, recovery), a.bound(approvalTag, 0, s, recovery)
	batch := callData([]Call{{"0x07", big.NewInt(8), []byte{1, 2, 3}}, {To: "0x09"}})
	start := calldata("startRecovery("+signerType+",bytes,"+signerType+",bytes32,bytes)", s, []byte{1, 2, 3}, s, recovery, make([]byte, 33))
	for name, c := range map[string][2]string{
		"names":          {aa.Name(Factory, "factory"), "MLDSA44AccountFactory"},
		"accountAddress": {Checksum(address), "0xA91aABDc575957acc1844955DEbb2EBF5eF91a7a"},
		"deployKey":      {Checksum(keyAddress(Factory, make([]byte, keyCodeSize))), "0xf2d67b8250dAef6087558b73202Ee9ce1b379F84"},
		"proofHash":      {eth.Hex(proof[:]), "0x5acf3fc9bfe3cc5ddafed017a536f6c0f2c4430415aae12d33c8645b88e87620"},
		"approvalHash":   {eth.Hex(approval[:]), "0x5660efb4787e0147009972c73d6159f477262735feea55675f0dd41a7a814121"},
		"executeBatch":   {eth.Hex(eth.Keccak(batch)), "0x32fd2bc070669dc2741be3fa0454372d6a34a33063b78278f3024f13fee80757"},
		"startRecovery":  {eth.Hex(eth.Keccak(start)), "0x368210c43571368c05e041542d94fec32c8b5c633fef1f91fef364149274375f"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: %s, want %s", name, c[0], c[1])
		}
	}
}

// Calls that accounts on the chain made come out of callData as they were.
func TestCallData(t *testing.T) {
	for _, name := range []string{"valid", "valid-factory-paymaster", "valid-paymaster"} {
		b, err := os.ReadFile("../internal/aa/testdata/simulations/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct{ Input string }
		if err := json.Unmarshal(b, &recorded); err != nil {
			t.Fatal(err)
		}
		bundle, err := aa.DecodeHandleOps(recorded.Input)
		if err != nil {
			t.Fatal(err)
		}
		d := bundle.Ops[0].CallData
		n := number(d[100:132]).Int64()
		call := Call{To: eth.Hex(d[16:36]), Value: number(d[36:68]), Data: d[132 : 132+n]}
		if got := callData([]Call{call}); eth.Hex(got) != eth.Hex(d) {
			t.Errorf("%s: %x, want %x", name, got, d)
		}
	}
}

func TestParse(t *testing.T) {
	// From EIP-55.
	const mixed = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	for _, s := range []string{mixed, strings.ToLower(mixed), "0x" + strings.ToUpper(mixed[2:])} {
		if a, err := ParseAddress(s); err != nil || Checksum(a) != mixed {
			t.Errorf("%s: %s, %v", s, a, err)
		}
	}
	for _, s := range []string{"", "0x", mixed[2:], mixed + "00", strings.Replace(mixed, "aA", "Aa", 1), strings.Replace(mixed, "5a", "5g", 1)} {
		if a, err := ParseAddress(s); err == nil {
			t.Errorf("%q gives %s", s, a)
		}
	}
	for s, wei := range map[string]string{"0": "0", "1": "1000000000000000000", "0.05": "50000000000000000", "12.000000000000000001": "12000000000000000001"} {
		if n, err := ParseAmount(s); err != nil || n.String() != wei || Amount(n) != s {
			t.Errorf("%s: %v, %v", s, n, err)
		}
	}
	for _, s := range []string{"", ".", "-1", "+1", "1e3", "0x1", "1.0000000000000000001", "1,5", "1.2.3", "1_0"} {
		if n, err := ParseAmount(s); err == nil {
			t.Errorf("%q gives %s", s, n)
		}
	}
}

// With a malformed factory the address would be one that nobody can create.
func TestNewRefusesFactory(t *testing.T) {
	key, err := NewKey(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, factory := range []string{"", "alice", Factory[:41]} {
		if a, err := New(19480, factory, key, [32]byte{}); err == nil {
			t.Errorf("factory %q: account %s", factory, a.Address)
		}
	}
	if a, err := New(19480, Checksum(Factory), key, [32]byte{}); err != nil || a.Factory != Factory {
		t.Errorf("a proper factory: %v, %v", a, err)
	}
}
