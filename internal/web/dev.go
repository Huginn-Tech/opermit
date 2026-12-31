package web

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"math/big"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/eth"
	"github.com/Huginn-Tech/opermit/internal/store"
)

// The page for developers says what an account needs to use the public endpoint
// and checks one against it.

// QMS Testnet as its operators run it.
const (
	chainID  = 19480
	nodeRPC  = "https://rpc.testnet.qms.finance"
	faucet   = "https://faucet.testnet.qms.finance"
	explorer = "https://testnet.qmsscan.io"
)

// example is an account to try the check with.
type example struct{ Name, Href string }

type developersPage struct {
	Endpoint string
	Limits   map[string]int
	Bundler  *bundle.Status // nil without an answer
	Schemes  []schemeRow
	Top      int64 // highest median
	Starter  *starter
	Service  store.Service

	Asked   string // as it was typed
	Check   *accountCheck
	Problem template.HTML // in place of a check
	Key     *bundle.KeyCheck
	KeyWord string // what is wrong with the key that was given
	Tries   []example
}

func (s *server) developers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status, err := s.status(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	p := developersPage{Endpoint: "https://" + r.Host + "/rpc", Limits: limits()}
	if p.Schemes, err = s.schemes(ctx, status); err != nil {
		s.fail(w, err)
		return
	}
	for _, row := range p.Schemes {
		p.Top = max(p.Top, row.Median)
	}
	known, err := kept(ctx, &s.cache, status, "developers", s.loadDevelopers)
	if err != nil {
		s.fail(w, err)
		return
	}
	p.Starter, p.Tries = known.Starter, known.Tries
	if s.bundler != nil {
		if p.Bundler, err = s.bundlerStatus(ctx); err != nil {
			slog.Warn("developers", "err", err)
			p.Bundler = nil
		}
		if p.Service, err = s.service(ctx); err != nil {
			s.fail(w, err)
			return
		}
	}
	p.Asked = strings.TrimSpace(r.URL.Query().Get("account"))
	if p.Asked != "" {
		p.Check, p.Problem = s.checkTyped(ctx, clientOf(r), p.Asked)
		if c := p.Check; p.Fills() {
			p.Starter = &starter{c.Address, "0x" + c.next().Text(16), "0x", c.Placeholder()}
		}
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 2*maxKeyBody)
		p.Key, p.KeyWord = s.compareTyped(ctx, clientOf(r), p.Asked, p.Check, r.PostFormValue("key"))
	}
	s.render(w, r, http.StatusOK, "developers", page{
		Title: "Developers · Opermit", Heading: "Developers", Menu: "Developers", Tab: "Guide", Bare: true, Status: status, Data: p,
		Description: "Code in TypeScript, Go and curl for a user operation on QMS Testnet, with an account check, signature schemes, sponsorship and limits.",
	})
}

func (s *server) loadDevelopers(ctx context.Context) (*developersPage, error) {
	p := &developersPage{}
	var err error
	if p.Starter, err = s.starter(ctx); err != nil {
		return nil, err
	}
	// One account for each answer the check can give.
	try := func(name string, f store.Filter) error {
		ops, err := s.db.List(ctx, f, 1)
		if len(ops) > 0 {
			p.Tries = append(p.Tries, example{name, "/developers?account=" + ops[0].Sender + "#account"})
		}
		return err
	}
	if err := cmp.Or(
		try("SimpleAccount", store.Filter{Factory: aa.SimpleFactory, EntryPoint: bundle.EntryPoint, Outcome: store.Included}),
		try(aa.MLDSA44, store.Filter{Scheme: aa.MLDSA44, EntryPoint: bundle.EntryPoint}),
		try(aa.LMS, store.Filter{Scheme: aa.LMS, EntryPoint: bundle.EntryPoint}),
	); err != nil {
		return nil, err
	}
	points, err := s.db.EntryPoints(ctx)
	if i := slices.IndexFunc(points, func(a string) bool { return a != bundle.EntryPoint }); i >= 0 {
		err = try("Other EntryPoint", store.Filter{EntryPoint: points[i], Outcome: store.Included})
	}
	if err != nil {
		return nil, err
	}
	p.Tries = append(p.Tries, example{"No contract", "/developers?account=" + aa.Opermit + "#account"}) // a wallet
	return p, nil
}

