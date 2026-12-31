package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/jackc/pgx/v5/pgxpool"
)

// openTest returns a new database with the schema in it.
func openTest(t *testing.T) *DB {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	server, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("test_%s_%d", strings.ToLower(t.Name()), rand.Uint64()) // checks can share a server
	if _, err := server.Exec(ctx, "create database "+name); err != nil {
		t.Fatal(err)
	}
	config := server.Config()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err == nil {
		_, err = pool.Exec(ctx, schema)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		server.Exec(ctx, "drop database "+name)
		server.Close()
	})
	return &DB{pool, pool, time.Now}
}

// testOp is a row of the index.
type testOp struct {
	entryPoint, sender, factory, paymaster, outcome, scheme string
	size, gas, cost, hoursAgo                               int
}

func (db *DB) insert(t *testing.T, ops ...testOp) {
	t.Helper()
	for _, o := range ops {
		var n int
		if err := db.pool.QueryRow(context.Background(), `select count(*) from bundles`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		tx := fmt.Sprint("0x", n)
		if _, err := db.pool.Exec(context.Background(), `
			insert into bundles (tx_hash, block_number, block_hash, block_time, entry_point, version, bundler,
				beneficiary, success, gas_used, gas_price, receipt)
			values ($1, $2, '', now() - $3 * interval '1 hour', $4, '0.7', '', '', true, 0, 0, 'null')`,
			tx, n, o.hoursAgo, o.entryPoint); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(context.Background(), `
			insert into ops (tx_hash, op_index, sender, nonce, factory, paymaster, outcome, signature_bytes,
				validation_gas, gas_cost, scheme, userop, standard)
			values ($1, 0, $2, 0, $3, $4, $5, $6, $7, $8, $9, '{}', true)`,
			tx, o.sender, null(o.factory), null(o.paymaster), o.outcome, o.size, o.gas, o.cost, null(o.scheme)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestKnownGas(t *testing.T) {
	db := openTest(t)
	db.insert(t,
		testOp{entryPoint: "canonical", sender: "a", factory: "f", outcome: "success", size: 2420, gas: 1_270_000},
		testOp{entryPoint: "canonical", sender: "a", outcome: "failed", size: 2420, gas: 1_280_000},
		testOp{entryPoint: "canonical", sender: "a", outcome: "reverted", size: 2420, gas: 9_000_000},
		testOp{entryPoint: "canonical", sender: "b", factory: "f", outcome: "success", size: 2420, gas: 1_260_000},
		testOp{entryPoint: "canonical", sender: "c", factory: "f", outcome: "success", size: 2420, gas: 1_260_000},
		testOp{entryPoint: "canonical", sender: "old", outcome: "success", size: 65, gas: 44_000},
		// A message of 20,000 bytes to the verifier, on a private EntryPoint
		// and through the factory.
		testOp{entryPoint: "private", sender: "x", factory: "f", outcome: "success", size: 2420, gas: 7_350_000},
		testOp{entryPoint: "canonical", sender: "y", factory: "f", outcome: "success", size: 2420, gas: 7_350_000},
		testOp{entryPoint: "private", sender: "z", outcome: "success", size: 2508, gas: 206_000},
		testOp{entryPoint: "private", sender: "z", outcome: "success", size: 65, gas: 90_000},
		testOp{entryPoint: "private", sender: "v", outcome: "success", scheme: "ML-DSA-44", size: 2485, gas: 5_870_000},
		testOp{entryPoint: "private", sender: "v", outcome: "success", scheme: "ML-DSA-44", size: 2420, gas: 2_000_000},
		testOp{entryPoint: "canonical", sender: "w", outcome: "success", size: 2485, gas: 1_230_000},
	)
	for _, c := range []struct {
		name, sender, factory string
		size, want            int
		own                   bool
	}{
		{"its own", "a", "", 2420, 1_280_000, true},
		{"same factory", "new", "f", 2420, 2_520_000, false}, // twice the median
		{"same size", "new", "other", 2420, 2_520_000, false},
		{"same size elsewhere", "new", "", 2508, 0, false}, // costs nothing on an EntryPoint of one's own
		{"verified elsewhere", "old", "", 2485, 5_870_000, false},
		{"size before other signatures of its own", "old", "", 2420, 2_520_000, false},
		{"its own with another size", "old", "", 2304, 44_000, false},
		{"small signatures say nothing", "new", "", 65, 0, false},
		{"nothing", "new", "f", 100, 0, false},
	} {
		gas, own, err := db.KnownGas(context.Background(), "canonical", c.sender, c.factory, c.size)
		if err != nil || gas != uint64(c.want) || own != c.own {
			t.Errorf("%s: got %d, %t, %v, want %d, %t", c.name, gas, own, err, c.want, c.own)
		}
	}
}

func TestBanned(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	lose := func(address string, times int) {
		for i := range times {
			if err := db.AddLoss(ctx, fmt.Sprint(address, i), 1, address); err != nil {
				t.Fatal(err)
			}
		}
	}
	lose("sender", 1)
	lose("shared", 2)
	lose("factory", 3)
	lose("paymaster", 3)
	for i := range 30 {
		db.insert(t,
			testOp{entryPoint: "canonical", sender: fmt.Sprint(i), factory: "factory", outcome: "success"},
			testOp{entryPoint: "canonical", sender: fmt.Sprint(i), paymaster: "paymaster", outcome: "success", hoursAgo: 25},
			testOp{entryPoint: "private", sender: fmt.Sprint(i), paymaster: "paymaster", outcome: "success"},
			testOp{entryPoint: "canonical", sender: fmt.Sprint(i), paymaster: "paymaster", outcome: "reverted"})
	}
	for _, c := range []struct{ sender, factory, paymaster, want string }{
		{"sender", "", "", "sender"},
		{"other", "shared", "shared", ""},
		{"other", "factory", "", ""}, // three of 33
		{"other", "", "paymaster", "paymaster"},
	} {
		if got, err := db.Banned(ctx, "canonical", c.sender, c.factory, c.paymaster); err != nil || got != c.want {
			t.Errorf("%+v: got %q, %v", c, got, err)
		}
	}
}

func TestSponsored(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "canonical", sender: "a", factory: "f", paymaster: "p", outcome: "success", cost: 100},
		testOp{entryPoint: "canonical", sender: "a", paymaster: "p", outcome: "failed", cost: 20},
		testOp{entryPoint: "canonical", sender: "a", paymaster: "p", outcome: "reverted", cost: 3_000},
		testOp{entryPoint: "canonical", sender: "a", paymaster: "p", outcome: "success", cost: 3_000, hoursAgo: 25},
		testOp{entryPoint: "canonical", sender: "a", paymaster: "other", outcome: "success", cost: 3_000},
		testOp{entryPoint: "canonical", sender: "b", paymaster: "p", outcome: "success", cost: 3},
		// Anybody can name an account and a paymaster on an EntryPoint of their own.
		testOp{entryPoint: "private", sender: "b", paymaster: "p", outcome: "success", cost: 3_000},
	)
	if spent, err := db.SponsorSpent(ctx, "canonical", "p"); err != nil || spent != 123 {
		t.Errorf("spent %d, %v", spent, err)
	}
	nonces, err := db.SponsoredNonces(ctx, "canonical", "p")
	if a, b := (Nonce{"a", "0"}), (Nonce{"b", "0"}); err != nil || len(nonces) != 3 || !slices.Contains(nonces, a) || !slices.Contains(nonces, b) {
		t.Errorf("nonces %v, %v", nonces, err)
	}
	for sender, want := range map[string]int{"a": 2, "b": 1, "c": 0} {
		if got, err := db.SponsoredOps(ctx, "canonical", "p", sender); err != nil || got != want {
			t.Errorf("%s: got %d, %v", sender, got, err)
		}
	}
}

// An approval counts until it ends, a nonce once and with the most it can cost.
func TestApprovals(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	soon, past := time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	a, big := Nonce{"a", "7"}, Nonce{"b", strings.Repeat("9", 77)}
	for _, c := range []struct {
		of   Nonce
		cost uint64
		ends time.Time
		want map[Nonce]uint64
	}{
		{a, 9, past, map[Nonce]uint64{}},
		{a, 5, soon, map[Nonce]uint64{a: 5}}, // not the cost of the one that ended
		{a, 8, soon.Add(1), map[Nonce]uint64{a: 8}},
		{a, 6, soon.Add(2), map[Nonce]uint64{a: 8}},
		{a, 6, past, map[Nonce]uint64{a: 8}},
		{big, 10_000_000_000_000_000, soon, map[Nonce]uint64{a: 8, big: 10_000_000_000_000_000}},
		{Nonce{"c", "0"}, 1, past, map[Nonce]uint64{a: 8, big: 10_000_000_000_000_000}},
	} {
		if err := db.AddApproval(ctx, c.of, c.cost, c.ends); err != nil {
			t.Fatal(err)
		}
		if got, err := db.Approvals(ctx); err != nil || !maps.Equal(got, c.want) {
			t.Errorf("after %+v: %v, %v", c, got, err)
		}
	}
	rows := func() (n int) {
		if err := db.pool.QueryRow(ctx, "select count(*) from approvals").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if err := db.PrunePool(ctx); err != nil || rows() != 2 {
		t.Errorf("%d rows are left, %v", rows(), err)
	}
	if err := db.Reset(ctx); err != nil || rows() != 0 {
		t.Errorf("%d rows after a new genesis, %v", rows(), err)
	}
}

func TestLock(t *testing.T) {
	db := openTest(t)
	ctx, stop := context.WithCancel(context.Background())
	if err := db.Lock(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := db.Lock(ctx, "a"); err == nil {
		t.Error("held twice")
	}
	if err := db.Lock(ctx, "b"); err != nil {
		t.Error(err)
	}
	stop() // or closing the database would wait for the connections
}

func TestService(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	db.insert(t,
		testOp{entryPoint: "canonical", sender: "a", outcome: "success"},
		testOp{entryPoint: "canonical", sender: "a", outcome: "failed"},
		testOp{entryPoint: "canonical", sender: "a", outcome: "reverted"},
		testOp{entryPoint: "private", sender: "a", outcome: "success"}, // anybody can repeat a hash there
	)
	for i, seconds := range []int{10, 30, 500, 500} {
		if _, err := db.pool.Exec(ctx, "update ops set hash = tx_hash where tx_hash = $1", fmt.Sprint("0x", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `insert into pool (hash, sender, nonce, max_fee, tip, valid_until, received, state, userop)
			select tx_hash, 'a', $2::int, 0, 0, 0, block_time - $2::int * interval '1 second', 'included', 'null' from bundles where tx_hash = $1`, fmt.Sprint("0x", i), seconds); err != nil {
			t.Fatal(err)
		}
	}
	if s, err := db.Service(ctx, "canonical"); err != nil || s != (Service{Ops: 2, Median: 20}) {
		t.Errorf("got %+v, %v", s, err)
	}
}

func TestPoolOp(t *testing.T) {
	db, ctx := openTest(t), context.Background()
	in := PoolOp{
		Hash: "0x01", Sender: "a", Nonce: "7", Paymaster: "p", Fees: eth.Fees{Max: 9, Tip: 8}, ValidUntil: 5, Prefund: 4,
		Received: time.Now().Add(-time.Minute).Truncate(time.Microsecond), UserOp: json.RawMessage(`{"nonce": "0x7"}`),
	}
	if err := db.AddPoolOp(ctx, in, ""); err != nil {
		t.Fatal(err)
	}
	got, err := db.PoolOp(ctx, in.Hash)
	if err != nil || got == nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !got.Received.Equal(in.Received) || time.Since(got.Updated) > time.Minute/2 {
		t.Errorf("received %s, updated %s", got.Received, got.Updated)
	}
	got.Received, got.Updated, in.State = in.Received, time.Time{}, Pending
	if !reflect.DeepEqual(*got, in) {
		t.Errorf("got %+v, want %+v", *got, in)
	}
	if moved, err := db.MovePoolOp(ctx, in.Hash, Pending, Dropped, "expires too soon"); err != nil || !moved {
		t.Errorf("moved %t, %v", moved, err)
	}
	if got, err := db.PoolOp(ctx, in.Hash); err != nil || got.Reason != "expires too soon" || string(got.UserOp) != "null" {
		t.Errorf("got %+v, %v", got, err)
	}
}
