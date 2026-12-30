# Self-hosting

The [README](../README.md#self-hosting) has the three commands that start the index and the site. `PORT` in `.env` changes the port of the site.

## Node

Use an archive node with the `debug` namespace enabled; the public RPC does not offer `debug`. For reth that is `--http.api=eth,net,web3,debug`, without `--full`. The bundler also needs the `erc7562Tracer`, which current versions of reth and geth include.

If the node runs from the [QMS compose file](https://github.com/qmsfinance/qms-testnet/blob/main/compose.yaml), add `debug` to its `--http.api` and leave its port on `127.0.0.1`. Set `RPC_URL=http://reth:8545` in `.env`, then connect the indexer and the bundler to the node's network in `compose.override.yaml`:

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

For any other node on the same machine, remove `RPC_URL` from `.env`. The node must listen on port 8545 at an address that containers can reach, such as the Docker bridge address. Do not bind it to `0.0.0.0`.

## Bundler

The bundler is a separate process and is off by default. To enable it, add to `.env`:

- `BUNDLER_KEY`: private key of the wallet that pays for the bundles, 32 bytes in hex. Keep a small balance on it: below 0.034 QMS the bundler pauses. Use the key for nothing else: after any other transaction from this wallet the bundler stops sending.
- `BUNDLER_URL=http://bundler:8611`: where the site finds the bundler

```
docker compose --profile bundler up -d
```

Each operation is simulated when it arrives, its trace is checked against the validation rules of ERC-7562, and it is simulated again before it is sent. A bundle holds up to 10 operations of different senders. An operation may use up to 12,000,000 gas for validation and be up to 28,672 bytes long. It is dropped when no block includes it within 30 minutes.

A client can make 60 sends or 24 estimates a minute. Clients are identified by IP address. Behind a reverse proxy on the same host, that is the last `X-Forwarded-For` entry, so the proxy must append the address it sees. The proxy must also enforce the read limits on the [Developers](https://opermit.huginn.tech/developers) page: 20 requests a second and 20 concurrent requests per address.

## Paymaster

To sponsor operations, deploy `contracts/src/SponsorPaymaster.sol`. Its constructor takes the EntryPoint, the signer and the owner. None of them can be changed later, and only the owner can withdraw the deposit. Fund the paymaster with `depositTo` on the EntryPoint, from a wallet other than the bundler's:

```
cast send 0x0000000071727De22E5E9d8BAf0edAc6f37da032 'depositTo(address)' 0xPAYMASTER --value 0.1ether \
  --rpc-url https://rpc.testnet.qms.finance --private-key $KEY
```

Add to `.env` and start the bundler again with the command above:

- `SPONSOR_KEY`: private key of the paymaster's `signer`. It holds no funds, but whoever has it can spend the deposit.
- `SPONSOR_PAYMASTER`: address of the paymaster

Each account gets up to 30 sponsored operations a day. Each IP address gets up to 100, with at most 20 new accounts. The daily budget for all accounts together is 0.04 QMS.
