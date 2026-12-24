package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// An operation has the transfers among its own logs, no others of its bundle.
func TestTransfers(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t, testOp{entryPoint: "e", sender: "a", outcome: "success", size: 65, gas: 40})
	word := func(end string) string { return "0x" + strings.Repeat("0", 64-len(end)) + end }
	account := func(end string) string { return "0x" + word(end)[26:] }
	log := func(token, data string, topics ...string) string {
		return `{"address":"` + token + `","data":"` + data + `","topics":["` + strings.Join(topics, `","`) + `"]}`
	}
	receipt := `{"logs":[` + strings.Join([]string{
		log("0x1", word("ff"), evTransfer, word("a"), word("b")), // of the operation before
		log("0xAb", word("ff"), evTransfer, word("a"), word("b")),
		log("0x2", word("1"), "0x8c5be1e5", word("a"), word("b")), // another event
		log("0x3", "0x", evTransfer, word("0"), word("a"), word("10")),
		log("0x4", "0x", evTransfer, word("a"), word("b")), // neither standard
		log("0x5", "0x", evTransfer),
		log("0x6", word("2"), evTransfer, word("a"), word("0")),
		log("0x7", word("3"), evTransfer, word("a"), word("c")), // after it
	}, ",") + `]}`
	if _, err := db.pool.Exec(ctx, `update bundles set receipt = $1::text::jsonb`, receipt); err != nil {
		t.Fatal(err)
	}
	o := Op{TxHash: "0x0", LogStart: 1, LogEnd: 7}
	got, total, err := db.Transfers(ctx, o, 2)
	if want := []Transfer{
		{Token: "0xab", From: account("a"), To: account("b"), Value: "255"},
		{Token: "0x3", From: account("0"), To: account("a"), TokenID: "16"},
	}; err != nil || total != 3 || !reflect.DeepEqual(got, want) {
		t.Errorf("%d: %+v, %v", total, got, err)
	}
	// A receipt that was too large to store.
	if _, err := db.pool.Exec(ctx, `update bundles set receipt = 'null'`); err != nil {
		t.Fatal(err)
	}
	if got, total, err := db.Transfers(ctx, o, 2); err != nil || total != 0 || len(got) != 0 {
		t.Errorf("without a receipt %d: %+v, %v", total, got, err)
	}
}