// schemeRow is a signature scheme as operations used it. The API returns the
// same.
type schemeRow struct {
	Name        string   `json:"scheme"`
	Verifiers   []string `json:"verifiers"` // empty: the account's own code
	Sizes       []int    `json:"signatureBytes"`
	Low         int64    `json:"lowestValidationGas"`
	Median      int64    `json:"medianValidationGas"`
	High        int64    `json:"highestValidationGas"`
	Ops         int      `json:"operations"`
	Accounts    int      `json:"accounts"`
	Sent        int      `json:"sentByBundler"`                  // of all, by the public endpoint
	Placeholder string   `json:"placeholderSignature,omitempty"` // to estimate gas with

	own bool // the account's own code checked some
}

// schemes are the most expensive first.
func (s *server) schemes(ctx context.Context, status store.Status) ([]schemeRow, error) {
	return kept(ctx, &s.cache, status, "scheme rows", func(ctx context.Context) ([]schemeRow, error) {
		all, err := s.schemeSums(ctx, status)
		if err != nil {
			return nil, err
		}
		rows := []schemeRow{}
		for _, x := range all {
			if x.Name == "" { // the sum
				continue
			}
			row := schemeRow{Name: x.Name, Verifiers: []string{}, Median: x.Median, Ops: x.Ops, Accounts: x.Accounts}
			sizes, err := s.db.Sizes(ctx, store.Filter{Scheme: x.Name})
			if err != nil {
				return nil, err
			}
			row.add(sizes)
			sent, err := s.db.Count(ctx, store.Filter{Scheme: x.Name, Bundler: s.bundlerAddress(ctx), Outcome: store.Included})
			if err != nil {
				return nil, err
			}
			row.Sent = sent.Of(store.Included)
			rows = append(rows, row)
		}
		slices.SortStableFunc(rows, func(a, b schemeRow) int { return cmp.Compare(b.Median, a.Median) })
		return rows, nil
	})
}

func (row *schemeRow) add(sizes []store.Size) {
	for _, z := range sizes {
		row.Sizes = append(row.Sizes, z.Bytes)
		row.High = max(row.High, z.High)
		if row.Low == 0 || z.Low > 0 && z.Low < row.Low {
			row.Low = z.Low
		}
		for _, part := range z.Parts {
			row.own = row.own || part.OwnCode
			if part.Verifier != "" && !slices.Contains(row.Verifiers, part.Verifier) {
				row.Verifiers = append(row.Verifiers, part.Verifier)
			}
		}
	}
	slices.Sort(row.Sizes)
	slices.Sort(row.Verifiers)
	for _, n := range row.Sizes {
		if b := bundle.Placeholder(n); b != nil && row.Placeholder == "" {
			row.Placeholder = eth.Hex(b)
		}
	}
}

// Bytes is the range of the signature sizes.
func (row schemeRow) Bytes() string {
	if len(row.Sizes) == 0 {
		return "–"
	}
	return span(row.Sizes[0], row.Sizes[len(row.Sizes)-1])
}

// span is a range of sizes.
func span(low, high int) string {
	if low == high {
		return num(low)
	}
	return num(low) + " to " + num(high)
}

// Checker names what checks the signatures.
func (row schemeRow) Checker() template.HTML {
	if len(row.Verifiers) == 0 {
		return "Account code"
	}
	by := template.HTML(plural(len(row.Verifiers), "verifier"))
	name := aa.Name(row.Verifiers[0], "contract")
	switch {
	case len(row.Verifiers) == 1:
		by = address(row.Verifiers[0], "contract")
	case name != "" && !slices.ContainsFunc(row.Verifiers, func(a string) bool { return aa.Name(a, "contract") != name }):
		by = template.HTML(escaped(fmt.Sprintf("%d × %s", len(row.Verifiers), name)))
	}
	if row.own {
		by += ", account code"
	}
	return by
}

// placeholder is a signature to estimate gas with.
type placeholder struct {
	Name string
	Size int
}

func (p placeholder) Hex() string { return eth.Hex(bundle.Placeholder(p.Size)) }

