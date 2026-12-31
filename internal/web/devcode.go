package web

import (
	"html/template"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/Huginn-Tech/opermit/account"
	"github.com/Huginn-Tech/opermit/internal/aa"
	"github.com/Huginn-Tech/opermit/internal/eth"
)

// The code of the first operation, as the page shows and copies it. Half a page
// holds 74 characters at its narrowest, 901 px; the few longer lines scroll there.
// Names in braces are filled in from the page.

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
    tee -a /dev/stderr | sed -n 's/.*"result":{\(.*\)}}/,\1/p'
}`

const curlGas = `SIG="{signature}"
STUB=$(rpc pm_getPaymasterStubData "{$OP},$EP,\"{chainHex}\",{}")
OP="$OP$(rpc eth_estimateUserOperationGas \
  "{$OP$STUB,\"signature\":\"$SIG\"},$EP")"`

// The approval repeats the gas limits of the paymaster, which OP has already.
const curlApproval = `OP="$OP$(rpc pm_getPaymasterData "{$OP},$EP,\"{chainHex}\",{}" |
  sed 's/,"paymaster[PV][^,]*//g')"`

const curlHash = `HASH=$(rpc opermit_simulateUserOperation \
  "{$OP,\"signature\":\"$SIG\"},$EP" |
  sed -n 's/.*"userOpHash":"\([^"]*\).*/\1/p'); echo "$HASH"`

// curlSign is for a key file, and for any other key the line to fill in.
const curlSign = `cat > sign.mjs <<'END'
import { readFileSync } from 'node:fs'
import * as opermit from './mldsa44.mjs'
const file = opermit.readKeyFile(readFileSync('key.json', 'utf8'))
const seed = Buffer.from(file.mldsaSeed, 'hex')
console.log(opermit.sign(seed, process.argv[2]))
END
SIG=$(node sign.mjs "$HASH")`

const curlSend = `rpc eth_sendUserOperation "{$OP,\"signature\":\"$SIG\"},$EP"`

const curlReceipt = `rpc eth_getUserOperationReceipt "\"$HASH\"" >/dev/null`

const goCommand = `go install github.com/Huginn-Tech/opermit/cmd/opermit-account@latest
opermit-account new key.json
opermit-account send --wait key.json`

const goInstall = `go mod init first
go get github.com/Huginn-Tech/opermit/account@latest`

const goProgram = `package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/Huginn-Tech/opermit/account"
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
	fmt.Println("{site}/op/" + op.Hash)
	receipt := must(client.Wait(ctx, op))
	fmt.Println(receipt.Success)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}`

const typescriptInstall = `curl -O {site}/sdk/mldsa44.mjs
curl -O {site}/sdk/mldsa44.d.mts
npm install viem@2.58.15 @noble/post-quantum@0.8.1 @noble/hashes@2.5.1`

// Notes of the install steps. curl is another command in Windows PowerShell.
const (
	powershell   = "<br>In Windows PowerShell write <code>curl.exe</code> for <code>curl</code>."
	nodePackages = "Node.js 20.19 or later" + powershell
)

// typescriptKey is only for a new account: another key does not sign for one
// that exists.
const typescriptKey = `if (!existsSync('key.json')) { // the only copy of the key
  const made = opermit.keyFile({ key: opermit.generate() })
  writeFileSync('key.json', JSON.stringify(made), { mode: 0o600 })
}
`

const typescriptProgram = `import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { createClient, http } from 'viem'
import { createBundlerClient } from 'viem/account-abstraction'
import * as opermit from './mldsa44.mjs'

` + typescriptKey + `const file = opermit.readKeyFile(readFileSync('key.json', 'utf8'))

const client = createClient({ chain: opermit.qms, transport: http() })
const account = await opermit.toAccount(client, file)`

