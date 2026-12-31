package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Huginn-Tech/opermit/internal/bundle"
	"github.com/Huginn-Tech/opermit/internal/store"
)

const refusedAnswer = `"result":{"outcome":"rejected","step":"validation","code":-32507,"reason":"AA24 signature error","field":"verificationGasLimit",
	"changes":[{"field":"verificationGasLimit","value":"0x1645eb"}],"block":194959,"userOpHash":"0x2f8bef24d3e5338ba95e7ab7d62e8f9b2c02de0fdc5d8ce4e2e5fcbfb3bb8d11",
	"scheme":"ML-DSA-44","verifier":"0xdc1ccdcebaff06356563a85489f329dda01be18c",
	"gas":{"accountValidation":604200,"preVerification":92842},
	"validationCalls":[{"to":"0xdc1ccdcebaff06356563a85489f329dda01be18c","selector":"0x5ade6633","count":1,"gas":590000}],
	"stopped":{"to":"0xdc1ccdcebaff06356563a85489f329dda01be18c","selector":"0x5ade6633","error":"out of gas"},
	"payer":"0x492263885c6134b307bb8469948e6cdcc5ac3e19","prefund":"3600000000000000"}`

// simulateServer has the operation of the templates in its index.
func simulateServer(t *testing.T, answer string) (http.Handler, *received) {
	s, got := newServer(t, func(string) string { return answer })
	op, _ := json.Marshal(map[string]string{
		"sender": "0x492263885c6134b307bb8469948e6cdcc5ac3e19", "nonce": "0x5", "callData": "0x", "callGasLimit": "0x10000",
		"verificationGasLimit": "0x180000", "preVerificationGas": "0x20000", "maxFeePerGas": "0x3b9aca00", "maxPriorityFeePerGas": "0x3b9aca00",
		"signature": "0x" + strings.Repeat("a0", 2420),
	})
	s.rpcDB = &memoryDB{indexed: []store.Op{
		{Hash: sampled, EntryPoint: bundle.EntryPoint, Block: 194960, UserOp: op}, {Hash: sampledGas, EntryPoint: bundle.EntryPoint, Block: 200610, UserOp: op},
	}}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 200000}, nil })
	return s.handler(), got
}

// The database returns the fields of an operation in an order of its own.
// One of v0.6 has other fields and stays.
func TestInOrder(t *testing.T) {
	for _, c := range [][2]string{
		{`{"nonce":"0x1","sender":"0xaa","signature":"0x","callData":"0x12","factory":"0xbb"}`, `{"sender":"0xaa","nonce":"0x1","factory":"0xbb","callData":"0x12","signature":"0x"}`},
		{`{"nonce":"0x1","sender":"0xaa","initCode":"0x"}`, `{"nonce":"0x1","sender":"0xaa","initCode":"0x"}`},
		{"null", "null"},
	} {
		if got, err := json.Marshal(inOrder(json.RawMessage(c[0]))); err != nil || string(got) != c[1] {
			t.Errorf("%s, %v", got, err)
		}
	}
}

func visit(h http.Handler, path string) string {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Body.String()
}

func submit(h http.Handler, form url.Values) string {
	r := httptest.NewRequest(http.MethodPost, "/simulate", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Body.String()
}

func has(t *testing.T, page string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("no %q in the page", w)
		}
	}
}

