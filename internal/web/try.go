package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Huginn-Tech/cupel/account"
	"github.com/Huginn-Tech/cupel/internal/aa"
	"github.com/Huginn-Tech/cupel/internal/store"
)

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
	// This page alone reads the chain.
	w.Header().Set("Content-Security-Policy", strings.Replace(policy, "connect-src 'self'", "connect-src 'self' "+nodeRPC, 1))
	s.render(w, r, http.StatusOK, "try", page{Title: "Live demo · Cupel", Heading: "Live demo", Note: "Post-quantum account", Menu: "Live demo", Bare: true, Data: data, Status: status})
}

func (s *server) loadTry(ctx context.Context, status store.Status) (tryPage, error) {
	blocks, err := s.db.Blocks(ctx, 14)
	if err != nil {
		return tryPage{}, err
	}
	created, err := s.db.List(ctx, store.Filter{Factory: account.Factory, Scheme: aa.MLDSA44, Outcome: aa.Success}, 100)
	if err != nil {
		return tryPage{}, err
	}
	// A replacement is the call that has the factory publish another key.
	replaced, err := s.db.List(ctx, store.Filter{Target: account.Factory, Scheme: aa.MLDSA44, Outcome: aa.Success}, 100)
	if err != nil {
		return tryPage{}, err
	}
	return newTryPage(created, replaced, latest(blocks, status.Finalized)), nil
}

func newTryPage(created, replaced []store.Op, blocks latestBlock) tryPage {
	setup, setups := median(created, otherGas)
	check, checks := median(slices.Concat(created, replaced), func(o store.Op) int64 { return o.ValidationGas })
	next, nexts := median(replaced, otherGas)
	return tryPage{
		Figures: []tryFigure{
			{"setup", "Setup gas", "once", "Gas of the first operation without the check of its signature: contract of the key, contract of the account, call and overhead", setup, setups},
			{"check", "Validation gas", "each time", "Gas of the check of one ML-DSA-44 signature. Every operation of the account pays it", check, checks},
			{"next", "New key gas", "per key", "Gas of a key replacement without the check of its signature: contract of the new key, its own signature, call and overhead", next, nexts},
		},
		Cards: []tryCard{
			{"create", "Account creation", "One operation stores the key, creates the account and makes its first call.", trySteps("Key 1", "2,420 bytes")},
			{"replace", "Key replacement", "The address stays. The key in use signs, the next key takes over.", trySteps("Key 2", "2,420 bytes, by key 1")},
		},
		Latest: blocks,
	}
}

// trySteps are the steps of an operation, each with what will stand there.
func trySteps(key, signature string) []tryStep {
	return []tryStep{
		{"key", key, "1,312 bytes"}, {"pay", "Sponsorship", "SponsorPaymaster"}, {"sign", "Signature", signature},
		{"accept", "Accepted", "Operation hash"}, {"include", "Included", "Block"}, {"final", "Finalized", "Two blocks later"},
	}
}

func otherGas(o store.Op) int64 { return o.GasUsed - o.ValidationGas }

// median returns the middle amount, or the mean of the two in the middle, and
// how many operations have one.
func median(ops []store.Op, amount func(store.Op) int64) (int64, int) {
	var all []int64
	for _, o := range ops {
		if o.ValidationGas > 0 {
			all = append(all, amount(o))
		}
	}
	if len(all) == 0 {
		return 0, 0
	}
	slices.Sort(all)
	return (all[(len(all)-1)/2] + all[len(all)/2] + 1) / 2, len(all)
}