func (developersPage) Placeholders() []placeholder {
	return []placeholder{
		{"ECDSA", 65}, {aa.MLDSA44, len(account.PlaceholderFor(false))}, {aa.MLDSA44 + " + ECDSA", len(account.PlaceholderFor(true))}, {aa.LMS, 2508},
	}
}

type contractRow struct{ Name, Address string }

// Factory creates the accounts that the page describes.
func (developersPage) Factory() string { return account.Factory }

// AtLeast is a price that is accepted too when the network's moves by some wei:
// the first two digits, rounded up.
func (developersPage) AtLeast(wei string) string {
	n, _ := strconv.ParseInt(wei, 10, 64)
	unit := int64(1)
	for n/unit >= 100 {
		unit *= 10
	}
	return gwei(strconv.FormatInt((n+unit-1)/unit*unit, 10))
}

// Contracts are the addresses a developer needs, beside the factories.
func (developersPage) Contracts() []contractRow {
	rows := []contractRow{
		{aa.Name(account.Verifier, "contract"), account.Verifier},
		{"P256VERIFY", "0x0000000000000000000000000000000000000100"},
		{"CREATE2 deployer", "0x4e59b44847b379578588920ca78fbf26c0b4956c"},
		{"Multicall3", "0xca11bde05977b3631167028862be2a173976ca11"},
	}
	for i := range rows {
		rows[i].Address = aa.Checksum(rows[i].Address)
	}
	return rows
}

// HasKey tells whether a public key can be compared with that of the account.
func (p developersPage) HasKey() bool {
	return p.Check != nil && p.Check.Contract != nil && p.Check.Contract.Key != ""
}

func (developersPage) Node() string     { return nodeRPC }
func (developersPage) Faucet() string   { return faucet }
func (developersPage) Explorer() string { return explorer }

// accountCheck is what is known of an account: from the index, and when there
// is a bundler from the chain.
type accountCheck struct {
	Address string
	Ops     int
	Last    time.Time
	Factory string // that created it in an operation, or empty

	EntryPoint string // of its operations, the latest first, until the contract says so
	Schemes    []string
	Verifiers  []string
	Sizes      []int  // of its signatures
	Gas        int64  // median of its validation
	Largest    int    // bytes of the largest of its latest operations
	Role       string // in the index, of a contract that is no account
	Created    string // the latest account of a factory

	State    *bundle.Account // nil when it is not known, and so are the next two
	Contract *bundle.Contract
	Sponsor  *bundle.SponsorDecision
	Today    int             // operations sponsored in the last day
	Fields   json.RawMessage // of the last operation
}

// checkedOps is how many of an account's operations are read in full.
const checkedOps = 5

// signedBy are the operations that an account accepted. Anybody can name it in
// one that reverts.
func signedBy(a string) store.Filter { return store.Filter{Sender: a, Outcome: store.Included} }

// indexedAccount returns a copy of its own. The figures of a busy account take
// the database long, so they are kept; one without operations takes no room.
func (s *server) indexedAccount(ctx context.Context, a string) (*accountCheck, error) {
	ops, err := s.db.List(ctx, signedBy(a), checkedOps)
	if err != nil || len(ops) == 0 {
		return &accountCheck{Address: a}, err
	}
	status, err := s.status(ctx)
	if err != nil {
		return nil, err
	}
	c, err := kept(ctx, s.cache.visitors(), status, "check "+a, func(ctx context.Context) (accountCheck, error) { return s.accountFigures(ctx, a, ops) })
	if err != nil {
		return nil, err
	}
	last, err := s.db.OpAt(ctx, ops[0].TxHash, int32(ops[0].Index))
	if err == nil && len(last) > 0 && ops[0].EntryPoint == bundle.EntryPoint {
		c.Fields = last[0].UserOp
	}
	return &c, err
}

