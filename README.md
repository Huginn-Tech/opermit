# Cupel

[![ci](https://github.com/Huginn-Tech/cupel/actions/workflows/ci.yml/badge.svg)](https://github.com/Huginn-Tech/cupel/actions/workflows/ci.yml)

ERC-4337 infrastructure for QMS, an EVM chain with post-quantum signatures. It runs for QMS Testnet, chain ID 19480, at [cupel.huginn.tech](https://cupel.huginn.tech). The [Live demo](https://cupel.huginn.tech/try) creates an ML-DSA-44 account in the browser and replaces its key; [Simulate](https://cupel.huginn.tech/simulate) shows what the bundler would do with an operation.

[![A user operation on Cupel](.github/operation.png)](https://cupel.huginn.tech/op/0x28993ba01ec0f21afdcdb8ed82550b5ff68a94e11d017ae742d475ff8ad4c587)

- **Index and pages**: every user operation of every EntryPoint, with its outcome, failure reason, fee payer, signature scheme and validation gas
- **API**: the same data as REST and through the read methods of the ERC-4337 RPC
- **Bundler**: accepts, simulates and sends operations for EntryPoint v0.7, with up to 12,000,000 gas for validation: an ML-DSA-44 check takes [about 1.2 million](https://cupel.huginn.tech/validation) in contract code
- **Account**: a smart account controlled by an ML-DSA-44 key, optionally with an ECDSA key so that both must sign, as for [this swap](https://cupel.huginn.tech/op/0x0859c4696700489d01d5d636b4fb48894218a58c5659d4ce5a3b0dfbb181cbf2). The key can be replaced and the address stays. With a Go package, a command and a JavaScript module. Any address can submit the account's operations to the EntryPoint: [this one](https://cupel.huginn.tech/op/0xd1c9ecca7c5fa1abaa6c7cdf7f9a93d2520c0fe1dd4a962c2bf53dca45923f77) came from an ordinary wallet, without Cupel's bundler or paymaster
- **Paymaster**: pays the gas of approved operations, through ERC-7677

| Contract | Address on QMS Testnet |
|---|---|
| Account factory | [`0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC`](https://cupel.huginn.tech/address/0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC) |
| Paymaster | [`0xFb18D10d985d634D2A539144eAB7348Ed030843E`](https://cupel.huginn.tech/address/0xFb18D10d985d634D2A539144eAB7348Ed030843E) |
| ML-DSA-44 verifier | [`0xDc1CcdcEbAff06356563a85489F329dda01bE18c`](https://cupel.huginn.tech/address/0xDc1CcdcEbAff06356563a85489F329dda01bE18c) |

## First operation

With Go 1.27:

```
go install github.com/Huginn-Tech/cupel/cmd/cupel-account@latest
cupel-account new key.json
cupel-account send --wait key.json
```

This makes a key and sends the first call of its account, which creates it. Cupel's paymaster pays the gas while its daily budget lasts. `key.json` is the only copy of the key.

`cupel-account doctor key.json` says what is missing when something does not work; with an address and an amount after it, whether that send would succeed. `rotate` replaces the key. `recover` replaces a lost one with a recovery key that was named before, by `new --recovery recovery.json key.json` or later by `rotate --recovery`; it takes effect after two days. Run the command without arguments for the full list.

In JavaScript, `sdk/mldsa44.mjs` makes the same account for [viem](https://viem.sh); `sdk/example.mjs` is a complete program. The key can stay in an HSM or a KMS: `toAccount` takes a signer `{ publicKey, sign }` and the Go package a `crypto.Signer`. `sdk/openssl.mjs` signs with OpenSSL.

Other accounts work as well: [Developers](https://cupel.huginn.tech/developers) has the requirements and checks an account against them.

## Run

The node must expose the `debug` namespace, which the public RPC does not offer, and keep the state of old blocks. For reth that is `--http.api=eth,net,web3,debug`, without `--full`.

```
echo DB_PASSWORD=$(openssl rand -hex 24) > .env
echo RPC_URL=http://your-node:8545 >> .env
docker compose up -d
```

For a node on the same machine leave the `RPC_URL` line out. It must listen on port 8545 of an address that containers reach, not only on `127.0.0.1`. The compose file of QMS publishes the port on `127.0.0.1` only.

The site listens on `127.0.0.1:8610`; `PORT` changes that. The index starts at genesis and follows the chain from there.

### Bundler

The bundler is a process of its own, off by default. Add to `.env`:

- `BUNDLER_KEY`: private key of the wallet that pays for the bundles, 32 bytes in hex. Use a dedicated key with a small balance.
- `BUNDLER_URL=http://bundler:8611`: where the site finds the bundler

```
docker compose --profile bundler up -d
```

Each operation is simulated when it arrives, its trace is checked against the validation rules of ERC-7562, and it is simulated again before it is sent. A bundle holds up to 10 operations of different senders. An operation may use 12,000,000 gas for validation and 28,672 bytes, and is dropped when no block includes it within 30 minutes.

170 of the public [ERC-4337 bundler tests](https://github.com/eth-infinitism/bundler-spec-tests/tree/releases/v0.7) for EntryPoint v0.7 pass on every commit: [results](https://github.com/Huginn-Tech/cupel/actions/workflows/spec.yml).

A client can make 60 sends or 24 estimates a minute. Clients are told apart by IP address. Behind a reverse proxy on the same host that is the last `X-Forwarded-For` entry, so the proxy must append the address it sees.

### Paymaster

To sponsor operations, deploy `contracts/src/SponsorPaymaster.sol`. Its constructor takes the EntryPoint, the signer and the owner, who alone can withdraw the deposit. Give it a deposit in the EntryPoint and add to `.env`:

- `SPONSOR_KEY`: private key of the paymaster's `signer`. It holds no funds.
- `SPONSOR_PAYMASTER`: address of the paymaster

Any account gets up to 30 sponsored operations a day, an IP address up to 100 with at most 20 new accounts. The total for all accounts is 0.04 QMS a day.

## API

[cupel.huginn.tech/api](https://cupel.huginn.tech/api) describes every endpoint with its parameters and an example response.

`POST /rpc`

- `eth_getUserOperationReceipt`, `eth_getUserOperationByHash`, `eth_supportedEntryPoints`, `eth_chainId`
- with the bundler: `eth_sendUserOperation`, `eth_estimateUserOperationGas`, `cupel_simulateUserOperation`, `pimlico_getUserOperationGasPrice`
- with a paymaster: `pm_getPaymasterStubData`, `pm_getPaymasterData`

`GET /api/v1/`

- `operations`, with filters, and `operations/{userOpHash}`
- `bundles/{transactionHash}`, `blocks`, `reasons`, `validation`, `status`
- `accounts`, `paymasters`, `bundlers`, `entrypoints`, `factories`
- `accounts/{address}`: what the bundler needs to know about an account; `POST accounts/{address}/key` compares a public key with the account's
- `bundler`: limits, fees and sponsorship

## Layout

`cupel index` follows the chain and writes to PostgreSQL. `cupel serve` answers visitors with a login that can only read, and passes sends on to `cupel bundle`, which alone holds the keys.

- `internal/aa` decodes `handleOps` calls, EntryPoint events, traces and revert data
- `internal/index` follows the chain and handles reorgs and testnet resets
- `internal/store` holds the PostgreSQL schema and queries
- `internal/bundle` estimates gas, keeps the pool and sends the bundles
- `internal/web` serves the pages, the REST API and the RPC
- `account` is the Go package of the ML-DSA-44 account, `cmd/cupel-account` its command
- `contracts` holds the account, its factory and the paymaster
- `sdk` is the JavaScript module of the account

The pages are HTML from the server; there is no build step for them. `internal/web/static/mldsa44.js` is made from `sdk` with `npm run build`.

## Test

The tests need Go 1.27, Foundry and Node 24, those of `internal/store` and `internal/index` and one of `internal/web` also PostgreSQL:

```
docker run -d -p 5432:5432 -e POSTGRES_PASSWORD=test postgres:17
```

```
TEST_DATABASE_URL=postgres://postgres:test@localhost/postgres go test ./...
(cd contracts && forge test)
(cd sdk && npm ci && npm test)
```

## License

Copyright 2026 Huginn. Apache-2.0.

The typefaces Instrument Sans and Chivo Mono in `internal/web/static/fonts` are under the SIL Open Font License. `internal/web/static/mldsa44.js` contains the MIT libraries it names, and `contracts/test/testdata` bytecode under the MIT licence beside it.
