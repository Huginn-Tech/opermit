#!/bin/bash
# Runs the public ERC-4337 bundler tests against a build of Opermit, on a chain of its own.
#   OPERMIT       the binary
#   DATABASE_URL  an empty PostgreSQL database
#   SUITE         github.com/eth-infinitism/bundler-spec-tests with its submodules, and in it EntryPoint.hex, the creation code of the EntryPoint v0.7
#   PYTHON        an interpreter with the packages of the suite
# reth, curl and jq are in the path. Arguments go to pytest.
set -euo pipefail
tmp=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null; wait; rm -rf "$tmp"' EXIT

node=http://127.0.0.1:8545
entrypoint=0x0000000071727De22E5E9d8BAf0edAc6f37da032

call() { # method, params on stdin; the parameters can be longer than an argument may be
	jq -c "{jsonrpc: \"2.0\", id: 1, method: \"$1\", params: .}" |
		curl -s --max-time 10 -H 'Content-Type: application/json' -d @- "${2:-$node}" | jq -er '.result // error("'"$1"': \(.error.message)")'
}
await() { # what, command
	for _ in $(seq 150); do eval "$2" >/dev/null 2>&1 && return; sleep 0.2; done
	echo "$1 did not start"; tail -n 20 "$tmp"/*.log; exit 1
}

# The client of the chain Opermit runs on. In dev mode it mines a block for every transaction.
reth node --dev --dev.finality-depth 1 --datadir "$tmp/chain" --ipcdisable --log.file.max-files 0 \
	--http --http.api eth,net,web3,debug >"$tmp/reth.log" 2>&1 &
await reth 'call eth_chainId <<<"[]"'

# The EntryPoint gets its canonical address from the deterministic deployer (Nick's method), and only with its canonical code.
dev=$(call eth_accounts <<<'[]' | jq -r '.[0]')
deployer=0x4e59b44847b379578588920ca78fbf26c0b4956c
salt=90d8084deab30c2a37c45e8d47f49f2f7965183cb6990a98943ef94940681de3
call eth_sendTransaction <<<"[{\"from\":\"$dev\",\"to\":\"0x3fab184622dc19b6109349b94811493bf2a45362\",\"value\":\"0x2386f26fc10000\"}]" >/dev/null
await funds 'call eth_getBalance <<<"[\"0x3fab184622dc19b6109349b94811493bf2a45362\",\"latest\"]" | grep -v "^0x0$"'
call eth_sendRawTransaction <<<'["0xf8a58085174876e800830186a08080b853604580600e600039806000f350fe7fffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffe03601600081602082378035828234f58015156039578182fd5b8082525050506014600cf31ba02222222222222222222222222222222222222222222222222222222222222222a02222222222222222222222222222222222222222222222222222222222222222"]' >/dev/null
await deployer "call eth_getCode <<<'[\"$deployer\",\"latest\"]' | grep 0x7f"
jq -Rc "[{from: \"$dev\", to: \"$deployer\", gas: \"0x989680\", input: (\"0x$salt\" + ltrimstr(\"0x\"))}]" "$SUITE/EntryPoint.hex" | call eth_sendTransaction >/dev/null
await EntryPoint "call eth_getCode <<<'[\"$entrypoint\",\"latest\"]' | grep 0x60"

# The suite deploys its contracts and pays its accounts from this one.
call eth_sendTransaction <<<"[{\"from\":\"$dev\",\"to\":\"0x90f8bf6a479f320ead074411a4b0e7944ea8c9c1\",\"value\":\"0x21e19e0c9bab2400000\"}]" >/dev/null

# The three processes as they run in production, but that the bundler starts with its debug methods.
export RPC_URL=$node LISTEN=127.0.0.1:8080 BUNDLER_URL=http://127.0.0.1:8611 BUNDLER_DEBUG_ADDR=127.0.0.1:3000
export BUNDLER_KEY=59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d # of reth's second dev account, known to everybody
"$OPERMIT" index >"$tmp/index.log" 2>&1 &
"$OPERMIT" serve >"$tmp/serve.log" 2>&1 &
"$OPERMIT" bundle >"$tmp/bundle.log" 2>&1 &
await Opermit 'call eth_chainId http://127.0.0.1:3000 <<<"[]"'

# Left out: Opermit bans by the bundles somebody made revert. It has no opsSeen and opsIncluded counters, which these two set and read.
left_out=(
	tests/single/reputation/test_erep.py::test_paymaster_on_account_failure
	tests/single/reputation/test_erep.py::test_staked_factory_on_account_failure
)
[ $# -gt 0 ] || set -- tests/single
# reth creates no contract for an account it holds the key of. The suite signs itself where eth_accounts is empty.
# It also counts on a transaction being mined when the call returns, which reth does a moment later.
start='
import sys, pytest
from web3.eth import Eth
send = Eth.send_transaction
def send_and_wait(eth, tx):
    hash = send(eth, tx)
    eth.wait_for_transaction_receipt(hash, poll_latency=0.02)
    return hash
Eth.accounts, Eth.send_transaction = property(lambda _: ()), send_and_wait
sys.exit(pytest.main(sys.argv[1:]))'
code=0
(cd "$SUITE" && "$PYTHON" -c "$start" -W ignore::DeprecationWarning -p no:cacheprovider --tb=short -rs -q --junitxml "$tmp/report.xml" \
	--url http://127.0.0.1:3000 --entry-point $entrypoint --ethereum-node $node "${left_out[@]/#/--deselect=}" "$@") || code=$?
[ $code = 0 ] || tail -n 40 "$tmp"/{bundle,serve,index}.log

"$PYTHON" - "$tmp/report.xml" "${left_out[@]}" >>"${GITHUB_STEP_SUMMARY:-/dev/stdout}" <<'PY'
import sys, xml.etree.ElementTree as xml
groups, failed, skipped = {}, [], {}
for case in xml.parse(sys.argv[1]).iter("testcase"):
    name = (case.get("classname") + "." + case.get("name").split("[")[0]).strip(".")
    row = groups.setdefault(name, [0, 0, 0])
    kinds = {c.tag for c in case}
    kind = 1 if kinds & {"failure", "error"} else 2 if "skipped" in kinds else 0
    row[kind] += 1
    if kind == 2:
        skipped[name.removeprefix("tests.single.")] = case.find("skipped").text.split("tests/single/")[-1].split("Skipped: ")[-1].strip("()'")
    if kind == 1:
        failed.append(case.get("name"))
total = [sum(r[i] for r in groups.values()) for i in range(3)]
print(f"::notice title=Bundler tests::{total[0]} passed, {total[1]} failed", file=sys.stderr) # the summary is for signed-in readers
print("## ERC-4337 bundler tests, EntryPoint v0.7\n")
print(f"{total[0]} passed, {total[1]} failed, {total[2]} skipped by the suite, {len(sys.argv) - 2} left out\n")
print("| Test | Passed | Failed | Skipped |\n|---|---|---|---|")
for name, row in groups.items():
    print(f"| {name.removeprefix('tests.single.')} | {row[0]} | {row[1]} | {row[2]} |")
if skipped:
    print("\nSkipped by the suite, with its reason:\n" + "\n".join(f"- `{t}`: {why}" for t, why in skipped.items()))
print("\nLeft out, for the reason in .github/spec.sh:\n" + "\n".join(f"- `{t}`" for t in sys.argv[2:]))
if failed:
    print("\nFailed:\n" + "\n".join(f"- `{t}`" for t in failed))
PY
exit $code
