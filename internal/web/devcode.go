package web

import (
	"html/template"
	"strconv"
	"strings"
)

// The code of the first operation, as the page shows and copies it. A line has
// 74 characters at most: that is what half a page holds. Names in braces are
// filled in from the page.

// curl is one shell session, for plain sh. rpc prints each answer whole and
// returns its fields after a comma, to go into the operation as they are. An
// error leaves the operation as it was, so the step can be repeated.
const curlStart = `EP='"{entryPoint}"'
OP='"sender":"{sender}",
"nonce":"{nonce}","callData":"0x",
"maxFeePerGas":"{highest}","maxPriorityFeePerGas":"{tip}"'
rpc() {
  curl -s {endpoint} -H 'content-type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"'$1'","params":['"$2"']}' |
    tee /dev/stderr | sed -n 's/.*"result":{\(.*\)}}/,\1/p'
}`

const curlGas = `SIG={signature}
STUB=$(rpc pm_getPaymasterStubData "{$OP},$EP,\"{chainHex}\",{}")
OP="$OP$(rpc eth_estimateUserOperationGas \
  "{$OP$STUB,\"signature\":\"$SIG\"},$EP")"`

const curlApproval = `OP="$OP$(rpc pm_getPaymasterData "{$OP},$EP,\"{chainHex}\",{}")"`

const curlHash = `HASH=$(rpc cupel_simulateUserOperation \
  "{$OP,\"signature\":\"$SIG\"},$EP" |
  sed -n 's/.*"userOpHash":"\([^"]*\).*/\1/p'); echo "$HASH"`

const curlSend = `SIG=0x...
rpc eth_sendUserOperation "{$OP,\"signature\":\"$SIG\"},$EP"`

const curlReceipt = `rpc eth_getUserOperationReceipt "\"$HASH\"" >/dev/null`

const goCommand = `go install github.com/Huginn-Tech/cupel/cmd/cupel-account@latest
cupel-account new key.json
cupel-account send --wait key.json`

const goInstall = `go mod init first
go get github.com/Huginn-Tech/cupel/account@latest`

const goProgram = `package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/Huginn-Tech/cupel/account"
)

func main() {
	ctx := context.Background()
	a, err := account.Load("key.json")
	if errors.Is(err, os.ErrNotExist) {
		key := must(account.NewKey(false))
		a = must(account.New({chain}, account.Factory, key, [32]byte{}))
		err = a.Save("key.json") // the only copy of the key
	}
	must(a, err)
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

type step struct {
	Name string
	Note template.HTML
	Code string
}

// Languages leaves out curl without an account to show it with or a sponsor.
func (p developersPage) Languages() []language {
	fill := []string{
		"{endpoint}", p.Endpoint, "{entryPoint}", entryPoint, "{node}", nodeRPC,
		"{chain}", strconv.Itoa(chainID), "{chainHex}", quantity(chainID), "{site}", strings.TrimSuffix(p.Endpoint, "/rpc"),
	}
	all := []language{
		{"typescript", "TypeScript", []step{
			{"Install", "Node.js", typescriptInstall},
			{"Program", "<code>first.mjs</code><br>Creates a key, then the account with its first call.", typescriptProgram},
			{"Run", "", "node first.mjs"},
		}},
		{"go", "Go", []step{
			{"Command", "Go 1.27<br>Creates a key, then the account with its first call.", goCommand},
			{"Package", "", goInstall},
			{"Program", "<code>main.go</code><br>With the key file of the command, or a new one.", goProgram},
			{"Run", "", "go run ."},
		}},
	}
	if a := p.Starter; a != nil && p.Bundler != nil && p.Bundler.Sponsorship != nil {
		highest, tip := feesHex(p.Bundler.Sponsorship.Fees)
		fill = append(fill, "{sender}", a.Sender, "{nonce}", a.Nonce, "{signature}", shellBytes(a.Signature), "{highest}", highest, "{tip}", tip)
		all = append(all, language{"curl", "curl", []step{
			{"Operation", "Your account as sender and an unused nonce key. The first operation of an account has <code>factory</code> and <code>factoryData</code> too.", curlStart},
			{"Gas", "With the paymaster's stub and a <a class=\"lk\" href=\"#schemes\">placeholder signature</a>.", curlGas},
			{"Approval", "For these fields. A change needs a new one.", curlApproval},
			{"Hash", "The answer is a refusal until the operation is signed.", curlHash},
			{"Send", `SIG: your signature of the 32 bytes of the hash. <a class="lk" href="/api#eth_sendUserOperation">Example</a>`, curlSend},
			{"Receipt", "<code>null</code> until the operation is in a block.", curlReceipt},
		}})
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
			b.WriteString("$(printf '" + hex[at:at+2] + "%.0s' $(seq " + strconv.Itoa(n) + "))")
		} else {
			b.WriteString(hex[at : at+2*n])
		}
		at += 2 * n
	}
	return b.String()
}
