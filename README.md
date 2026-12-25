# Opermit

[![ci](https://github.com/Huginn-Tech/opermit/actions/workflows/ci.yml/badge.svg)](https://github.com/Huginn-Tech/opermit/actions/workflows/ci.yml)

ERC-4337 infrastructure for QMS, an EVM chain with post-quantum finality. It runs on QMS Testnet, chain ID 19480, at [opermit.huginn.tech](https://opermit.huginn.tech). The [Live demo](https://opermit.huginn.tech/try) creates an ML-DSA-44 account in the browser and replaces its key; [Simulate](https://opermit.huginn.tech/simulate) shows what the bundler would do with an operation.

[![A user operation on Opermit](.github/operation.png)](https://opermit.huginn.tech/op/0x28993ba01ec0f21afdcdb8ed82550b5ff68a94e11d017ae742d475ff8ad4c587)

- **Index and pages**: user operations of all EntryPoint versions, with their outcome, failure reason, fee payer, signature scheme and validation gas
- **API**: the same data as REST and through the read methods of the ERC-4337 RPC
- **Bundler**: accepts, simulates and sends operations for EntryPoint v0.7, with up to 12,000,000 gas for validation: the ML-DSA-44 verifiers on QMS take [1.2 to 5.8 million](https://opermit.huginn.tech/validation)
- **Account**: a smart account controlled by an ML-DSA-44 key, alone or [together with an ECDSA key](https://opermit.huginn.tech/op/0x0859c4696700489d01d5d636b4fb48894218a58c5659d4ce5a3b0dfbb181cbf2). The key can be replaced and the address stays. It also works without this bundler and paymaster, [from an ordinary wallet](https://opermit.huginn.tech/op/0xd1c9ecca7c5fa1abaa6c7cdf7f9a93d2520c0fe1dd4a962c2bf53dca45923f77)
- **Paymaster**: pays the gas of approved operations, through ERC-7677

| Contract | Address on QMS Testnet |
|---|---|
| Account factory | [`0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC`](https://opermit.huginn.tech/address/0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC) |
| Paymaster | [`0xFb18D10d985d634D2A539144eAB7348Ed030843E`](https://opermit.huginn.tech/address/0xFb18D10d985d634D2A539144eAB7348Ed030843E) |

The account calls [`MLDSA44Verifier`](https://opermit.huginn.tech/address/0xDc1CcdcEbAff06356563a85489F329dda01bE18c) to check ML-DSA-44 signatures.

## First operation

With Go 1.27:

```
go install github.com/Huginn-Tech/opermit/cmd/opermit-account@latest
opermit-account new key.json
opermit-account send --wait key.json
```

This makes a key and sends the first call of its account, which creates it. Opermit's paymaster pays the gas while its daily budget lasts. `key.json` is the only copy of the key.

`opermit-account doctor key.json` says what is missing when something does not work; with an address and an amount after it, whether that send would succeed. Run the command without arguments for the full list.

`rotate` replaces the key. `recover` puts a new key in place of a lost one. It needs a recovery key that was set beforehand, with `new --recovery recovery.json key.json` or later with `rotate --recovery`. Run it once to start and again after two days to finish; until then `rotate` with the present key cancels it.

In JavaScript, `sdk/mldsa44.mjs` makes the same account for [viem](https://viem.sh). `sdk/example.mjs` creates one and makes its first call, with Node.js 20.19 or later:

```
cd sdk && npm ci && node example.mjs
```

The key can stay in an HSM or a KMS: `toAccount` takes a signer `{ publicKey, sign }` and the Go package a `crypto.Signer`. `sdk/openssl.mjs` signs with OpenSSL.

Other accounts work as well: [Developers](https://opermit.huginn.tech/developers) has the requirements and checks an account against them.

## Run

The node must expose the `debug` namespace, which the public RPC does not offer, and keep the state of old blocks. For reth that is `--http.api=eth,net,web3,debug`, without `--full`.

```
(umask 077; echo DB_PASSWORD=$(openssl rand -hex 24) > .env)
echo RPC_URL=http://your-node:8545 >> .env
docker compose up -d
```

For a node started with the compose file of QMS, add `debug` to its `--http.api` and leave its port on `127.0.0.1`. Set `RPC_URL=http://reth:8545` and let the two services that read the chain join its network, in `compose.override.yaml`:

```yaml
services:
  indexer:
    networks: [default, node]
  bundler:
    networks: [default, node]
networks:
  node:
    name: qms-testnet_default
    external: true
```

For another node on the same machine leave the `RPC_URL` line out. The node must listen on port 8545 of an address that containers reach, such as that of Docker's bridge, and not on `0.0.0.0`.

The site listens on `127.0.0.1:8610`; `PORT` changes that. The index starts at genesis and follows the chain from there.

### Bundler

The bundler is a process of its own, off by default. Add to `.env`:

- `BUNDLER_KEY`: private key of the wallet that pays for the bundles, 32 bytes in hex. Use a dedicated key with a small balance.
- `BUNDLER_URL=http://bundler:8611`: where the site finds the bundler

```
docker compose --profile bundler up -d
```

Each operation is simulated when it arrives, its trace is checked against the validation rules of ERC-7562, and it is simulated again before it is sent. A bundle holds up to 10 operations of different senders. An operation may use up to 12,000,000 gas for validation and be up to 28,672 bytes long. It is dropped when no block includes it within 30 minutes.

170 of the public [ERC-4337 bundler tests](https://github.com/eth-infinitism/bundler-spec-tests/tree/releases/v0.7) for EntryPoint v0.7 pass: [results](https://github.com/Huginn-Tech/opermit/actions/workflows/spec.yml?query=branch%3Amain).

A client can make 60 sends or 24 estimates a minute. Clients are told apart by IP address. Behind a reverse proxy on the same host that is the last `X-Forwarded-For` entry, so the proxy must append the address it sees. It also has to apply the read limits that the Developers page gives, 20 a second and 20 concurrent for one address.

### Paymaster

To sponsor operations, deploy `contracts/src/SponsorPaymaster.sol`. Its constructor takes the EntryPoint, the signer and the owner, who alone can withdraw the deposit. None of them can be changed later. Give the paymaster a deposit in the EntryPoint and add to `.env`:

- `SPONSOR_KEY`: private key of the paymaster's `signer`. It holds no funds, but whoever has it can spend the deposit.
- `SPONSOR_PAYMASTER`: address of the paymaster

Any account gets up to 30 sponsored operations a day, an IP address up to 100 with at most 20 new accounts. The total for all accounts is 0.04 QMS a day.

## API

[opermit.huginn.tech/api](https://opermit.huginn.tech/api) describes every endpoint with its parameters and an example response.

- `GET /api/v1/`: operations with filters, bundles, blocks, accounts, paymasters, bundlers, EntryPoints, factories, failure reasons, validation gas, and the limits and fees of the bundler
- `POST /rpc`: `eth_getUserOperationReceipt`, `eth_getUserOperationByHash`, `eth_supportedEntryPoints`, `eth_chainId`
- with the bundler also `eth_sendUserOperation`, `eth_estimateUserOperationGas`, `opermit_simulateUserOperation`, `pimlico_getUserOperationGasPrice`
- with a paymaster also `pm_getPaymasterStubData`, `pm_getPaymasterData`

## Layout

`opermit index` follows the chain and writes to PostgreSQL. `opermit serve` answers visitors with a login that can only read, and passes sends on to `opermit bundle`, which alone holds the keys.

- `internal/aa` decodes `handleOps` calls, EntryPoint events, traces and revert data
- `internal/index` follows the chain and handles reorgs and testnet resets
- `internal/store` holds the PostgreSQL schema and queries
- `internal/bundle` estimates gas, keeps the pool and sends the bundles
- `internal/web` serves the pages, the REST API and the RPC
- `account` is the Go package of the ML-DSA-44 account, `cmd/opermit-account` its command
- `contracts` holds the account, its factory and the paymaster
- `sdk` is the JavaScript module of the account

The pages are HTML from the server; there is no build step for them. `internal/web/static/mldsa44.js` is made from `sdk` with `npm run build`.

## Test

The tests need Go 1.27, Foundry and Node 24. Those that read or write the index also need PostgreSQL and are skipped without `TEST_DATABASE_URL`:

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

The typefaces Instrument Sans and Chivo Mono in `internal/web/static/fonts` are under the SIL Open Font License. `internal/web/static/mldsa44.js` contains the MIT libraries it names, and `contracts/test/testdata` bytecode under the MIT License beside it.
