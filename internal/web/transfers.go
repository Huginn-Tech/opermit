package web

import (
	"context"
	"fmt"
	"html/template"
	"strings"
	"sync"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The tokens an operation moved. What a token is called and how many decimals
// it has is asked of the token, which can be anybody's: its address always
// stands beside the name.

const (
	maxTransfers = 25              // of an operation that are listed
	tokenKept    = time.Hour       // the answer of a token
	tokenWait    = 2 * time.Second // for all of a page, which comes without them after that
	tokenRuns    = 2               // tokens asked at a time, for all pages
)

var tokenSlots = make(chan struct{}, tokenRuns)

// transfer is one as the API returns it and a page shows it.
type transfer struct {
	store.Transfer
	bundle.TokenInfo
}

// transfers are the first of an operation, and how many it has.
type transfers struct {
	List  []transfer
	Total int
}

func (s *server) transfers(ctx context.Context, o store.Op) (transfers, error) {
	if o.LogEnd <= o.LogStart {
		return transfers{}, nil
	}
	found, err := result(ctx, s.cache.visitors(), "transfers "+path(o), "", time.Minute, true, func(ctx context.Context) (transfers, error) {
		list, total, err := s.db.Transfers(ctx, o, maxTransfers)
		t := transfers{Total: total}
		for _, l := range list {
			t.List = append(t.List, transfer{Transfer: l})
		}
		return t, err
	})
	if err != nil || s.bundler == nil {
		return found, err
	}
	ctx, cancel := context.WithTimeout(ctx, tokenWait)
	defer cancel()
	named := transfers{make([]transfer, len(found.List)), found.Total} // the cache keeps its own
	var asked sync.WaitGroup
	for i, t := range found.List {
		asked.Go(func() {
			// Without an answer the address and the plain number remain.
			t.TokenInfo, _ = lookup(ctx, &s.tokens, t.Token, tokenKept, func(ctx context.Context) (info bundle.TokenInfo, err error) {
				select {
				case tokenSlots <- struct{}{}:
					defer func() { <-tokenSlots }()
				case <-ctx.Done():
					return info, ctx.Err()
				}
				err = s.bundler.get(ctx, "/token/"+t.Token, &info)
				return info, err
			})
			named.List[i] = t
		})
	}
	asked.Wait()
	return named, nil
}

// Contract is the address of the token, never a name in its place.
func (t transfer) Contract() template.HTML {
	return draw("address", addressPart{Address: t.Token, Also: aa.Name(t.Token, "contract")})
}

// Amount is in whole tokens, or in the smallest unit when the token does not
// say how many decimals it has.
func (t transfer) Amount() template.HTML {
	shown, exact := "#"+t.TokenID, ""
	switch {
	case t.TokenID != "":
		if len(t.TokenID) > 12 {
			shown, exact = "#"+short(t.TokenID), t.TokenID
		}
	case t.Decimals == nil:
		shown, exact = shorten(num(t.Value))
		shown += " base units"
	default:
		if shown, exact = units(t.Value, *t.Decimals); exact == "" {
			shown, exact = shorten(shown)
		} else {
			shown, _ = shorten(shown)
		}
	}
	if exact == "" {
		return template.HTML(escaped(shown))
	}
	return template.HTML(`<span data-tip="` + escaped(exact) + `">` + escaped(shown) + `</span>`)
}

// shorten writes an amount with more than 20 digits before the point as
// 1.157e77, and returns the whole amount with it.
func shorten(amount string) (shown, exact string) {
	whole, _, _ := strings.Cut(amount, ".")
	if len(whole) <= 20 {
		return amount, ""
	}
	digits := strings.ReplaceAll(whole, ",", "")
	return fmt.Sprintf("%s.%se%d", digits[:1], digits[1:4], len(digits)-1), amount
}

const noAddress = "0x0000000000000000000000000000000000000000"

// Party is one side of a transfer. A token comes from no address when it is
// made and goes to none when it is destroyed; none is the word for that.
func (p opPage) Party(a, none string) template.HTML {
	switch a {
	case noAddress:
		return template.HTML(`<span class="dim">` + none + `</span>`)
	case p.Sender:
		return draw("address", addressPart{Address: a, Name: "This account", Plain: true, Mark: glyph(a, 16)})
	}
	return address(a, "contract")
}