func (s *server) accountFigures(ctx context.Context, a string, ops []store.Op) (c accountCheck, err error) {
	c.Address = a
	f := signedBy(a)
	c.EntryPoint = ops[0].EntryPoint
	latest, err := s.db.List(ctx, store.Filter{Sender: a}, 1) // of any outcome, as the count is
	if err != nil || len(latest) == 0 {
		return c, err
	}
	c.Last = latest[0].Time
	count, err := s.db.Count(ctx, f)
	if err != nil {
		return c, err
	}
	c.Ops = count.Of("")
	if first, err := s.db.First(ctx, f); err != nil {
		return c, err
	} else if first != nil {
		c.Factory = first.Factory
	}
	figures, err := s.db.Address(ctx, f)
	if err != nil {
		return c, err
	}
	c.Gas = figures.ValidationGas
	sizes, err := s.db.Sizes(ctx, f)
	if err != nil {
		return c, err
	}
	for _, z := range sizes {
		c.Sizes = append(c.Sizes, z.Bytes)
		for _, part := range z.Parts {
			if part.Scheme != "" && !slices.Contains(c.Schemes, part.Scheme) {
				c.Schemes = append(c.Schemes, part.Scheme)
			}
			if part.Verifier != "" && !slices.Contains(c.Verifiers, part.Verifier) {
				c.Verifiers = append(c.Verifiers, part.Verifier)
			}
		}
	}
	for _, o := range ops {
		full, err := s.db.OpAt(ctx, o.TxHash, int32(o.Index))
		if err != nil {
			return c, err
		}
		if len(full) > 0 {
			var fields map[string]string
			json.Unmarshal(full[0].UserOp, &fields)
			c.Largest = max(c.Largest, operationBytes(fields))
		}
	}
	return c, nil
}

// operationBytes counts an operation as the bundler's limit does: initCode,
// callData, paymasterAndData and signature.
func operationBytes(fields map[string]string) int {
	n := 0
	for _, name := range []string{"initCode", "factory", "factoryData", "callData", "paymaster", "paymasterData", "paymasterAndData", "signature"} {
		n += len(strings.TrimPrefix(fields[name], "0x")) / 2
	}
	if fields["paymaster"] != "" {
		n += 32 // its two gas limits
	}
	return n
}

var errNoAnswer = errors.New("the bundler did not answer")

