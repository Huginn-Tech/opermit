// Package eth is a small JSON-RPC client with the types Cupel reads from a node.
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

// maxReply bounds one reply, so a transaction built to have a huge trace
// cannot exhaust memory.
const maxReply = 256 << 20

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

// Call is one frame of a callTracer trace.
type Call struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Input   string `json:"input"`
	Output  string `json:"output"`
	Error   string `json:"error"`
	GasUsed Uint   `json:"gasUsed"`
	Calls   []Call `json:"calls"`
}

func Bytes(s string) []byte {
	b, _ := hex.DecodeString(strings.TrimPrefix(s, "0x"))
	return b
}

func Hex(b []byte) string { return "0x" + hex.EncodeToString(b) }
