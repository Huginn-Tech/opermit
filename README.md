# Cupel

ERC-4337 read infrastructure for QMS.

Cupel indexes every `handleOps` transaction on QMS Testnet and records, for each user operation, its outcome, failure reason, payer, validation cost and finality. It serves them as a site, a REST API and the read methods of the ERC-4337 RPC.

## Run

```
RPC_URL=http://your-node:8545 docker compose up -d
```

The node must expose the `debug` namespace. Indexing the testnet from genesis takes about three minutes. The site listens on `127.0.0.1:8610`; change it with `PORT`.

## API

- `POST /rpc`: `eth_getUserOperationReceipt`, `eth_getUserOperationByHash`, `eth_supportedEntryPoints`, `eth_chainId`
- `GET /api/v1/operations/{userOpHash}`
- `GET /api/v1/operations?sender=&entryPoint=&outcome=&limit=&before=`
- `GET /api/v1/bundles/{transactionHash}`
- `GET /api/v1/blocks?limit=`
- `GET /api/v1/status`

## Layout

- `internal/aa` decodes `handleOps` calls, EntryPoint events and revert data
- `internal/index` follows the chain and handles reorgs and testnet resets
- `internal/store` holds the PostgreSQL schema and queries
- `internal/web` serves the pages, the REST API and the RPC

## License

Apache-2.0. The Geist typefaces in `internal/web/static/fonts` are under the SIL Open Font License.
