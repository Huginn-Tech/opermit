package store

import (
	"context"
	"math/big"
	"strings"

	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/jackc/pgx/v5"
)

// Transfer is a token transfer that an operation made. It has a value, or the
// number of a token that exists once.
type Transfer struct {
	Token   string `json:"token"`
	From    string `json:"from"`
	To      string `json:"to"`
	Value   string `json:"value,omitempty"`   // decimal, in the smallest unit of the token
	TokenID string `json:"tokenId,omitempty"` // decimal
}

// evTransfer is Transfer(address,address,uint256), the same in ERC-20 and
// ERC-721. The latter has its last argument among the topics.
const evTransfer = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

// Transfers returns the first token transfers of an operation in the order of
// its logs, and how many there are. The receipt of a bundle has the logs of all
// its operations; one too large to store has none.
func (db *DB) Transfers(ctx context.Context, o Op, limit int) (all []Transfer, total int, err error) {
	if o.LogEnd <= o.LogStart {
		return nil, 0, nil
	}
	rows, err := db.site.Query(ctx, `
		select l->>'address', l->'topics'->>1, l->'topics'->>2, coalesce(l->'topics'->>3, ''), l->>'data', count(*) over ()
		from bundles, jsonb_array_elements(receipt->'logs') with ordinality x(l, n)
		where tx_hash = $1 and n > $2 and n <= $3 and l->'topics'->>0 = $4
			and (jsonb_array_length(l->'topics') = 4 or jsonb_array_length(l->'topics') = 3 and length(l->>'data') = 66)
		order by n limit $5`, o.TxHash, o.LogStart, o.LogEnd, evTransfer, limit)
	if err != nil {
		return nil, 0, err
	}
	all, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Transfer, error) {
		var t Transfer
		var id, data string
		if err := row.Scan(&t.Token, &t.From, &t.To, &id, &data, &total); err != nil {
			return t, err
		}
		t.Token, t.From, t.To = strings.ToLower(t.Token), address(t.From), address(t.To)
		if id != "" {
			t.TokenID = decimal(id)
		} else {
			t.Value = decimal(data)
		}
		return t, nil
	})
	return all, total, err
}

// address reads one from a word of 32 bytes, as decimal reads a number.
func address(word string) string { return "0x" + word[len(word)-40:] }
func decimal(word string) string { return new(big.Int).SetBytes(eth.Bytes(word)).String() }
