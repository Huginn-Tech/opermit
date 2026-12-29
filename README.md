# Opermit

[![ci](https://github.com/Huginn-Tech/opermit/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Huginn-Tech/opermit/actions/workflows/ci.yml?query=branch%3Amain)
[![bundler tests](https://github.com/Huginn-Tech/opermit/actions/workflows/spec.yml/badge.svg?branch=main)](https://github.com/Huginn-Tech/opermit/actions/workflows/spec.yml?query=branch%3Amain)

ERC-4337 infrastructure for QMS Testnet: a bundler, gas sponsorship, an ML-DSA-44 smart account and a page for every user operation. QMS is an EVM chain with post-quantum finality.

[Website](https://opermit.huginn.tech) · [Live demo](https://opermit.huginn.tech/try) · [Developers](https://opermit.huginn.tech/developers) · [API](https://opermit.huginn.tech/api) · [Simulate](https://opermit.huginn.tech/simulate)

[![A user operation on Opermit](.github/operation.png)](https://opermit.huginn.tech/op/0x28993ba01ec0f21afdcdb8ed82550b5ff68a94e11d017ae742d475ff8ad4c587)

## Endpoints

| | QMS Testnet, chain ID 19480 |
|---|---|
| Bundler and paymaster | `https://opermit.huginn.tech/rpc` |
| REST API | `https://opermit.huginn.tech/api/v1` |
| EntryPoint v0.7 | [`0x0000000071727De22E5E9d8BAf0edAc6f37da032`](https://opermit.huginn.tech/address/0x0000000071727De22E5E9d8BAf0edAc6f37da032) |
| Account factory | [`0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC`](https://opermit.huginn.tech/address/0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC) |
| Paymaster contract | [`0xFb18D10d985d634D2A539144eAB7348Ed030843E`](https://opermit.huginn.tech/address/0xFb18D10d985d634D2A539144eAB7348Ed030843E) |

No API key is needed:

```
curl https://opermit.huginn.tech/rpc -H 'content-type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"eth_supportedEntryPoints","params":[]}'
```

```
{"id":1,"jsonrpc":"2.0","result":["0x0000000071727De22E5E9d8BAf0edAc6f37da032"]}
```

The [API reference](https://opermit.huginn.tech/api) describes every method and endpoint. Your own EntryPoint v0.7 account can use the bundler and the paymaster: the [Developers](https://opermit.huginn.tech/developers#account) page lists the requirements and checks the account against them.

## Features

- The bundler allows 12,000,000 gas for validation. Checking ML-DSA-44 in contract code takes [1.2M to 5.8M](https://opermit.huginn.tech/validation) on QMS, and public ERC-4337 mempool rules stop at 500,000.
- It [passes](https://github.com/Huginn-Tech/opermit/actions/workflows/spec.yml?query=branch%3Amain) 170 of the public [bundler tests](https://github.com/eth-infinitism/bundler-spec-tests/tree/releases/v0.7) for EntryPoint v0.7.
- The paymaster sponsors any EntryPoint v0.7 account through ERC-7677, within a daily budget. [This one](https://opermit.huginn.tech/op/0x8d58c338f837107ba839278183271bcf729f794b05717364beddf746e1f7586c) uses an LMS key.
- The smart account is controlled by an ML-DSA-44 key, alone or [together with an ECDSA key](https://opermit.huginn.tech/op/0x0859c4696700489d01d5d636b4fb48894218a58c5659d4ce5a3b0dfbb181cbf2). It also works [without this bundler and paymaster](https://opermit.huginn.tech/op/0xd1c9ecca7c5fa1abaa6c7cdf7f9a93d2520c0fe1dd4a962c2bf53dca45923f77).
- Its key can be [replaced](https://opermit.huginn.tech/op/0x3c8e1066919d65b33769402eb3dbbe8e47f2ef5bea19e6d62937c1099862a4d6) without changing the address. A recovery key can replace a lost one [after two days](https://opermit.huginn.tech/op/0xe0fed0a54d8056e447b6df66259612e7b176285152c51be1ee48d2ed1c54a173).
- The index covers the user operations of every EntryPoint on the chain, with their outcome, failure reason, fee payer, signature scheme and validation gas.

## First operation

### Go

Requires Go 1.27 or later:

```
go install github.com/Huginn-Tech/opermit/cmd/opermit-account@latest
opermit-account new key.json
opermit-account send --wait key.json
```

`new` generates a key, and the first `send` creates its account. Opermit's paymaster pays the gas while its daily budget lasts. `key.json` is the only copy of the key.

If something fails, `opermit-account doctor key.json` says what is missing. `opermit-account help` lists all commands.

A recovery key can replace a lost key. Create one and set it with `rotate`, which also replaces the account's key:

```
opermit-account new recovery.json
opermit-account rotate --recovery recovery.json key.json new.json
```

From then on use `new.json`; `key.json` no longer signs. Keep `recovery.json` somewhere else, with the account address that `rotate` prints.

If you lose the key, run this once to start the recovery and again after two days to finish it:

```
opermit-account recover 0xACCOUNT recovery.json recovered.json
```

During those two days `rotate` with the current key cancels the recovery.

### JavaScript

`sdk/mldsa44.mjs` implements the same account for [viem](https://viem.sh). The example creates a new one and sends its first call. It requires Node.js 20.19 or later:

```
git clone https://github.com/Huginn-Tech/opermit
cd opermit/sdk
npm ci
node example.mjs
```

To keep the key in an HSM or KMS, pass a signer: `{ publicKey, sign }` to `toAccount`, or a `crypto.Signer` to the Go package `account`. `sdk/openssl.mjs` is an example that signs with OpenSSL 3.5.

A wallet can hold the second key of a new account. Every operation then needs both signatures, and the wallet signs the 32-byte hash of the operation:

```js
const signMessage = ({ message }) => provider.request({ method: 'personal_sign', params: [message.raw, address] });
const key = { ...generate(), ecdsa: { address, signMessage } };
const file = keyFile({ key }); // the wallet is named in it, its key is not
const account = await toAccount(client, file, key);
```

## Self-hosting

You need an archive node with the `debug` namespace enabled. In a clone of this repository, run:

```
(umask 077; echo DB_PASSWORD=$(openssl rand -hex 24) > .env)
echo RPC_URL=http://your-node:8545 >> .env
docker compose up -d
```

Indexing starts at genesis. The site listens on `127.0.0.1:8610`. If the node runs on the same machine, or to add the bundler and the paymaster, see [docs/self-hosting.md](docs/self-hosting.md).

## Code

`opermit index` follows the chain and writes to PostgreSQL. `opermit serve` runs the site and the API with a read-only database login. Only `opermit bundle` holds keys and sends operations. Their code is in `internal/index`, `internal/web` and `internal/bundle`; `internal/aa` decodes operations.

`account` is the Go package, `sdk` the JavaScript module, and `contracts` holds the account, its factory and the paymaster. `npm run build` in `sdk` generates `internal/web/static/mldsa44.js`; the pages have no other build step.

## Test

The tests need Go 1.27, Foundry and Node 24. Tests that use the index also need PostgreSQL and are skipped unless `TEST_DATABASE_URL` is set:

```
docker run -d --rm -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD=test postgres:17
```

```
TEST_DATABASE_URL=postgres://postgres:test@localhost/postgres go test ./...
(cd contracts && forge test)
(cd sdk && npm ci && npm test)
```

## License

Copyright 2026 Huginn. Apache-2.0.

The typefaces Instrument Sans and Chivo Mono in `internal/web/static/fonts` are under the SIL Open Font License. `internal/web/static/mldsa44.js` bundles the MIT-licensed libraries named in it. The bytecode in `contracts/test/testdata` is under the MIT License in that directory.
