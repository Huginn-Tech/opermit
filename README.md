# Cupel

ERC-4337 read infrastructure for QMS.

Cupel indexes every `handleOps` transaction on QMS Testnet and records, for each user operation, its outcome, failure reason, payer, validation cost and finality. It serves them as a site, a REST API and the read methods of the ERC-4337 RPC. A bundler that sends new operations is optional.

## Run

```
RPC_URL=http://your-node:8545 docker compose up -d
```

The node must expose the `debug` namespace. Indexing the testnet from genesis takes about three minutes. The site listens on `127.0.0.1:8610`; change it with `PORT`.

For a public site, set `DB_PASSWORD` in `.env` before the first start, to letters and digits. The web process has a read-only login, but it shares a network with the database and could log in as the owner, whose password is `cupel` by default.

## Bundler

The bundler is a separate process that takes user operations and sends them from its own wallet. It is off by default. Set two variables in the environment or in `.env`:

- `BUNDLER_KEY`: private key of the wallet that pays for the bundles, 32 bytes in hex. Use a key for this alone, with a small balance.
- `BUNDLER_URL=http://bundler:8611`: where `/rpc` forwards `eth_sendUserOperation` and `eth_estimateUserOperationGas`. Without it both methods are unavailable.

```
RPC_URL=http://your-node:8545 docker compose --profile bundler up -d
```

It accepts operations for the canonical EntryPoint v0.7 only. Each is simulated on the node before it is accepted and again before it is sent. A bundle holds one operation, and the next is sent once the last has settled. An operation not sent within ten minutes is dropped. The ERC-7562 rules are not enforced, so this is a testnet service.

`/rpc` runs two of these calls at a time and lets eight wait. A client can make 30 sends or 6 estimates a minute, one at a time. Clients are told apart by address. Behind a reverse proxy on the same host that is the last `X-Forwarded-For` entry, so the proxy must append the address it sees.

## API

- `POST /rpc`: `eth_getUserOperationReceipt`, `eth_getUserOperationByHash`, `eth_supportedEntryPoints`, `eth_chainId`; with the bundler also `eth_sendUserOperation` and `eth_estimateUserOperationGas`
- `GET /api/v1/operations/{userOpHash}`
- `GET /api/v1/operations?sender=&entryPoint=&outcome=&limit=&before=`
- `GET /api/v1/bundles/{transactionHash}`
- `GET /api/v1/blocks?limit=`
- `GET /api/v1/status`

## Layout

- `internal/aa` decodes `handleOps` calls, EntryPoint events and revert data
- `internal/index` follows the chain and handles reorgs and testnet resets
- `internal/bundle` estimates gas, keeps the pool and sends the bundles
- `internal/store` holds the PostgreSQL schema and queries
- `internal/web` serves the pages, the REST API and the RPC

## License

Apache-2.0. The Geist typefaces in `internal/web/static/fonts` are under the SIL Open Font License.
