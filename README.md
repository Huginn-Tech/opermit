# Cupel

ERC-4337 read infrastructure for QMS.

Cupel indexes every `handleOps` transaction from a QMS node and records, for each user operation, its outcome, failure reason, payer, validation cost and finality.

## Run

```
RPC_URL=http://your-node:8545 docker compose up -d
```

The node must expose the `debug` namespace. Indexing the testnet from genesis takes about three minutes.

## Layout

- `internal/aa` decodes `handleOps` calls, EntryPoint events and revert data
- `internal/index` follows the chain and handles reorgs and testnet resets
- `internal/store` holds the PostgreSQL schema

## License

Apache-2.0
