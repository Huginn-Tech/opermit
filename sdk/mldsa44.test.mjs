import assert from 'node:assert/strict';
import { createHash, createPublicKey, verify } from 'node:crypto';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  createClient, custom, decodeFunctionData, encodeAbiParameters, hashMessage, hexToBytes, keccak256, pad, parseAbi,
  parseErc6492Signature, toHex,
} from 'viem';
import { createBundlerClient, entryPoint07Address, getUserOperationHash } from 'viem/account-abstraction';
import * as fees from './fees.mjs';
import * as sdk from './mldsa44.mjs';

const repository = name => readFileSync(new URL(`../${name}`, import.meta.url), 'utf8').trim();
const key = n => sdk.fromSeed(new Uint8Array(createHash('sha256').update(`key ${n}`).digest()));

// Node's own ML-DSA-44, apart from the library that signs.
const accepts = ({ publicKey }, hash, signature) => verify(null, hexToBytes(hash), createPublicKey({
  key: { kty: 'AKP', alg: 'ML-DSA-44', pub: Buffer.from(publicKey).toString('base64url') }, format: 'jwk',
}), hexToBytes(signature));

const abi = parseAbi([
  'struct Signer { address verifier; address key; bytes32 keyHash; address ecdsa; }',
  'struct Call { address target; uint256 value; bytes data; }',
  'function createAccountWithKey(bytes code, address ecdsa, bytes32 recovery, uint256 salt)',
  'function execute(address target, uint256 value, bytes data)',
  'function executeBatch(Call[] calls)',
  'function replaceKeys(Signer next, bytes32 recovery, bytes proof)',
]);
const decode = data => decodeFunctionData({ abi, data });

// A node, a bundler and a paymaster in one. It keeps every request.
function endpoint(epoch, replies) {
  const asked = [], base = '0x7', paymaster = '0x00000000000000000000000000000000000000bb';
  const answers = {
    eth_getCode: () => epoch === undefined ? '0x' : '0x01',
    eth_getBlockByNumber: () => ({ baseFeePerGas: base }),
    eth_call: ([{ data }]) => pad(toHex(data.startsWith('0x35567e1a') ? 5n << 64n : data === '0x900cf0cf' ? epoch : 0)),
    pm_getPaymasterStubData: () => ({ paymaster, paymasterData: '0x01', paymasterPostOpGasLimit: '0x0' }),
    pm_getPaymasterData: () => ({ paymaster, paymasterData: '0x02' }),
    eth_estimateUserOperationGas: () => ({
      callGasLimit: '0x1', preVerificationGas: '0x2', verificationGasLimit: '0x3',
      paymasterVerificationGasLimit: '0x4', paymasterPostOpGasLimit: '0x5',
    }),
    eth_sendUserOperation: ([op]) => hashOf(op),
    eth_getUserOperationReceipt: ([hash]) => ({ userOpHash: hash, success: true, actualGasUsed: '0x9' }),
    ...replies,
  };
  const request = async ({ method, params }) => {
    asked.push({ method, params });
    return answers[method](params);
  };
  return { transport: custom({ request }), sent: method => asked.find(a => a.method === method)?.params[0] };
}

const hashOf = op => getUserOperationHash({
  chainId: 19480, entryPointAddress: entryPoint07Address, entryPointVersion: '0.7',
  userOperation: Object.fromEntries(Object.entries(op).map(([k, v]) =>
    [k, /gas|nonce/i.test(k) ? BigInt(v) : v])),
});

async function send(node, file, calls, signer) {
  const client = createClient({ chain: sdk.qms, transport: node.transport });
  const bundler = createBundlerClient({
    account: await sdk.toAccount(client, file, signer), client, transport: node.transport, paymaster: true,
    userOperation: { estimateFeesPerGas: sdk.sponsoredFees },
  });
  const hash = await bundler.sendUserOperation({ calls });
  return bundler.waitForUserOperationReceipt({ hash });
}

test('the code of 200 keys is the same as in Go', () => {
  const hashes = repository('account/testdata/keycode.txt').split('\n');
  assert.equal(hashes.length, 200);
  hashes.forEach((hash, i) => assert.equal(keccak256(sdk.expandKey(key(i).publicKey)), `0x${hash}`));
});

test('Go creates the same accounts', () => {
  assert.ok(repository('sdk/mldsa44.mjs').includes(`'${repository('account/account.hex')}'`));
  assert.ok(repository('account/account.go').includes(`"${sdk.accountFactory.toLowerCase()}"`));
});

