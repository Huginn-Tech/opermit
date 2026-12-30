// Creates an ML-DSA-44 account on QMS and makes its first call. Opermit's paymaster pays the gas.
// npm install viem@2.58.15 @noble/post-quantum@0.8.1 @noble/hashes@2.5.1, then: node example.mjs
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { createClient, http } from 'viem';
import { createBundlerClient } from 'viem/account-abstraction';
import { generate, keyFile, qms, readKeyFile, sponsoredFees, toAccount } from './mldsa44.mjs';

// The key file is the only copy of the key. It is written before anything is sent.
if (!existsSync('key.json'))
  writeFileSync('key.json', JSON.stringify(keyFile({ key: generate() }), null, 2), { flag: 'wx', mode: 0o600 });

const client = createClient({ chain: qms, transport: http() });
const account = await toAccount(client, readKeyFile(readFileSync('key.json', 'utf8')));

const bundler = createBundlerClient({
  account,
  client,
  transport: http('https://opermit.huginn.tech/rpc'),
  paymaster: true,
  userOperation: { estimateFeesPerGas: sponsoredFees },
});

const hash = await bundler.sendUserOperation({ calls: [{ to: account.address }] })
  .catch(e => { console.error(e.details || e, e.url ?? ''); process.exit(1); });
console.log(`https://opermit.huginn.tech/op/${hash}`);

const { success, actualGasUsed } = await bundler.waitForUserOperationReceipt({ hash });
console.log(account.address, success, actualGasUsed);