// bundlerClient ends a program that has made its client and its account.
func bundlerClient(fees, operation string) string {
	return `
const bundler = createBundlerClient({
  account, client,
  transport: http('{endpoint}'),
  paymaster: true, // without this line and the next, the account pays
  userOperation: { estimateFeesPerGas: ` + fees + ` },
})
const hash = await bundler.sendUserOperation({ ` + operation + ` })
  .catch(e => { console.error(e.details || e, e.url ?? ''); process.exit(1) })
console.log('{site}/op/' + hash)
const { success } = await bundler.waitForUserOperationReceipt({ hash })
console.log(success)`
}

const ownInstall = `curl -O {site}/sdk/fees.mjs
curl -O {site}/sdk/fees.d.mts
npm install viem@2.58.15`

// An account of SimpleAccountFactory: a new one, or the one that was checked.
const (
	simpleNew = `import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { toSimpleSmartAccount } from 'permissionless/accounts'
import { createClient, http } from 'viem'
import { createBundlerClient } from 'viem/account-abstraction'
import { generatePrivateKey, privateKeyToAccount } from 'viem/accounts'
import { qms, sponsoredFees } from './fees.mjs'

if (!existsSync('owner.key')) // the only copy of the key
  writeFileSync('owner.key', generatePrivateKey(), { mode: 0o600 })
const owner = privateKeyToAccount(readFileSync('owner.key', 'utf8').trim())

const client = createClient({ chain: qms, transport: http() })
const account = await toSimpleSmartAccount({ client, owner })`

	simpleChecked = `import { readFileSync } from 'node:fs'
import { toSimpleSmartAccount } from 'permissionless/accounts'
import { createClient, http } from 'viem'
import { createBundlerClient } from 'viem/account-abstraction'
import { privateKeyToAccount } from 'viem/accounts'
import { qms, sponsoredFees } from './fees.mjs'

const address = '{account}'
const owner = privateKeyToAccount(readFileSync('owner.key', 'utf8').trim())

const client = createClient({ chain: qms, transport: http() })
const account = await toSimpleSmartAccount({ client, owner, address })`
)

const ownSign = `// Your signer. It gets a hash in hex and returns the signature in hex.
export async function sign(hash) {
  throw new Error('No signature yet for ' + hash)
}

// To estimate gas with: {form}.
export const stub =
  '{stub}'`

const ownProgram = `import {{imports}} from 'viem'
import {
  createBundlerClient, entryPoint07Abi, entryPoint07Address,
  getUserOperationHash, toSmartAccount,
} from 'viem/account-abstraction'
import { qms, sponsoredFees } from './fees.mjs'
import { sign, stub } from './sign.mjs'

const address = '{account}'
const client = createClient({ chain: qms, transport: http() })
const account = await toSmartAccount({
  client,
  entryPoint: {
    abi: entryPoint07Abi, address: entryPoint07Address, version: '0.7',
  },
  getAddress: async () => address,
  getStubSignature: async () => stub,
  signUserOperation: async op => sign(getUserOperationHash({
    chainId: qms.id,
    entryPointAddress: entryPoint07Address,
    entryPointVersion: '0.7',
    userOperation: { ...op, sender: address },
  })),
})
const nonce = await account.getNonce({ key: {key} }){leaf}
const callData = {call}`

// ownCall is a call that does nothing, as the account's own function takes it,
// and what it needs from viem.
type ownCall struct{ Imports, Code string }

// ownCalls are by selector. Any account takes an operation without a call.
var ownCalls = map[string]ownCall{
	"": {" createClient, http ", "'0x'"},
	"0xb61d27f6": {" createClient, encodeFunctionData, http, parseAbi ", `encodeFunctionData({
  abi: parseAbi(['function execute(address, uint256, bytes)']),
  args: [address, 0n, '0x'],
})`},
	"0xe9ae5c53": {"\n  createClient, encodeFunctionData, encodePacked, http, parseAbi, zeroHash,\n", `encodeFunctionData({ // ERC-7579
  abi: parseAbi(['function execute(bytes32, bytes)']),
  args: [zeroHash, encodePacked(
    ['address', 'uint256', 'bytes'], [address, 0n, '0x'])],
})`},
}