// checkAccount costs its client as much as an estimate, as it makes the node
// run a validation. That is asked first: the index has work with it too.
func (s *server) checkAccount(ctx context.Context, client netip.Prefix, a string) (*accountCheck, error) {
	if s.bundler == nil {
		return s.indexedAccount(ctx, a)
	}
	done, err := s.bundler.turn(ctx, client, s.bundler.estimates, estimateCost)
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTime)
	defer cancel()
	c, err := s.indexedAccount(ctx, a)
	if err != nil {
		return nil, err
	}
	if c.State = s.accountState(ctx, a, bundle.EntryPoint); c.State == nil {
		return nil, errNoAnswer
	}
	if c.State.Code == 0 {
		return c, nil
	}
	c.Contract = &bundle.Contract{}
	last := c.Fields
	if len(last) > maxCall { // the bundler does not read it
		last = nil
	}
	if err := s.bundler.ask(ctx, http.MethodPost, "/contract/"+a, last, c.Contract); err != nil {
		return nil, errors.Join(errNoAnswer, err)
	}
	c.EntryPoint = cmp.Or(c.Contract.EntryPoint, c.EntryPoint)
	if !c.validates() {
		if c.Role, err = s.db.Role(ctx, a); err != nil {
			return nil, err
		}
		if c.Role == "factory" {
			made, err := s.db.List(ctx, store.Filter{Factory: a}, 1)
			if err != nil {
				return nil, err
			}
			if len(made) > 0 {
				c.Created = made[0].Sender
			}
		}
		return c, nil
	}
	if !c.counts() {
		c.Sponsor = &bundle.SponsorDecision{Sender: a, Reason: "sponsorship is for accounts on the canonical EntryPoint v0.7"}
		return c, nil
	}
	if c.Sponsor, err = s.sponsorDecision(ctx, a, ""); err != nil {
		return nil, errors.Join(errNoAnswer, err)
	}
	if status, err := s.bundlerStatus(ctx); err == nil && status.Sponsorship != nil {
		if c.Today, err = s.db.SponsoredOps(ctx, bundle.EntryPoint, status.Sponsorship.Paymaster, a); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// checkTyped checks what a visitor typed, or says what is wrong with it.
func (s *server) checkTyped(ctx context.Context, client netip.Prefix, typed string) (*accountCheck, template.HTML) {
	if h := strings.ToLower(typed); isHash.MatchString(h) {
		return nil, template.HTML(`<span class="bad">This is a hash.</span> <a class="lk" href="/op/` + h + `">Open the operation</a>`)
	}
	if m := inAddress.FindStringSubmatch(typed); m != nil { // in quotes, or in the address of a page
		typed = "0x" + m[1]
	}
	a, fits := readAddress(typed)
	switch {
	case a == "":
		return nil, `<span class="bad">An address is 0x and 40 characters.</span>`
	case !fits:
		return nil, `<span class="bad">The checksum of this address is wrong.</span>`
	}
	c, err := s.checkAccount(ctx, client, a)
	var busy *aa.Rejection
	if errors.As(err, &busy) {
		return nil, `<span class="bad">Too many requests.</span> <span>Try again in a minute.</span>`
	} else if err != nil {
		slog.Warn("account check", "err", err)
		return nil, template.HTML(`<span class="bad">No response.</span> <a class="lk" href="/developers?account=` + a + `#account">Try again</a>`)
	}
	return c, ""
}

// need is one requirement of the public endpoint and how an account meets it.
type need struct {
	Name, Text string
	Met        string // "yes", "no", or empty where nothing is to be met or it is not known
	Got        template.HTML
	End        string // small, at the right
}

// Needs lists the requirements, with the answers for the account when there is
// one. An unmet one is repeated beside its answer. Without an account the two
// that are among the limits stay out.
func (p developersPage) Needs() []need {
	l := p.Limits
	rows := []need{
		{Name: "Account", Text: "With or without operations so far"},
		{Name: "Contract", Text: "At the address, or created by the first operation"},
		{Name: "EntryPoint", Text: "v0.7 at the canonical address"},
		{Name: "Signature", Text: "Any scheme"},
		{Name: "Operation size", Text: "Up to " + num(l["bytes"]) + " bytes"},
		{Name: "Validation gas", Text: "Up to " + num(l["validation"])},
		{Name: "Wrong signature", Text: "validateUserOp returns 1 and does not revert"},
		{Name: "Nonce", Text: fmt.Sprintf("Any key; %d pending operations on different keys", l["sender"])},
		{Name: "Funds", Text: "Balance, deposit or a paymaster"},
		{Name: "Sponsorship", Text: "Any account on EntryPoint v0.7"},
	}
	if p.Check == nil {
		return slices.DeleteFunc(rows, func(n need) bool { return n.Name == "Operation size" || n.Name == "Validation gas" })
	}
	for i, got := range p.Check.answers(l) {
		got.Name, got.Text = rows[i].Name, rows[i].Text
		if got.Met == "no" && got.End == "" {
			got.End = got.Text
		}
		rows[i] = got
	}
	return rows
}

// answers follow the order of the requirements.
func (c *accountCheck) answers(limits map[string]int) [10]need {
	small := func(s string) template.HTML {
		return template.HTML(` <span class="dim">` + escaped(s) + `</span>`)
	}
	met := func(ok bool) string {
		if ok {
			return "yes"
		}
		return "no"
	}
	var n [10]need
	for i := range n {
		n[i].Got = dash
	}
	none := c.State != nil && c.State.Code == 0
	n[0] = need{Got: address(c.Address, "account")}
	if c.Ops > 0 {
		n[0].Got += small(plural(c.Ops, "operation"))
	}
	switch {
	case none:
		n[1] = need{Met: "no", Got: "None"}
		n[9].Got = "Any account on EntryPoint v0.7"
	case c.Factory != "":
		n[1] = need{Met: "yes", Got: "Created by " + address(c.Factory, "factory")}
	case c.State != nil:
		n[1] = need{Met: "yes", Got: "Deployed"}
	}
	switch {
	case c.EntryPoint != "":
		n[2] = need{Met: met(c.EntryPoint == bundle.EntryPoint), Got: address(c.EntryPoint, "entrypoint"), End: "needs v0.7 at " + short(entryPoint)}
		if n[2].Met == "yes" {
			n[2].End = ""
		}
	case c.Contract != nil:
		n[2] = need{Met: "no", Got: "Not readable"}
	}
	if len(c.Sizes) > 0 {
		sizes := make([]string, len(c.Sizes))
		for i, b := range c.Sizes {
			sizes[i] = num(b)
		}
		size := strings.Join(sizes[:min(3, len(sizes))], ", ") + " bytes"
		got := template.HTML(size)
		if len(c.Schemes) > 0 {
			got = template.HTML(escaped(strings.Join(c.Schemes, ", "))) + small(size)
		} else if len(c.Verifiers) > 0 {
			got = address(c.Verifiers[0], "contract") + small(size)
		}
		n[3] = need{Met: "yes", Got: got}
	} else if c.Contract != nil && c.Contract.Key != "" {
		n[3] = need{Met: "yes", Got: aa.MLDSA44}
	}
	if c.Largest > 0 {
		n[4] = need{Met: met(c.Largest <= limits["bytes"]), Got: template.HTML(num(c.Largest)+" bytes") + small("largest so far")}
	}
	if c.Gas > 0 {
		n[5] = need{Met: met(c.Gas <= int64(limits["validation"])), Got: template.HTML(num(c.Gas)) + small("median")}
	}
	if c.Contract != nil {
		if !c.validates() { // nothing more is asked of what is no account
			n[6].Got = "No response"
			return n
		}
		switch c.Contract.Mismatch {
		case bundle.SignatureRejected:
			n[6] = need{Met: "yes", Got: "Returns 1"}
		case bundle.SignatureReverted:
			n[6] = need{Met: "no", Got: "Reverts"}
		case bundle.SignatureAccepted:
			n[6] = need{Met: "no", Got: "Accepted"}
		}
	}
	if c.State != nil {
		if c.counts() {
			n[7] = need{Met: "yes", Got: template.HTML("Next "+num(c.State.Nonce)) + small("on key 0")}
		}
		switch {
		case c.funds() > 0:
			n[8] = need{Met: "yes"}
			if c.State.Balance.Sign() > 0 {
				n[8].Got += coin(c.State.Balance.String()) + small("balance") + " "
			}
			if c.State.Deposit.Sign() > 0 {
				n[8].Got += coin(c.State.Deposit.String()) + small("deposit")
			}
		case c.sponsored():
			n[8] = need{Met: "yes", Got: "None, the paymaster pays"}
		default:
			n[8] = need{Met: "no", Got: "None"}
		}
	}
	if c.Sponsor != nil {
		today := small(fmt.Sprintf("%d of %d operations today", c.Today, limits["sponsored"]))
		switch {
		case !c.counts():
			n[9] = need{Met: "no", Got: "Not covered", End: "needs the canonical EntryPoint"}
		case c.Sponsor.Sponsored:
			n[9] = need{Met: "yes", Got: "Covered" + today}
		default: // its operations or the budget of the day are used up, or it is banned for a day
			n[9] = need{Met: "no", Got: "Not today" + today, End: "again within 24 hours"}
		}
	}
	return n
}

// counts says whether the nonce is the account's: it is read at EntryPoint
// v0.7, where an account of another one has none.
func (c *accountCheck) counts() bool { return c.EntryPoint == "" || c.EntryPoint == bundle.EntryPoint }

// validates says whether the contract is an account. One of another EntryPoint
// was not asked.
func (c *accountCheck) validates() bool {
	return c.Ops > 0 || c.Contract.Validates || !c.counts()
}

// Placeholder is a signature to estimate the account's gas with, or empty. One
// that was not made for this account could have another layout at the same
// length. That of its last operation has the right form and signs no other. An
// account without one has answered to that of ECDSA, or reverted.
func (c *accountCheck) Placeholder() string {
	switch last := c.last().Signature; {
	case c.Contract != nil && c.Contract.Key != "":
		return eth.Hex(bundle.Placeholder(c.Contract.Size))
	case last == "" && c.Contract != nil && c.Contract.Mismatch == bundle.SignatureRejected:
		return eth.Hex(bundle.Placeholder(65))
	default:
		return last
	}
}

type lastOp struct{ Nonce, CallData, Signature string }

// last is the last operation of the account, empty when it had none at the
// public endpoint's EntryPoint.
func (c *accountCheck) last() (o lastOp) {
	json.Unmarshal(c.Fields, &o)
	return o
}

// next is the nonce after that of the last operation. LMS signs with a leaf
// once and has the leaf for a nonce key.
func (c *accountCheck) next() *big.Int {
	n, ok := new(big.Int).SetString(c.last().Nonce, 0)
	switch {
	case !ok:
		return new(big.Int)
	case slices.Contains(c.Schemes, aa.LMS):
		return n.Lsh(n.Add(n.Rsh(n, 64), big.NewInt(1)), 64)
	}
	return n.Add(n, big.NewInt(1))
}

func (c *accountCheck) sponsored() bool { return c.Sponsor != nil && c.Sponsor.Sponsored }

// funds is the sign of what the account can pay with.
func (c *accountCheck) funds() int {
	return new(big.Int).Add(c.State.Balance, c.State.Deposit).Sign()
}

// verdict is the result of a check and the next step, with the placeholder that
// it speaks of.
type verdict struct {
	OK          bool
	Word, Next  string
	Placeholder string
	Link        menuItem
}

func (p developersPage) Verdict() verdict {
	c := p.Check
	no := func(word, next string) verdict { return verdict{Word: word, Next: next} }
	yes := func(next string) verdict {
		return verdict{true, "Supported", next, c.Placeholder(), menuItem{"Code for this account", "#start"}}
	}
	switch {
	case c.State == nil: // no bundler: only the index was asked
		if c.Ops == 0 {
			return no("No operations", "The address has sent none so far.")
		}
		if c.EntryPoint == bundle.EntryPoint {
			return yes("Estimate, then sign and send.")
		}
	case c.State.Code == 0:
		return verdict{Word: "No contract", Next: "factory and factoryData go into the first operation.", Link: menuItem{"Code for a SimpleAccount", "#start"}}
	case c.Created != "":
		return verdict{Word: "Factory", Link: menuItem{"Check its latest account", "/developers?account=" + c.Created + "#account"}}
	case c.Role != "":
		return verdict{Word: addressRoles[c.Role].Word, Link: menuItem{"Open its page", "/address/" + c.Address}}
	case !c.validates():
		return no("Not an account", "validateUserOp does not respond.")
	case c.EntryPoint == "":
		return no("No EntryPoint", "entryPoint() does not respond.")
	}
	switch {
	case c.EntryPoint != bundle.EntryPoint:
		return no("Other EntryPoint", "The bundler accepts operations of the canonical EntryPoint v0.7.")
	case c.Largest > p.Limits["bytes"] || c.Gas > int64(p.Limits["validation"]):
		return no("Over a limit", "Its operations so far exceed the bundler's limits.")
	case c.funds() == 0 && !c.sponsored():
		return yes("Fund the account or use a paymaster, then estimate, sign and send.")
	case c.Contract.Mismatch == bundle.SignatureReverted:
		return yes("A wrong signature reverts, so set the gas limits yourself, then sign and send.")
	}
	if c.Placeholder() != "" {
		return yes("Estimate with the placeholder, then sign and send.")
	}
	return yes("Estimate with a signature of the same form and length, then sign and send.")
}

// Fills says whether the code of the page is for the account that was checked.
func (p developersPage) Fills() bool {
	return p.Check != nil && p.Check.Contract != nil && p.Verdict().OK
}

const maxKeyBody = 4 << 10 // bytes: a public key in hex has 2,624

// readKey reads an ML-DSA-44 public key in hex, or says what is wrong. The
// input is never repeated: it may be a secret by mistake.
func readKey(typed string) ([]byte, string) {
	digits := strings.TrimPrefix(strings.Join(strings.Fields(typed), ""), "0x")
	key, err := hex.DecodeString(digits)
	switch {
	case digits == "":
		return nil, "Public key missing."
	case err != nil || len(key) != account.PublicKeySize:
		return nil, "A public key is " + num(account.PublicKeySize) + " bytes in hex."
	}
	return key, ""
}

func (s *server) compareKey(ctx context.Context, client netip.Prefix, a string, key []byte) (*bundle.KeyCheck, error) {
	done, err := s.bundler.turn(ctx, client, s.bundler.estimates, estimateCost)
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callTime)
	defer cancel()
	k := &bundle.KeyCheck{}
	if err := s.bundler.ask(ctx, http.MethodPost, "/contract/"+a+"/key", key, k); err != nil {
		return nil, errors.Join(errNoAnswer, err)
	}
	return k, nil
}

