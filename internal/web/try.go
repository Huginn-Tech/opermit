package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// router is the UniswapV2Router02 that the call of this page swaps on.
const router = "0xb425a4454917be86c8799daa4101afa53a5fd237"

// replaceKeys is the function of the account that puts another key in place.
const replaceKeys = "0xb67c23c3"

// tryFigure is an amount of gas that the page replaces with the visitor's own
// as soon as there is one. Until then it is the median of many accounts.
type tryFigure struct {
	Key, Name, When, Tip string

	Median int64
	Of     int
}

type tryCard struct {
	Key, Title, Text string
	Steps            []tryStep
}

type tryStep struct{ Key, Name, Text string }

type tryPage struct {
	Figures []tryFigure
	Cards   []tryCard
	Latest  latestBlock
}

// tryPolicy lets this page alone read the chain and show the icons of wallets,
// which they announce as data.
var tryPolicy = strings.NewReplacer("connect-src 'self'", "connect-src 'self' "+nodeRPC, "img-src 'self'", "img-src 'self' data:").Replace(policy)

// try is the page where a visitor creates an account with an ML-DSA-44 key.
// Key and signatures are made by static/try.js, in the browser.
func (s *server) try(w http.ResponseWriter, r *http.Request) {
	status, err := s.status(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	data, err := cached(r.Context(), &s.cache, fmt.Sprintf("try %d %d", status.Ops, status.Head), func(ctx context.Context) (tryPage, error) {
		return s.loadTry(ctx, status)
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Security-Policy", tryPolicy)
	s.render(w, r, http.StatusOK, "try", page{
		Title: "Live demo · Opermit", Heading: "Live demo", Note: "Post-quantum account", Menu: "Live demo", Bare: true, Data: data, Status: status,
		Description: "Create an ML-DSA-44 smart account on QMS Testnet in the browser and send sponsored user operations from it.",
	})
}

func (s *server) loadTry(ctx context.Context, status store.Status) (tryPage, error) {
	blocks, err := s.db.Blocks(ctx, status.Head, 14)
	if err != nil {
		return tryPage{}, err
	}
	created, err := s.db.List(ctx, store.Filter{Factory: account.Factory, Scheme: aa.MLDSA44, Outcome: aa.Success}, 100)
	if err != nil {
		return tryPage{}, err
	}
	// A replacement has the factory publish the other key. So does a recovery.
	replaced, err := s.db.List(ctx, store.Filter{Target: account.Factory, Call: replaceKeys, Scheme: aa.MLDSA44, Outcome: aa.Success}, 100)
	if err != nil {
		return tryPage{}, err
	}
	// Accounts of others swap there too, with other verifiers and signatures.
	called, err := s.db.List(ctx, store.Filter{Target: router, Verifier: account.Verifier, Size: strconv.Itoa(len(account.Placeholder)), Outcome: aa.Success}, 100)
	if err != nil {
		return tryPage{}, err
	}
	called = slices.DeleteFunc(called, func(o store.Op) bool { return o.Factory != "" }) // which creates the account too
	return newTryPage(created, called, replaced, latest(blocks, status.Finalized)), nil
}

func newTryPage(created, called, replaced []store.Op, blocks latestBlock) tryPage {
	figure := func(key, name, when, tip string, ops []store.Op) tryFigure {
		gas, of := median(ops)
		return tryFigure{key, name, when, tip, gas, of}
	}
	return tryPage{
		Figures: []tryFigure{
			figure("create", "Creation gas", "once", "Gas used by the first operation: key contract, account contract, signature check, call and overhead", created),
			figure("call", "Gas per call", "each time", "Gas used by one call of the account: signature check, call and overhead", called),
			figure("replace", "Replacement gas", "per key", "Gas used by a key replacement: new key contract, two signature checks, call and overhead", replaced),
		},
		Cards: []tryCard{
			{"create", "Creation", "Stores the public key, creates the account and makes its first call.", trySteps("Key 1", "key 1")},
			{"call", "Call", "Claims 25 kUSDC and swaps 10 kUSDC for kUSDT.", trySteps("Key 1", "key 1")},
			{"replace", "Key replacement", "The address stays. Both keys sign, then the new one takes over.", trySteps("Key 2", "keys 1 and 2")},
		},
		Latest: blocks,
	}
}

// trySteps are the steps of an operation, each with what will stand there. key
// is the one it brings or uses, by who signs.
func trySteps(key, by string) []tryStep {
	return []tryStep{
		{"key", key, "1,312 bytes"}, {"pay", "Sponsorship", "SponsorPaymaster"}, {"sign", "Signature", "By " + by},
		{"accept", "Accepted", "Operation hash"}, {"include", "Included", "Next block"}, {"final", "Finalized", "2 blocks later"},
	}
}

// median returns the middle amount of gas used, or the mean of the two in the
// middle, and how many operations have one.
func median(ops []store.Op) (int64, int) {
	var all []int64
	for _, o := range ops {
		if o.GasUsed > 0 {
			all = append(all, o.GasUsed)
		}
	}
	if len(all) == 0 {
		return 0, 0
	}
	slices.Sort(all)
	return (all[(len(all)-1)/2] + all[len(all)/2] + 1) / 2, len(all)
}