// language is one way to the first operation.
type language struct {
	Class, Name string
	Steps       []step
	Open        bool
}

type step struct {
	Name string
	Note template.HTML
	Code string
}

// prints is what a command writes: an operation as that program sends it. A new
// ML-DSA-44 account calls itself, and the paymaster pays.
var prints = map[string]string{
	"node first.mjs": "0x96dd3e0e1eb4385de99ac3c30e82171bf5b965b84a9967d55d4cc550b827ee3d",
	"go run .":       "0x6974313b5acaa3db862c349bb592aff1bb1d56d63ec84188b287e2386992b67a",
}

// Prints is the operation in the output of a command, or empty: its address,
// and whether it succeeded.
func (x step) Prints() string { return prints[x.Code] }

func (p developersPage) Site() string { return strings.TrimSuffix(p.Endpoint, "/rpc") }

// Languages leaves out curl without an account to show it with or a sponsor.
func (p developersPage) Languages() []language {
	fill := []string{
		"{endpoint}", p.Endpoint, "{entryPoint}", entryPoint, "{node}", nodeRPC,
		"{chain}", strconv.Itoa(chainID), "{chainHex}", quantity(chainID), "{site}", p.Site(),
	}
	typescript := typescriptProgram + bundlerClient("opermit.sponsoredFees", "calls: [{ to: account.address }]")
	all := []language{
		{"typescript", "TypeScript", []step{
			{"Install", nodePackages, typescriptInstall},
			{"Program", `<code>first.mjs</code><br>Sends a call from an ML-DSA-44 account. The first call creates the account, and the paymaster pays the gas.<br>With the key file of the <a class="lk" href="/try">Live demo</a> as <code>key.json</code>, or a new one. If a wallet holds a second key, see the <a class="lk" href="` + source + `#javascript">README</a>.`, typescript},
			{"Run", "", "node first.mjs"},
		}, false},
		{"go", "Go", []step{
			{"Command", "Go 1.27 or later<br>Creates a key, then the account with its first call. The paymaster pays the gas.", goCommand},
			{"Package", "", goInstall},
			{"Program", "<code>main.go</code><br>With the key file of the command, or a new one.", goProgram},
			{"Run", "", "go run ."},
		}, false},
	}
	if a := p.Starter; a != nil && p.Bundler != nil && p.Bundler.Sponsorship != nil {
		highest, tip := feesHex(p.Bundler.Sponsorship.Fees)
		signature := "0x..." // no form is known
		if a.Signature != "" {
			signature = shellBytes(a.Signature)
		}
		fill = append(fill, "{sender}", a.Sender, "{nonce}", a.Nonce, "{signature}", signature, "{highest}", highest, "{tip}", tip)
		sign := step{"Signature", "Yours, over the 32-byte hash.", "SIG=0x..."}
		switch {
		case p.Fills() && p.Check.Factory == aa.SimpleFactory:
			sign.Note = "The owner's, over the hash as an Ethereum message."
		case a.Signature == eth.Hex(account.Placeholder):
			sign = step{"Signature", "For <code>key.json</code>, after the Install step of TypeScript. The owner of a SimpleAccount signs the hash as an Ethereum message.", curlSign}
		}
		from := template.HTML(`Your account as sender and an unused nonce key. The <a class="lk" href="#account">account check</a> fills in both for yours.`)
		switch {
		case p.Fills():
			from = "For " + address(p.Check.Address, "account") + ", with an unused nonce."
		case sign.Code == curlSign:
			from += " An account of <code>key.json</code> is created by <code>opermit-account</code> or the TypeScript program."
		}
		all = append(all, language{"curl", "curl", []step{
			{"Operation", "sh or bash<br>" + from, curlStart},
			{"Gas", "With the paymaster's stub and a <a class=\"lk\" href=\"#schemes\">placeholder signature</a>.", curlGas},
			{"Paymaster signature", "For exactly these fields. Any change needs a new one.", curlApproval},
			{"Hash", "The outcome is <code>rejected</code> until the operation is signed.", curlHash},
			sign,
			{"Send", "", curlSend},
			{"Receipt", "<code>null</code> until the operation is in a block.", curlReceipt},
		}, false})
	}
	own := language{"own", "Your account", p.own(typescript), p.Fills() || p.Check != nil && p.Check.State != nil && p.Check.State.Code == 0}
	all[0].Open = !own.Open
	all = append(all, own)
	filled := strings.NewReplacer(fill...)
	for _, l := range all {
		for i := range l.Steps {
			l.Steps[i].Code = filled.Replace(l.Steps[i].Code)
		}
	}
	return all
}