test('a degenerate key is refused', () => {
  const good = key(0).publicKey;
  for (const [kept, rest] of [[32, 0], [32, 255], [600, 0]])
    assert.throws(() => sdk.expandKey(good.map((v, i) => i < kept ? v : rest)), /degenerate/);
  assert.throws(() => sdk.expandKey(good.subarray(1)), /1,312/);
});

test('a key file is read back, a damaged one is not', () => {
  const file = sdk.keyFile({ key: key(0) }), text = JSON.stringify(file);
  assert.deepEqual(sdk.readKeyFile(text), file);
  const other = text.replace(file.account, file.factory), short = text.replace(/.."}$/, '"}');
  for (const damaged of ['', '{}', other, short, text.replace('19480', '1')])
    assert.throws(() => sdk.readKeyFile(damaged), /not a key file/);
  assert.throws(() => sdk.readKeyFile(JSON.stringify({ ...file, ecdsaKey: '01' })), /ECDSA/);
});

test('the first operation creates the account and is sponsored', async () => {
  const node = endpoint(), file = sdk.keyFile({ key: key(0) });
  const receipt = await send(node, file, [{ to: file.account }]);
  const op = node.sent('eth_sendUserOperation');
  assert.equal(receipt.success, true);
  assert.equal(receipt.userOpHash, hashOf(op));
  assert.ok(accepts(key(0), hashOf(op), op.signature));
  assert.equal(node.sent('eth_estimateUserOperationGas').signature, sdk.placeholder);
  assert.equal(sdk.placeholder.length, op.signature.length);
  assert.deepEqual([op.sender, op.factory, op.paymasterData], [file.account, file.factory, '0x02']);
  assert.deepEqual([op.maxFeePerGas, op.maxPriorityFeePerGas], ['0xb', '0x1']);
  assert.equal(decode(op.factoryData).args[0], sdk.expandKey(key(0).publicKey));
  assert.equal(decode(op.callData).functionName, 'execute');
});

test('an operation far above the usual price is not signed', async () => {
  const file = sdk.keyFile({ key: key(0) }), limits = { callGasLimit: '0x1', verificationGasLimit: '0x3' };
  for (const replies of [
    { eth_estimateUserOperationGas: () => ({ ...limits, preVerificationGas: '0x1000000' }) },
    { eth_getBlockByNumber: () => ({ baseFeePerGas: '0x174876e800' }) },
  ]) {
    const node = endpoint(1, { pm_getPaymasterStubData: () => ({}), pm_getPaymasterData: () => ({}), ...replies });
    await assert.rejects(send(node, file, [{ to: file.account }]), /far more than usual/);
    assert.equal(node.sent('eth_sendUserOperation'), undefined);
  }
});

test('a recovery key is named as in Go', () => {
  const by = sdk.fromSeed(new Uint8Array(32).fill(1)).publicKey;
  const { factoryData } = sdk.keyFile({ key: key(0), recovery: by });
  assert.equal(factoryData.slice(202, 266), 'dd017ec1c14310168bbf59641d40050186346c036a62418ad8725fa94e59cba6');
});

test('a key outside of the program signs for the same account, and for its replacement', async () => {
  const outside = n => {
    const { publicKey, sign } = key(n);
    return { publicKey: Buffer.from(publicKey), sign: async message => Buffer.from(sign(message)) };
  };
  const node = endpoint(), file = sdk.keyFile({ key: outside(0) });
  const { mldsaSeed, ...same } = sdk.keyFile({ key: key(0) });
  assert.deepEqual(file, same);
  assert.deepEqual(sdk.readKeyFile(JSON.stringify(file)), file);
  assert.throws(() => sdk.toAccount({}, file), /holds no seed/);
  await send(node, file, [{ to: file.account }], outside(0));
  const op = node.sent('eth_sendUserOperation');
  assert.ok(accepts(key(0), hashOf(op), op.signature));
  const next = await sdk.replaceKey(createClient({ chain: sdk.qms, transport: endpoint(0).transport }), { ...file, mldsaSeed }, outside(1));
  assert.deepEqual(next.file, { ...file, epoch: 1 });
  const proof = decode(next.calls[1].data).args[2];
  assert.equal(proof.length, sdk.placeholder.length);
});

