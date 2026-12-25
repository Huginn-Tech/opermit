// Package eth is a small JSON-RPC client with the types Opermit reads from a node.
package eth

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Client struct {
	URL  string
	HTTP *http.Client
}

func New(url string) *Client {
	return &Client{URL: url, HTTP: &http.Client{Timeout: 2 * time.Minute}}
}

type Request struct {
	Method string
	Params []any
}

// Error is an error object the node answered with.
type Error struct {
	Method  string          `json:"-"`
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"` // revert data, for a call that reverted
}

func (e *Error) Error() string { return "rpc " + e.Method + ": " + e.Message }

// maxReply bounds one reply, so that a block built to be huge cannot exhaust
// memory.
const maxReply = 32 << 20

// Batch sends the requests in one HTTP call and returns their results in order.
func (c *Client) Batch(ctx context.Context, reqs []Request) ([]json.RawMessage, error) {
	type call struct {
		JSONRPC string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Method  string `json:"method"`
		Params  []any  `json:"params"`
	}
	calls := make([]call, len(reqs))
	for i, r := range reqs {
		if r.Params == nil {
			r.Params = []any{}
		}
		calls[i] = call{"2.0", i, r.Method, r.Params}
	}
	body, err := json.Marshal(calls)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	var replies []struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *Error          `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxReply)).Decode(&replies); err != nil {
		return nil, fmt.Errorf("rpc: %w", err)
	}
	out := make([]json.RawMessage, len(reqs))
	for _, r := range replies {
		if r.ID < 0 || r.ID >= len(reqs) {
			continue
		}
		if r.Error != nil {
			r.Error.Method = reqs[r.ID].Method
			return nil, r.Error
		}
		out[r.ID] = r.Result
	}
	return out, nil
}

func (c *Client) Call(ctx context.Context, out any, method string, params ...any) error {
	res, err := c.Batch(ctx, []Request{{method, params}})
	if err != nil {
		return err
	}
	if len(res[0]) == 0 {
		return fmt.Errorf("rpc %s: empty reply", method)
	}
	return json.Unmarshal(res[0], out)
}

// Uint is a hex quantity such as "0x1b4".
type Uint uint64

func (u Uint) String() string { return "0x" + strconv.FormatUint(uint64(u), 16) }

func (u *Uint) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "null" {
		return nil
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 64)
	*u = Uint(v)
	return err
}

type Header struct {
	Number     Uint   `json:"number"`
	Hash       string `json:"hash"`
	ParentHash string `json:"parentHash"`
	Time       Uint   `json:"timestamp"`
}

// Block is a block fetched with full transactions.
type Block struct {
	Header
	Txs []Tx `json:"transactions"`
}

type Tx struct {
	Hash  string `json:"hash"`
	From  string `json:"from"`
	To    string `json:"to"`
	Input string `json:"input"`
}

type Receipt struct {
	BlockHash string `json:"blockHash"`
	Status    Uint   `json:"status"`
	GasUsed   Uint   `json:"gasUsed"`
	GasPrice  string `json:"effectiveGasPrice"`
	Logs      []Log  `json:"logs"`
}

type Log struct {
	Address string   `json:"address"`
	Topics  []string `json:"topics"`
	Data    string   `json:"data"`
}

// Call is one frame of a trace made with Tracer.
type Call struct {
	Type    string `json:"type"` // the opcode, such as CALL; empty for the top call
	From    string `json:"from"`
	To      string `json:"to"`
	Input   string `json:"input"`
	Output  string `json:"output"`
	Value   string `json:"value"` // set when the call carries value
	Error   string `json:"error"`
	GasUsed Uint   `json:"gasUsed"`
	Calls   []Call `json:"calls"`

	// Truncated is set on the top call when the trace left calls out, and Size
	// is there the bytes of all inputs and outputs before they were cut.
	Truncated bool   `json:"truncated"`
	Size      uint64 `json:"size"`
}

// Tracer is the configuration every trace is asked with. The node's own
// callTracer keeps the whole input of every call, so a transaction that repeats
// one large call makes the node hold gigabytes. This tracer has the same shape
// and keeps what Opermit reads: 10,000 calls no more than 50 deep and as many
// that the top call makes itself, so that what the first operations of a bundle
// do cannot hide the validation of a later one. It keeps the first 68 bytes of
// an input (all of it for the calls the top call makes, and up to the end of
// the message for those that ask a verifier), 4,096 bytes of an output, and one
// megabyte of inputs and outputs in all. The top call's own input is left out.
// The node stops a trace at the timeout, and cannot return one nested much
// deeper.
var Tracer = map[string]string{"tracer": tracer, "timeout": "2s"}

const tracer = `{
root: {calls: [], size: 0}, open: null, own: 0, inner: 0, left: 1 << 20,
message: {
	'0x5ade6633': 164, // verify(address,bytes,bytes)
	'0x2f0853a3': 1540, // verify(uint8,bytes,bytes,bytes) with a key of ML-DSA-44
	'0x2bf6eda8': 100 // verify(bytes32,bytes32,bytes32,bytes)
},
enter: function(f) {
	if (!this.open) this.open = [this.root];
	var up = this.open[this.open.length - 1], c = null;
	if (up && this.open.length <= 50 && (this.open.length > 1 ? this.inner++ : this.own++) < 10000) {
		var i = f.getInput();
		this.root.size += i.length;
		i = this.keep(i, this.open.length > 1 ? this.message[toHex(i.slice(0, 4))] || 68 : i.length);
		c = {type: f.getType(), from: toHex(f.getFrom()), to: toHex(f.getTo()), input: toHex(i), calls: []};
		var v = f.getValue();
		if (v && v.toString() !== '0') c.value = '0x' + v.toString(16);
		up.calls.push(c);
	} else if (up) this.root.truncated = true;
	this.open.push(c);
},
exit: function(r) {
	var c = this.open.pop();
	if (!c) return;
	c.gasUsed = '0x' + r.getGasUsed().toString(16);
	var o = r.getOutput();
	this.root.size += o.length;
	c.output = toHex(this.keep(o, 4096));
	if (r.getError()) c.error = r.getError();
},
keep: function(b, most) {
	if (b.length > most) b = b.slice(0, most);
	if (b.length <= 68) return b;
	if (b.length > this.left) return b.slice(0, 68);
	this.left -= b.length;
	return b;
},
fault: function() {},
result: function(ctx) {
	var r = this.root;
	r.from = toHex(ctx.from);
	r.to = toHex(ctx.to);
	r.gasUsed = '0x' + ctx.gasUsed.toString(16);
	r.output = toHex(ctx.output.length > 4096 ? ctx.output.slice(0, 4096) : ctx.output);
	if (ctx.error) r.error = ctx.error;
	return r;
}}`

func Bytes(s string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	return b
}

func Hex(b []byte) string { return "0x" + hex.EncodeToString(b) }