func (s *server) compareTyped(ctx context.Context, client netip.Prefix, asked string, c *accountCheck, typed string) (*bundle.KeyCheck, string) {
	key, wrong := readKey(typed)
	switch {
	case wrong != "":
		return nil, wrong
	case asked == "":
		return nil, "Account address missing."
	case c == nil:
		return nil, "The account was not checked."
	case c.Contract == nil || c.Contract.Key == "":
		return nil, "This account has no ML-DSA-44 key contract."
	}
	k, err := s.compareKey(ctx, client, c.Address, key)
	var busy *aa.Rejection
	if errors.As(err, &busy) {
		return nil, "Too many requests. Try again in a minute."
	} else if err != nil {
		return nil, "No response. Try again shortly."
	}
	return k, ""
}

// apiAccount serves the check of an account.
func (s *server) apiAccount(w http.ResponseWriter, r *http.Request) {
	a, fits := readAddress(r.PathValue("address"))
	if a == "" || !fits {
		s.apiError(w, http.StatusBadRequest, "invalid address")
		return
	}
	c, err := s.checkAccount(r.Context(), clientOf(r), a)
	if err != nil {
		s.busy(w, err)
		return
	}
	out := map[string]any{"address": c.Address, "operations": c.Ops}
	set := func(name string, v any, known bool) {
		if known {
			out[name] = v
		}
	}
	set("lastOperation", c.Last.UTC(), c.Ops > 0)
	set("factory", c.Factory, c.Factory != "")
	set("entryPoint", c.EntryPoint, c.EntryPoint != "")
	set("schemes", c.Schemes, len(c.Schemes) > 0)
	set("verifiers", c.Verifiers, len(c.Verifiers) > 0)
	set("signatureBytes", c.Sizes, len(c.Sizes) > 0)
	set("medianValidationGas", c.Gas, c.Gas > 0)
	set("largestOperation", c.Largest, c.Largest > 0)
	if st := c.State; st != nil {
		out["block"], out["deployed"] = st.Block, st.Code > 0
		set("nonce", st.Nonce, c.counts())
		out["balance"] = st.Balance.String()
		set("deposit", st.Deposit.String(), c.counts())
	}
	if k := c.Contract; k != nil {
		out["account"] = c.validates()
		set("role", c.Role, c.Role != "")
		set("keyContract", k.Key, k.Key != "")
		set("wrongSignature", k.Mismatch, k.Mismatch != "")
	}
	if hex := c.Placeholder(); hex != "" {
		out["placeholderSignature"] = hex
	}
	if d := c.Sponsor; d != nil {
		sponsorship := map[string]any{"sponsored": d.Sponsored, "today": c.Today}
		if d.Reason != "" {
			sponsorship["reason"] = d.Reason
		}
		out["sponsorship"] = sponsorship
	}
	s.json(w, http.StatusOK, out)
}

