package web

import (
	"net/http"
	"slices"
	"time"

	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The figures of the index in the REST API: from the same results as the pages.

// costs is what validation cost a group of included operations.
type costs struct {
	Verifier   string  `json:"verifier,omitempty"`
	Scheme     string  `json:"scheme,omitempty"`
	Operations int     `json:"operations"`
	Accounts   int     `json:"accounts"`
	Lowest     int64   `json:"lowestValidationGas,omitempty"`
	Median     int64   `json:"medianValidationGas"`
	Highest    int64   `json:"highestValidationGas,omitempty"`
	InVerifier int64   `json:"medianVerifierGas,omitempty"` // inside the verifier contract
	InAccount  int64   `json:"medianAccountGas,omitempty"`  // outside of it
	Key        string  `json:"keyLocation,omitempty"`       // "call" or "stored"
	Gas        float64 `json:"validationGas"`               // sum
	Share      float64 `json:"share,omitempty"`             // of all validation gas, percent
}

func toCosts(c store.Cost, parts ...store.Cost) costs {
	return costs{c.Verifier, c.Scheme, c.Ops, c.Accounts, c.Low, c.Median, c.High, c.InVerifier, c.InAccount, keyOf(parts...), c.Gas, c.Share}
}

func (s *server) apiValidation(w http.ResponseWriter, r *http.Request) {
	by := r.URL.Query().Get("by")
	if by != "" && by != "scheme" {
		s.invalid(w, "by")
		return
	}
	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	if by == "scheme" {
		rows, err := s.schemes(ctx, status)
		if err != nil {
			s.apiFail(w, err)
			return
		}
		s.json(w, http.StatusOK, map[string]any{"schemes": rows})
		return
	}
	sizes, err := s.sizes(ctx, status)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	totals, err := s.totals(ctx, status)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	schemes, err := kept(ctx, &s.cache, status, "schemes", s.db.Schemes)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	type size struct {
		Bytes int `json:"signatureBytes"`
		costs
		Verifiers []costs `json:"verifiers"` // one without an address: no known contract
	}
	bySize := make([]size, len(sizes))
	for i, x := range sizes {
		bySize[i] = size{x.Bytes, toCosts(x.Cost, x.Parts...), make([]costs, len(x.Parts))}
		for j, p := range x.Parts {
			bySize[i].Verifiers[j] = toCosts(p, p)
		}
	}
	postQuantum, byScheme := costs{}, []costs{}
	for _, x := range schemes {
		c := costs{Scheme: x.Name, Operations: x.Ops, Accounts: x.Accounts, Median: x.Median, Gas: x.Gas}
		if x.Name == "" {
			postQuantum = c
		} else {
			byScheme = append(byScheme, c)
		}
	}
	s.json(w, http.StatusOK, map[string]any{
		"accounts": totals.Accounts, "medianValidationGas": totals.Median, "signatureSizes": totals.Sizes,
		"postQuantum": postQuantum, "schemes": byScheme, "sizes": bySize,
	})
}

// cut returns the rows of a list after the one with a key, as many as asked
// for, and the key to go on from if there are more. A key that is not in the
// list any more ends it: a client that follows the keys would never get out.
func cut[T any](rows []T, key func(T) string, after string, limit int) ([]T, string) {
	if after != "" {
		i := slices.IndexFunc(rows, func(r T) bool { return key(r) == after })
		if i < 0 {
			return nil, ""
		}
		rows = rows[i+1:]
	}
	if len(rows) <= limit {
		return rows, ""
	}
	return rows[:limit], key(rows[limit-1])
}

// party is an address as the API lists it.
type party struct {
	Address     string    `json:"address"`
	Name        string    `json:"name,omitempty"`
	Version     string    `json:"version,omitempty"`
	Operations  int       `json:"operations"`
	Accounts    int       `json:"accounts,omitempty"`
	Created     int       `json:"accountsCreated,omitempty"`
	EntryPoints []string  `json:"entryPoints,omitempty"`
	Fees        string    `json:"fees,omitempty"` // it was charged, in wei
	Median      int64     `json:"medianValidationGas,omitempty"`
	First       time.Time `json:"firstOperation"`
	Last        time.Time `json:"lastOperation"`
}

// apiRank lists the addresses of a role, busiest first.
func (s *server) apiRank(list, role string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit, ok := pageSize(q)
		if !ok {
			s.invalid(w, "limit")
			return
		}
		if after := q.Get("after"); after != "" && !isAddress.MatchString(after) {
			s.invalid(w, "after")
			return
		}
		status, err := s.status(r.Context())
		if err != nil {
			s.apiFail(w, err)
			return
		}
		all, err := s.rank(r.Context(), status, role)
		if err != nil {
			s.apiFail(w, err)
			return
		}
		rows, next := cut(all, func(p store.Party) string { return p.Address }, q.Get("after"), limit)
		out := make([]party, len(rows))
		for i, p := range rows {
			out[i] = party{
				Address: p.Address, Name: aa.Name(p.Address, role), Operations: p.Ops, Accounts: p.Accounts, Created: p.Created,
				EntryPoints: p.EntryPoints, Fees: p.Fees, Median: p.Median, First: p.First.UTC(), Last: p.Last.UTC(),
			}
			switch role {
			case "account":
				out[i].Accounts, out[i].Created = 0, 0
			case "bundler", "factory":
				out[i].Fees = ""
			case "entrypoint":
				out[i].Fees, out[i].Version, out[i].EntryPoints = "", p.Version, nil
			}
		}
		res := map[string]any{list: out}
		if next != "" {
			res["next"] = next
		}
		s.json(w, http.StatusOK, res)
	}
}

// apiReasons lists the messages of failed operations, most frequent first.
func (s *server) apiReasons(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, ok := pageSize(q)
	if !ok {
		s.invalid(w, "limit")
		return
	}
	if !isReason(q.Get("after")) {
		s.invalid(w, "after")
		return
	}
	status, err := s.status(r.Context())
	if err != nil {
		s.apiFail(w, err)
		return
	}
	all, err := s.failures(r.Context(), status)
	if err != nil {
		s.apiFail(w, err)
		return
	}
	type reason struct {
		Reason     string    `json:"reason"` // the value of the filter: "none" when there is no message
		Label      string    `json:"label,omitempty"`
		Meaning    string    `json:"meaning,omitempty"`
		Outcomes   []string  `json:"outcomes"`
		Operations int       `json:"operations"`
		Accounts   int       `json:"accounts"`
		Last       time.Time `json:"lastOperation"`
	}
	rows, next := cut(all, store.Failure.Key, q.Get("after"), limit)
	out := make([]reason, len(rows))
	for i, f := range rows {
		why := f.Why()
		out[i] = reason{f.Key(), why.Label, why.Meaning, f.Outcomes, f.Ops, f.Accounts, f.Last.UTC()}
	}
	res := map[string]any{"reasons": out}
	if next != "" {
		res["next"] = next
	}
	s.json(w, http.StatusOK, res)
}
