package web

import (
	"strconv"
	"strings"
)

// The code of the first operation, as the page shows and copies it. A line has
// 74 characters at most: that is what half a page holds. Names in braces are
// filled in from the page.

const curlEstimate = `SIG={signature}
curl {endpoint} \
  -H 'content-type: application/json' -d '{
  "jsonrpc": "2.0", "id": 1, "method": "eth_estimateUserOperationGas",
  "params": [{
    "sender": "{sender}",
    "nonce": "{nonce}",
    "callData": "0x",
    "signature": "'$SIG'"
  }, "{entryPoint}"]
}'`

const curlSend = `OP=$(cat op.json)
curl {endpoint} \
  -H 'content-type: application/json' -d '{
  "jsonrpc": "2.0", "id": 1, "method": "eth_sendUserOperation",
  "params": ['"$OP"',
    "{entryPoint}"]
}'`

const curlReceipt = `curl {endpoint} \
  -H 'content-type: application/json' -d '{
  "jsonrpc": "2.0", "id": 1, "method": "eth_getUserOperationReceipt",
  "params": [
    "{receipt}"]
}'`

const goCommand = `go install github.com/Huginn-Tech/cupel/cmd/cupel-account@latest
cupel-account new key.json
cupel-account send --wait key.json`

const goProgram = `package main

import (
	"context"
	"fmt"
	"github.com/Huginn-Tech/cupel/account"
)

func main() {
	ctx := context.Background()
	key := must(account.NewKey(false))
	a := must(account.New({chain}, account.Factory, key, [32]byte{}))
	must(0, a.Save("key.json")) // the only copy of the key
	client := account.NewClient(
		"{node}", "{endpoint}")
	op := must(client.Prepare(ctx, a, account.Call{To: a.Address}))
	must(0, client.Send(ctx, op))
	receipt := must(client.Wait(ctx, op))
	fmt.Println(receipt.Success, "{site}/op/"+op.Hash)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}`

const typescriptInstall = `curl -O {site}/sdk/mldsa44.mjs
npm install viem@2.58.15 @noble/post-quantum@0.8.1 @noble/hashes@2.5.1`

const typescriptProgram = `import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { createClient, http } from 'viem'
import { createBundlerClient } from 'viem/account-abstraction'
import * as cupel from './mldsa44.mjs'

if (!existsSync('key.json')) { // the only copy of the key
  const made = cupel.keyFile({ key: cupel.generate() })
  writeFileSync('key.json', JSON.stringify(made), { mode: 0o600 })
}
const file = cupel.readKeyFile(readFileSync('key.json', 'utf8'))

const client = createClient({ chain: cupel.qms, transport: http() })
const account = await cupel.toAccount(client, file)
const bundler = createBundlerClient({
  account, client,
  transport: http('{endpoint}'),
  paymaster: true,
  userOperation: { estimateFeesPerGas: cupel.sponsoredFees },
})
const calls = [{ to: account.address }]
const hash = await bundler.sendUserOperation({ calls })
await bundler.waitForUserOperationReceipt({ hash })
console.log('{site}/op/' + hash)`

// language is one way to the first operation.
type language struct {
	Class, Name string
	Steps       []step
}

type step struct{ Name, Note, Code string }

// Languages leaves out a step without a record of the index to show it with.
func (p developersPage) Languages() []language {
	fill := []string{
		"{endpoint}", p.Endpoint, "{entryPoint}", entryPoint, "{receipt}", p.Receipt, "{node}", nodeRPC,
		"{chain}", strconv.Itoa(chainID), "{site}", strings.TrimSuffix(p.Endpoint, "/rpc"),
	}
	curl := []step{{"Send", "op.json: the operation with gas, fees and its signature", curlSend}}
	if a := p.Starter; a != nil {
		fill = append(fill, "{sender}", a.Sender, "{nonce}", a.Nonce, "{signature}", shellBytes(a.Signature))
		curl = append([]step{{"Estimate", "Placeholder signature, no key needed", curlEstimate}}, curl...)
	}
	if p.Receipt != "" {
		curl = append(curl, step{"Receipt", "null until the operation is in a block", curlReceipt})
	}
	all := []language{
		{"curl", "curl", curl},
		{"go", "Go", []step{
			{"Command", "Creates a key, then the account with its first call", goCommand},
			{"Program", "The same with the package", goProgram},
		}},
		{"typescript", "TypeScript", []step{
			{"Install", "The module of the account and its packages", typescriptInstall},
			{"Program", "viem", typescriptProgram},
			{"Other accounts", "Any viem account of a covered factory works the same way: pass it as account.", ""},
		}},
	}
	filled := strings.NewReplacer(fill...)
	for _, l := range all {
		for i := range l.Steps {
			l.Steps[i].Code = filled.Replace(l.Steps[i].Code)
		}
	}
	return all
}

// shellBytes writes long runs of one byte with printf.
func shellBytes(hex string) string {
	var b strings.Builder
	b.WriteString("0x")
	for at := 2; at < len(hex); {
		n := 1
		for at+2*n < len(hex) && hex[at+2*n:at+2*n+2] == hex[at:at+2] {
			n++
		}
		if n > 40 {
			b.WriteString("$(printf '" + hex[at:at+2] + "%.0s' {1.." + strconv.Itoa(n) + "})")
		} else {
			b.WriteString(hex[at : at+2*n])
		}
		at += 2 * n
	}
	return b.String()
}