// own are the steps for the account that was checked. Without one they are for
// a new SimpleAccount.
func (p developersPage) own(opermit string) []step {
	c := p.Check
	install := step{"Install", "Node.js" + powershell, ownInstall}
	run := step{"Run", "", "node own.mjs"}
	calls := bundlerClient("sponsoredFees", "calls: [{ to: account.address }]")
	switch {
	case !p.Fills():
		install.Code += " permissionless@0.5.2"
		note := template.HTML("<code>own.mjs</code><br>For a new SimpleAccount, with the gas paid by the paymaster.")
		if c == nil {
			note += ` After an <a class="lk" href="#account">account check</a> it is for the checked account.`
		}
		return []step{install, {"Program", note, simpleNew + calls}, run}
	case c.Contract.Key != "" && c.Contract.Size == len(account.PlaceholderFor(true)):
		return []step{{"Command", "Go 1.27 or later<br>This account signs with ML-DSA-44 and ECDSA. Its key file is <code>key.json</code>. If a wallet holds the ECDSA key, open the file in the <a class=\"lk\" href=\"/try\">Live demo</a>.", "go install github.com/Huginn-Tech/opermit/cmd/opermit-account@latest\nopermit-account send --wait key.json"}}
	case c.Contract.Key != "":
		install.Note, install.Code = nodePackages, typescriptInstall
		opermit = strings.NewReplacer("existsSync, readFileSync, writeFileSync", "readFileSync", typescriptKey, "").Replace(opermit)
		return []step{install, {"Program", "<code>own.mjs</code><br>With the key file of " + address(c.Address, "account") + " as <code>key.json</code>.", opermit}, run}
	}
	known := []string{"{account}", aa.Checksum(c.Address)}
	if c.Factory == aa.SimpleFactory {
		install.Code += " permissionless@0.5.2"
		program := strings.NewReplacer(known...).Replace(simpleChecked) + calls
		return []step{install, {"Program", "<code>own.mjs</code><br>With the owner's private key in <code>owner.key</code>, for " + address(c.Address, "account") + ".", program}, run}
	}
	last := c.last()
	call, ok := ownCalls[last.CallData[:min(10, len(last.CallData))]]
	if !ok {
		call = ownCalls[""]
	}
	does := template.HTML(", which calls itself.")
	if call == ownCalls[""] {
		does = ", without a call."
	}
	key, leaf := new(big.Int).Rsh(c.next(), 64), ""
	if slices.Contains(c.Schemes, aa.LMS) {
		leaf = " // the next leaf"
	}
	stub, form := c.Placeholder(), "the last signature of this account"
	switch {
	case stub == "":
		stub, form = "0x...", "a signature with the form and length of yours"
	case last.Signature == "":
		form = "a placeholder for ECDSA. Another scheme needs a\n// signature with its own form and length"
	}
	program := strings.NewReplacer(append(known, "{imports}", call.Imports, "{key}", key.String()+"n", "{leaf}", leaf, "{call}", call.Code)...).Replace(ownProgram)
	return []step{
		install,
		{"Signature", "<code>sign.mjs</code>", strings.NewReplacer("{form}", form, "{stub}", stub).Replace(ownSign)},
		{"Program", "<code>own.mjs</code><br>For " + address(c.Address, "account") + does, program + bundlerClient("sponsoredFees", "callData, nonce")},
		run,
	}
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