func TestSimulatePage(t *testing.T) {
	h, got := simulateServer(t, refusedAnswer)
	page := visit(h, "/simulate?t=gas")
	has(t, page, `<a href="/simulate?t=gas" aria-current="true">Low gas limit</a>`, `data-line="6"`, "&#34;verificationGasLimit&#34;: &#34;0x927c0&#34;",
		"</svg>Rejected</span>", "AA24 signature error", "The verifier ran out of gas and the account treated that as a wrong signature.", "MLDSA44<wbr>Verifier", "ML-DSA-44",
		`<span class="mono">validateUserOp</span>`, `<span class="bad">out of gas</span>`, "1,459,691", `value="verificationGasLimit 0x1645eb"`, "Not reached",
		`<option value="200609" selected>Block 200,609`, "2,420</span></span>")
	if strings.Contains(page, "style=") {
		t.Error("an inline style, which the policy refuses")
	}
	// The signatures of a template hold when its changes give the operation back.
	const again = "The changed operation needs a new signature."
	restored, _ := simulateServer(t, strings.Replace(refusedAnswer, "0x1645eb", "0x180000", 1))
	if !strings.Contains(page, again) || strings.Contains(visit(restored, "/simulate?t=gas"), again) {
		t.Error("asks for a signature at the wrong time")
	}
	calls := got.all()
	if len(calls) != 1 || !strings.HasSuffix(calls[0], `"0x30fa1"]`) || !strings.Contains(calls[0], "opermit_simulateUserOperation") {
		t.Fatalf("the bundler got %d calls", len(calls))
	}
	// Everybody gets the same answer to a template, and to an operation.
	for range 30 {
		visit(h, "/simulate?t=gas")
		visit(h, "/simulate")
		visit(h, "/simulate?h="+sampled)
	}
	if n := len(got.all()); n != 3 {
		t.Errorf("the bundler got %d calls", n)
	}
	has(t, visit(h, "/simulate?h=0x"+strings.Repeat("1", 64)), "No v0.7 operation with this hash", "Valid")

	// The call itself succeeds when the postOp of its paymaster reverts.
	h, _ = simulateServer(t, `"result":{"outcome":"reverts","step":"execution","reason":"custom error 0xad7954bc"}`)
	has(t, visit(h, "/simulate?h="+sampled), "</svg>Reverts</span>", "<p>The paymaster&#39;s postOp reverted. The operation would be included and charged, but its call would have no effect.</p>")
	for _, reason := range []string{"out of gas", "execution reverted", "Not yours"} {
		h, _ = simulateServer(t, `"result":{"outcome":"reverts","step":"execution","reason":"`+reason+`"}`)
		has(t, visit(h, "/simulate?h="+sampled), "<p>The operation would be included")
	}

	for reason, meaning := range map[string]string{
		"AA10 sender already constructed": "already exists. Leave out factory and factoryData.", "AA22 expires too soon": "<p>The signature expires in less than a minute.",
		"AA22 expired or not due": "The signature has expired or is not valid yet.", "AA32 paymaster expires too soon": "<p>The paymaster&#39;s data expires in less than a minute.",
	} {
		h, _ = simulateServer(t, `"result":{"outcome":"rejected","step":"validation","reason":"`+reason+`"}`)
		has(t, visit(h, "/simulate?h="+sampled), meaning)
	}

	// Without a signature no value is proposed for these fields.
	for _, field := range []string{"verificationGasLimit", "preVerificationGas"} {
		h, _ = simulateServer(t, `"result":{"outcome":"rejected","step":"fields","reason":"missing field `+field+`","field":"`+field+`"}`)
		has(t, submit(h, url.Values{"op": {`{"sender":"0x12"}`}}), "<p>This value depends on the signature.")
		if strings.Contains(submit(h, url.Values{"op": {`{"sender":"0x12","signature":"0xab"}`}}), "depends on the signature") {
			t.Error("asks for a signature that is there")
		}
	}

	// preVerificationGas is charged as it is given. One that is too low stands beside the least.
	const least = `"changes":[],"gas":{"accountValidation":604200,"preVerification":92842}}`
	h, _ = simulateServer(t, `"result":{"outcome":"accepted",`+least)
	has(t, visit(h, "/simulate?h="+sampled), "<span data-tip=\"Charged in full\nSmallest accepted value at the minimum fees: 92,842\">Pre-verification</span>", `<td class="e">131,072</td>`)
	h, _ = simulateServer(t, `"result":{"outcome":"rejected","step":"validation",`+least)
	has(t, visit(h, "/simulate?h="+sampled), `<td class="e">92,842</td>`, `<span>131,072</span>`)

	h, _ = simulateServer(t, `"result":{"outcome":"accepted","scheme":"ML-DSA-44","verifier":"0xdc1ccdcebaff06356563a85489f329dda01be18c",
		"validationCalls":[{"to":"0x0000000000000000000000000000000000000001","name":"ecrecover"}]}`)
	has(t, visit(h, "/simulate?h="+sampled), `>ML-DSA-44</a> <span class="also">+ ECDSA</span></span>`)
}

// One limit is for the creation and the validation of a new account. A change
// ends the approval of a SponsorPaymaster, others may not have one.
func TestSimulateNewAccount(t *testing.T) {
	const sponsored = "a new paymaster signature from <span class=\"mono\">pm_getPaymasterData</span>, then a new account signature."
	h, _ := simulateServer(t, `"result":{"outcome":"rejected","step":"validation","reason":"AA26 over verificationGasLimit","field":"verificationGasLimit",
		"changes":[{"field":"verificationGasLimit","value":"0x30d40"}],"block":194959,"gas":{"accountCreation":153322,"accountValidation":5476,"preVerification":50000}}`)
	for paymaster, want := range map[string]bool{"0xFB18d10d985d634d2a539144eab7348ed030843e": true, "0x492263885c6134b307bb8469948e6cdcc5ac3e19": false} {
		page := submit(h, url.Values{"op": {`{"sender":"0x12","verificationGasLimit":"0x274e8","paymaster":"` + paymaster + `","paymasterData":"0x12","signature":"0xab"}`}})
		has(t, page, "Account creation", "5,476", "161,000</span>", "<b>200,000</b>")
		if strings.Contains(page, `>3.4%<`) || strings.Contains(page, sponsored) != want || strings.Contains(page, "operation needs a new signature.") == want {
			t.Error("wrong limit of the validation, or wrong words for the change, with paymaster", paymaster)
		}
	}
}

