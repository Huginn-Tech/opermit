# Cupel

[![ci](https://github.com/Huginn-Tech/cupel/actions/workflows/ci.yml/badge.svg)](https://github.com/Huginn-Tech/cupel/actions/workflows/ci.yml)

ERC-4337 infrastructure for QMS, an EVM chain with post-quantum signatures. It runs for QMS Testnet, chain ID 19480, at [cupel.huginn.tech](https://cupel.huginn.tech).

- **Index and pages**: every user operation of every EntryPoint, with its outcome, failure reason, fee payer, signature scheme and validation gas
- **API**: the same data as REST and through the read methods of the ERC-4337 RPC
- **Bundler**: takes, simulates and sends operations for EntryPoint v0.7, with limits that fit post-quantum signatures
- **Account**: a smart account controlled by an ML-DSA-44 key, with a Go package, a command and a JavaScript module
- **Paymaster**: pays the gas of approved operations, through ERC-7677

## First operation

```
go install github.com/Huginn-Tech/cupel/cmd/cupel-account@latest
cupel-account new key.json
cupel-account send --wait key.json
```

This makes a key and sends the first call of its account, which creates it. Cupel's paymaster pays the gas while its daily budget lasts. `key.json` is the only copy of the key.

`cupel-account doctor key.json` says what is missing when something does not work. `rotate` replaces the key, and `recover` replaces a lost one with a recovery key, after a delay of two days. Run the command without arguments for the full list.

In JavaScript, `sdk/mldsa44.mjs` makes the same account for [viem](https://viem.sh); `sdk/example.mjs` is a complete program. Other accounts work as well: [Developers](https://cupel.huginn.tech/developers) has the requirements and checks an account against them.

## Run

The node must expose the `debug` namespace.

```
echo DB_PASSWORD=$(openssl rand -hex 24) > .env
RPC_URL=http://your-node:8545 docker compose up -d
```

The site listens on `127.0.0.1:8610`; `PORT` changes that. The index starts at genesis and follows the chain from there.

### Bundler

The bundler is a process of its own, off by default. Add to `.env`:

- `BUNDLER_KEY`: private key of the wallet that pays for the bundles, 32 bytes in hex. Use a key for this alone, with a small balance.
- `BUNDLER_URL=http://bundler:8611`: where the site finds the bundler

```
RPC_URL=http://your-node:8545 docker compose --profile bundler up -d
```

Each operation is simulated when it arrives, checked against the validation rules of ERC-7562, and simulated again before it is sent. A bundle holds up to 10 operations of different senders. An operation may use 12,000,000 gas for validation and 28,672 bytes, and is dropped when no block includes it within 30 minutes.

The public [ERC-4337 bundler tests](https://github.com/eth-infinitism/bundler-spec-tests/tree/releases/v0.7) for EntryPoint v0.7 run against every commit: [results](https://github.com/Huginn-Tech/cupel/actions/workflows/spec.yml). `.github/spec.sh` names the tests that are left out, with the reason for each.

A client can make 60 sends or 24 estimates a minute. Clients are told apart by address. Behind a reverse proxy on the same host that is the last `X-Forwarded-For` entry, so the proxy must append the address it sees.

### Paymaster

To sponsor operations, deploy `contracts/src/SponsorPaymaster.sol`, give it a deposit in the EntryPoint and add to `.env`:

- `SPONSOR_KEY`: private key of the paymaster's `signer`. It holds no funds.
- `SPONSOR_PAYMASTER`: address of the paymaster
- `SPONSOR_FACTORIES`: factories whose accounts are sponsored, with commas between them, your own first

An account gets up to 30 sponsored operations a day, a client address up to 100 with at most 20 new accounts, and all together 0.04 QMS.

## API

[cupel.huginn.tech/api](https://cupel.huginn.tech/api) describes every endpoint with its parameters and an answer.

`POST /rpc`

- `eth_getUserOperationReceipt`, `eth_getUserOperationByHash`, `eth_supportedEntryPoints`, `eth_chainId`
- with the bundler: `eth_sendUserOperation`, `eth_estimateUserOperationGas`, `cupel_simulateUserOperation`
- with a paymaster: `pm_getPaymasterStubData`, `pm_getPaymasterData`

`GET /api/v1/`

- `operations`, with filters, and `operations/{userOpHash}`
- `bundles/{transactionHash}`, `blocks`, `reasons`, `validation`, `status`
- `accounts`, `paymasters`, `bundlers`, `entrypoints`, `factories`
- `accounts/{address}`: what the bundler needs to know about an account; `POST accounts/{address}/key` compares a public key with the account's
- `bundler`: limits, fees and sponsorship

## Layout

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

```
TEST_DATABASE_URL=postgres://postgres:test@localhost/postgres go test ./...
cd contracts && forge test
cd sdk && npm ci && npm test
```

## License

Apache-2.0. The typefaces Instrument Sans and Chivo Mono in `internal/web/static/fonts` are under the SIL Open Font License.