test('the types name what the module exports', () => {
  const types = repository('sdk/mldsa44.d.mts').matchAll(/^export declare (?:const|function) (\w+)/gm);
  assert.deepEqual([...types].map(m => m[1]).sort(), Object.keys(sdk).sort());
});

test('a key file creates only the account of its own key alone', async () => {
  const { factoryData, ...recovered } = sdk.keyFile({ key: key(0) });
  assert.deepEqual(sdk.readKeyFile(JSON.stringify(recovered)), recovered);
  const replaced = { ...recovered, factoryData, mldsaSeed: sdk.keyFile({ key: key(1) }).mldsaSeed };
  const both = { ...recovered, factoryData: factoryData.slice(0, 200) + '01' + factoryData.slice(202) };
  both.account = sdk.accountAddress(both);
  for (const file of [recovered, replaced, both].map(f => sdk.readKeyFile(JSON.stringify(f))))
    await assert.rejects(send(endpoint(), file, [{ to: file.account }]), /cannot create it/);
  // Once the account exists, the factory data is not needed.
  assert.equal((await send(endpoint(1), recovered, [{ to: recovered.account }])).success, true);
});

test('fees.mjs has the same chain and price for any account', async () => {
  const client = createClient({ transport: custom({ request: async () => ({ baseFeePerGas: '0x9' }) }) });
  assert.equal(JSON.stringify(fees.qms), JSON.stringify(sdk.qms));
  assert.deepEqual(await fees.sponsoredFees({ bundlerClient: { client } }), await sdk.sponsoredFees({ bundlerClient: { client } }));
});

test('an account is handed over to another key', async () => {
  const node = endpoint(3), file = sdk.keyFile({ key: key(0) });
  const next = await sdk.replaceKey(createClient({ chain: sdk.qms, transport: node.transport }), file, key(1));
  assert.equal(sdk.readKeyFile(JSON.stringify(next.file)).account, file.account);
  assert.equal(next.file.epoch, 4);
  await send(node, file, next.calls);
  const op = node.sent('eth_sendUserOperation');
  assert.equal(op.factory, undefined);
  assert.ok(accepts(key(0), hashOf(op), op.signature));
  const [, { target, data }] = decode(op.callData).args[0], [signer, recovery, proof] = decode(data).args;
  assert.equal(target, file.account);
  assert.equal(signer.keyHash, keccak256(sdk.expandKey(key(1).publicKey)));
  // proofHash of the contract
  assert.ok(accepts(key(1), keccak256(encodeAbiParameters(
    ['bytes32', 'uint256', 'address', 'uint64', 'address', 'address', 'bytes32', 'address',
      'bytes32'].map(type => ({ type })),
    [keccak256(toHex('MLDSA44Account.proof')), 19480n, file.account, 3n, ...Object.values(signer), recovery],
  )), proof));
});

test('a recovery key that only the endpoint names is not signed', async () => {
  let told = pad('0xee');
  const request = async ({ params: [{ data }] }) => data === '0xddceafa9' ? told : pad('0x3');
  const client = createClient({ chain: sdk.qms, transport: custom({ request }) }), file = sdk.keyFile({ key: key(0) });
  await assert.rejects(sdk.replaceKey(client, file, key(1)), /another recovery key/);
  assert.equal((await sdk.replaceKey(client, { ...file, recovery: told }, key(1))).file.recovery, told);
  const named = sdk.keyFile({ key: key(0), recovery: key(2).publicKey });
  told = `0x${named.factoryData.slice(202, 266)}`;
  assert.ok(await sdk.replaceKey(client, named, key(1)));
});

test('a message is signed under the hash the account checks', async () => {
  const messageHash = (account, epoch) => keccak256(encodeAbiParameters(
    ['bytes32', 'uint256', 'address', 'uint64', 'bytes32'].map(type => ({ type })),
    [keccak256(toHex('MLDSA44Account.message')), 19480n, account, epoch, hashMessage('hello')],
  ));
  for (const epoch of [3, undefined]) {
    const file = sdk.keyFile({ key: key(0) });
    const client = createClient({ chain: sdk.qms, transport: endpoint(epoch).transport });
    const account = await sdk.toAccount(client, file);
    // Before the account exists, viem adds the call that creates it (ERC-6492).
    const { signature } = parseErc6492Signature(await account.signMessage({ message: 'hello' }));
    assert.ok(accepts(key(0), messageHash(file.account, BigInt(epoch ?? 0)), signature));
  }
});
