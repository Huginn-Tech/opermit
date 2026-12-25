package store

import (
	"testing"

	"github.com/Huginn-Tech/opermit/internal/aa"
)

func TestStates(t *testing.T) {
	for _, c := range []struct {
		op    Op
		payer string
		want  [4]string
	}{
		{Op{Outcome: aa.Success, GasUsed: 1}, PaidByAccount, [4]string{"Passed ok", "Succeeded ok", "Included ok", "Finalized ok"}},
		{Op{Outcome: aa.Success, GasUsed: 1, GasCost: "0"}, NotCharged, [4]string{"Passed ok", "Succeeded ok", "Included ok", "Finalized ok"}},
		{Op{Outcome: aa.Failed, GasUsed: 1, GasCost: "0", Paymaster: "0x1"}, PaidByPaymaster, [4]string{"Passed ok", "Failed bad", "Included ok", "Finalized ok"}},
		{Op{Outcome: aa.NotExecuted, ValidationGas: 5}, PayerUnknown, [4]string{"Unknown none", "Unknown none", "Included ok", "Finalized ok"}},
		{Op{Outcome: aa.Success}, PayerUnknown, [4]string{"Passed ok", "Succeeded ok", "Included ok", "Finalized ok"}},
		{Op{Outcome: aa.Reverted, Paymaster: "0x1", Reason: "AA25 invalid account nonce"}, NotCharged, [4]string{"Failed bad", "Not reached none", "Reverted back", "Finalized ok"}},
		{Op{Outcome: aa.Reverted, Reason: "AA95 out of gas"}, NotCharged, [4]string{"Passed ok", "Not reached none", "Reverted bad", "Finalized ok"}},
		{Op{Outcome: aa.Reverted, Reason: "AA50 postOp reverted"}, NotCharged, [4]string{"Passed ok", "Rolled back bad", "Reverted back", "Finalized ok"}},
		{Op{Outcome: aa.Reverted, Reason: "out of gas"}, NotCharged, [4]string{"Unknown none", "Unknown none", "Reverted bad", "Finalized ok"}},
		{Op{Outcome: aa.Reverted, Reason: "AA25 x", BundleOps: 2, Index: 1, FailedOp: 1, Block: 9}, NotCharged, [4]string{"Failed bad", "Not reached none", "Reverted back", "Not finalized wait"}},
		{Op{Outcome: aa.Reverted, BundleOps: 2, Index: 0, FailedOp: 1}, NotCharged, [4]string{"Unknown none", "Unknown none", "Reverted bad", "Finalized ok"}},
		{Op{Outcome: aa.Reverted, Reason: "AA25 x", BundleOps: 2, FailedOp: -1}, NotCharged, [4]string{"Unknown none", "Unknown none", "Reverted bad", "Finalized ok"}},
	} {
		var got [4]string
		for i, s := range c.op.States(5) {
			got[i] = s.Word + " " + s.Tone
		}
		if got != c.want || c.op.Payer() != c.payer {
			t.Errorf("%s %q: %v, paid by %s", c.op.Outcome, c.op.Reason, got, c.op.Payer())
		}
	}
	if s := (Op{Outcome: aa.Success}).States(0)[3]; s.Word != "Unknown" {
		t.Errorf("finality %v without a finalized block", s)
	}
}

func TestOwnCode(t *testing.T) {
	ecdsa := []aa.CallStat{{Name: "ecrecover"}}
	for _, c := range []struct {
		op   Op
		want bool
	}{
		{Op{Outcome: aa.Success, ValidationCalls: ecdsa}, true},
		{Op{Outcome: aa.Success, Scheme: aa.WOTS}, true}, // hashes without a call
		{Op{Outcome: aa.Success}, false},
		{Op{Outcome: aa.Success, Scheme: aa.WOTS, Verifier: "v"}, false},
		{Op{Outcome: aa.Success, ValidationCalls: append(ecdsa, aa.CallStat{To: "x"})}, false},
		{Op{Outcome: aa.Reverted, ValidationCalls: ecdsa}, false},
	} {
		if c.op.OwnCode() != c.want {
			t.Errorf("%+v: %v", c.op, !c.want)
		}
	}
}