func TestSimulateForm(t *testing.T) {
	h, got := simulateServer(t, refusedAnswer)
	op := "{\r\n  \"sender\": \"0x492263885c6134b307bb8469948e6cdcc5ac3e19\",\r\n  \"verificationGasLimit\" : \"0x1\",\r\n  \"signature\": \"0xab\"\r\n}"
	page := submit(h, url.Values{"op": {op}, "block": {"latest"}, "at": {"77"}, "use": {"verificationGasLimit 0x1645eb callGasLimit 0x36d3 nonce <b>"}})
	has(t, page, "&#34;verificationGasLimit&#34;: &#34;0x1645eb&#34;", "&#34;callGasLimit&#34;: &#34;0x36d3&#34;,\n  &#34;sender&#34;", `<option value="77">Block 77</option>`, `data-line="4"`)
	if calls := got.all(); len(calls) != 1 || !strings.HasSuffix(calls[0], `"latest"]`) || !strings.Contains(calls[0], `"0x36d3"`) {
		t.Errorf("the bundler got %q", calls)
	}

	for text, want := range map[string]string{
		"":                                   "No operation",
		"{\r\n\"sender\": \"0x\",\r\nnonce}": "Not valid JSON, line 3",
		`[1]`:                                "No operation in this JSON",
		"null":                               "No operation in this JSON",
		`{"sender":"0x",` + "\r\n" + `"nonce":5}`: "nonce is not a string, line 2",
		`{"initCode":"0x"}`:                       "initCode is not a field of the v0.7 RPC format, line 1",
		`{"params":[{"sender":"0x"},"0x01"]}`:     "EntryPoint v0.7 only",
		strings.Repeat(" ", 1+64<<10) + "{}":      "More than 64 KB",
		strings.Repeat("\"", 256<<10):             "More than 64 KB",
		"</textarea><script>x":                    "Not valid JSON, line 1",
	} {
		page := submit(h, url.Values{"op": {text}, "block": {"latest"}})
		has(t, page, `id="problem">`+want+`</p>`)
		if strings.Contains(page, "<script>x") {
			t.Error("the text is not escaped")
		}
	}
	if n := len(got.all()); n != 1 {
		t.Errorf("the bundler got %d calls", n)
	}

	h, _ = simulateServer(t, `"error":{"code":-32602,"message":"invalid field nonce","data":{"field":"nonce"}}`)
	has(t, submit(h, url.Values{"op": {"[{\n\"sender\":\"0x\",\n\"nonce\":\"5\"}, \"" + entryPoint + "\"]"}}), "Invalid field nonce, line 3", "No result yet")
	h, _ = simulateServer(t, `"error":{"code":-32000,"message":""}`)
	has(t, visit(h, "/simulate"), "No reason given")
	h, _ = simulateServer(t, `"unknown":1`)
	has(t, visit(h, "/simulate"), "No response. Try again shortly.")
}

// A form is worked on before its client's budget is asked.
func TestChangeIsBounded(t *testing.T) {
	text := "{" + strings.Repeat(`"nonce":null,`, 4500) + "}"
	values := strings.Fields(strings.Repeat("nonce 0x"+strings.Repeat("1", 64)+" ", 1000))
	started := time.Now()
	got := change(text, values)
	if took := time.Since(started); took > time.Second || len(got) > len(text)+70*len(opFields) {
		t.Errorf("%d bytes became %d in %s", len(text), len(got), took)
	}
	if got := change(`{"nonce":null}`, []string{"nonce", "0x5"}); got != `{"nonce": "0x5"}` {
		t.Error(got)
	}
}

func TestSimulateNeedsBundler(t *testing.T) {
	s := &server{rpcDB: &memoryDB{}}
	cached(context.Background(), &s.cache, "status", func(context.Context) (store.Status, error) { return store.Status{Head: 1}, nil })
	has(t, visit(s.handler(), "/simulate"), "No page at this address")
}

// The simulation is copied on its block, where the nonce is free. Sending is
// offered for what would be taken now.
func TestSimulateCurl(t *testing.T) {
	a := simulated{Op: opPage{Fields: map[string]string{"sender": "0x'; rm x"}}}
	a.Block = 194959
	for command, method := range map[string]string{a.SendCurl("https://example.org"): "eth_sendUserOperation", a.SimulateCurl("https://example.org"): "opermit_simulateUserOperation"} {
		if strings.Count(command, "'") != 4 || !strings.Contains(command, method) || strings.Contains(command, `"0x2f98f"`) != (method == "opermit_simulateUserOperation") {
			t.Error(command)
		}
	}
	h, _ := simulateServer(t, `"result":{"outcome":"accepted","changes":[],"block":194959,"blockTime":1797512925,"prefund":"1"}`)
	past, now := visit(h, "/simulate"), submit(h, url.Values{"op": {`{"sender":"0x12"}`}, "block": {"latest"}, "at": {"194959"}, "time": {"1797512925"}})
	for _, page := range []string{past, now} {
		has(t, page, "Simulate curl", "opermit_simulateUserOperation", "17 Dec 2026, 13:08:45 UTC", "Block 194,959, 17 Dec</option>")
	}
	if strings.Contains(past, "Send curl") || !strings.Contains(now, "Send curl") {
		t.Error("Send curl belongs to an operation that the latest block accepts")
	}
}