// busy answers for a call that did not reach the node.
func (s *server) busy(w http.ResponseWriter, err error) {
	var limit *aa.Rejection
	if errors.As(err, &limit) {
		s.apiError(w, http.StatusTooManyRequests, limit.Message)
		return
	}
	s.apiFail(w, err)
}

// apiKey compares a public key with the one that signs for an account.
func (s *server) apiKey(w http.ResponseWriter, r *http.Request) {
	if s.bundler == nil {
		s.apiError(w, http.StatusNotFound, "bundler not available")
		return
	}
	a, fits := readAddress(r.PathValue("address"))
	if a == "" || !fits {
		s.apiError(w, http.StatusBadRequest, "invalid address")
		return
	}
	var body struct {
		PublicKey string `json:"publicKey"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxKeyBody)).Decode(&body); err != nil {
		s.apiError(w, http.StatusBadRequest, "expected a JSON object with publicKey")
		return
	}
	key, wrong := readKey(body.PublicKey)
	if wrong != "" {
		s.apiError(w, http.StatusBadRequest, fmt.Sprintf("publicKey must be %s bytes in hex", num(account.PublicKeySize)))
		return
	}
	k, err := s.compareKey(r.Context(), clientOf(r), a, key)
	if err != nil {
		s.busy(w, err)
		return
	}
	s.json(w, http.StatusOK, k)
}
