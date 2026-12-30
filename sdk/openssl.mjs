// An account whose key this program never sees: OpenSSL 3.5 signs, as an HSM or a KMS would.
// openssl genpkey -algorithm ML-DSA-44 -out key.pem, then: node openssl.mjs
import { execFileSync } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { createClient, http } from 'viem';
import { createBundlerClient } from 'viem/account-abstraction';
import { keyFile, qms, sponsoredFees, toAccount } from './mldsa44.mjs';

const openssl = (...args) => execFileSync('openssl', args);

const key = {
  publicKey: openssl('pkey', '-in', 'key.pem', '-pubout', '-outform', 'DER').subarray(-1312),
  sign: message => {
    writeFileSync('hash.bin', message);
    return openssl('pkeyutl', '-sign', '-inkey', 'key.pem', '-rawin', '-in', 'hash.bin');
  },
};

const client = createClient({ chain: qms, transport: http() });
const account = await toAccount(client, keyFile({ key }), key);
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
