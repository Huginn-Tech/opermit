import assert from 'node:assert/strict';
import { createHash, createPublicKey, verify } from 'node:crypto';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  concat, createClient, custom, decodeFunctionData, encodeAbiParameters, encodeFunctionData, hashMessage, hexToBytes,
  keccak256, pad, parseAbi, parseErc6492Signature, recoverAddress, recoverMessageAddress, slice, toHex, zeroAddress,
} from 'viem';
import { privateKeyToAccount } from 'viem/accounts';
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

const creation = parseAbi(['function createAccount(address key, bytes32 keyHash, address ecdsa, bytes32 recovery, uint256 salt)']);

// The precompile: hash, v, r and s in, an address or nothing out.
const ecrecover = data => recoverAddress({ hash: slice(data, 0, 32), signature: concat([slice(data, 64), slice(data, 63, 64)]) })
  .then(address => pad(address), () => '0x');

// A node, a bundler and a paymaster in one. It keeps every request.
function endpoint(epoch, replies) {
  const asked = [], base = '0x7', paymaster = '0x00000000000000000000000000000000000000bb';
  const answers = {
    eth_getCode: () => epoch === undefined ? '0x' : '0x01',
    eth_getBlockByNumber: () => ({ baseFeePerGas: base }),
    eth_call: ([{ to, data }]) => to === pad('0x01', { size: 20 }) ? ecrecover(data)
      : pad(toHex(data.startsWith('0x35567e1a') ? 5n << 64n : data === '0x900cf0cf' ? epoch : 0)),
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

// An account of viem stands for the wallet. It keeps what it was asked to sign.
function owner(n = 1, answer = signature => signature) {
  const { address, signMessage } = privateKeyToAccount(pad(toHex(n))), asked = [];
  return { address, asked, signMessage: async ({ message }) => {
    asked.push(message.raw);
    return answer(await signMessage({ message }));
  } };
}
const hybrid = (n, ecdsa = owner()) => ({ ...key(n), ecdsa });
const chain = node => createClient({ chain: sdk.qms, transport: node.transport });

// What _signed of the contract asks of 2,485 bytes.
async function acceptsBoth(k, hash, signature) {
  const s = BigInt(slice(signature, 2452, 2484)), v = Number(slice(signature, 2484));
  return signature.length === 2 + 2 * 2485 && accepts(k, hash, slice(signature, 0, 2420))
    && (v === 27 || v === 28) && s <= 0x7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0n
    && await recoverMessageAddress({ message: { raw: hash }, signature: slice(signature, 2420) }) === k.ecdsa.address;
}
const proofHash = (account, epoch, signer, recovery) => keccak256(encodeAbiParameters(
  ['bytes32', 'uint256', 'address', 'uint64', 'address', 'address', 'bytes32', 'address', 'bytes32'].map(type => ({ type })),
  [keccak256(toHex('MLDSA44Account.proof')), 19480n, account, epoch, ...Object.values(signer), recovery]));

test('an account with a second key has the address and the proof the contracts give', () => {
  // The values of TestContracts in account/account_test.go.
  const [verifier, k, ecdsa] = [1, 2, 4].map(n => pad(toHex(n), { size: 20 })), [keyHash, recovery] = [3, 5].map(n => pad(toHex(n)));
  const factoryData = encodeFunctionData({
    abi: creation, args: [k, keyHash, ecdsa, recovery, 6n],
  });
  assert.equal(sdk.accountAddress({ chainId: 19480, factory: sdk.accountFactory, factoryData }), '0xA91aABDc575957acc1844955DEbb2EBF5eF91a7a');
  assert.equal(proofHash(pad('0xaa', { size: 20 }), 0n, { verifier, k, keyHash, ecdsa }, recovery),
    '0x5acf3fc9bfe3cc5ddafed017a536f6c0f2c4430415aae12d33c8645b88e87620');
});

test('a second key is named in the key file, without its secret', () => {
  const { address } = owner(), file = sdk.keyFile({ key: hybrid(0) }), alone = sdk.keyFile({ key: key(0) });
  assert.deepEqual(Object.keys(file), ['chainId', 'account', 'factory', 'factoryData', 'ecdsa', 'mldsaSeed']);
  assert.deepEqual(Object.keys(alone), ['chainId', 'account', 'factory', 'factoryData', 'mldsaSeed']);
  assert.equal(file.ecdsa, address);
  assert.notEqual(file.account, alone.account);
  assert.equal(file.factoryData, alone.factoryData.slice(0, 162) + address.slice(2).toLowerCase() + alone.factoryData.slice(202));
  assert.deepEqual(sdk.readKeyFile(JSON.stringify(file)), file);
  assert.deepEqual(sdk.keyFile({ key: hybrid(0, { ...owner(), address: address.toLowerCase() }) }), file);
  for (const ecdsa of [{}, { address: zeroAddress }, { address: '0x12' }])
    assert.throws(() => sdk.keyFile({ key: hybrid(0, ecdsa) }), /invalid|zero address/);
  assert.throws(() => sdk.keyFile({ key: hybrid(0), recovery: key(2).publicKey }), /use opermit-account/);
});

test('a second key that was removed or changed by hand is noticed', async () => {
  const file = sdk.keyFile({ key: hybrid(0) }), { ecdsa, ...removed } = file, read = f => sdk.readKeyFile(JSON.stringify(f));
  for (const f of [removed, { ...file, ecdsa: owner(2).address }, { ...file, ecdsa: zeroAddress }, { ...file, ecdsa: null },
    { ...file, ecdsa: '' }, { ...file, ecdsa: '0x12' }, { ...file, ecdsa: [ecdsa] }, ...[ecdsa, zeroAddress].map(a => ({ ...sdk.keyFile({ key: key(0) }), ecdsa: a }))])
    assert.throws(() => read(f), /not a key file/);
  assert.ok(read({ ...file, ecdsa: ecdsa.toLowerCase() }));
  // A file of opermit-account names it in the factory data and as a secret.
  assert.throws(() => read({ ...removed, ecdsaKey: '01' }), /use opermit-account/);
  // The same after a replacement: the address commits to the second key for good, and to no recovery key.
  const { factoryData, ...recovered } = file, { args } = decodeFunctionData({ abi: creation, data: factoryData });
  const guarded = { ...recovered, factoryData: encodeFunctionData({ abi: creation, args: args.with(3, pad('0xee')) }) };
  guarded.account = sdk.accountAddress(guarded);
  for (const epoch of [undefined, 1]) {
    assert.ok(read({ ...file, epoch }));
    for (const f of [recovered, guarded, { ...file, recovery: pad('0xee') }, { ...file, recovery: pad('0x') }, { ...file, ecdsa: owner(2).address }])
      assert.throws(() => read({ ...f, epoch }), /not a key file/);
  }

  assert.throws(() => sdk.toAccount({}, file), /needs a signature of 0x.* as well/);
  assert.throws(() => sdk.toAccount({}, file, hybrid(0, owner(2))), /names 0x.*, the key has 0x/);
  assert.throws(() => sdk.toAccount({}, sdk.keyFile({ key: key(0) }), hybrid(0)), /names no second key/);
  await assert.rejects(send(endpoint(), { ...recovered, factoryData: sdk.keyFile({ key: key(0) }).factoryData },
    [{ to: file.account }], hybrid(0)), /cannot create it/);
});

test('both keys sign the first operation', async () => {
  const node = endpoint(), k = hybrid(0), file = sdk.keyFile({ key: k });
  await send(node, file, [{ to: file.account }], k);
  const op = node.sent('eth_sendUserOperation');
  assert.ok(await acceptsBoth(k, hashOf(op), op.signature));
  assert.deepEqual(k.ecdsa.asked, [hashOf(op)]);
  assert.equal(decode(op.factoryData).args[1], k.ecdsa.address);
  // PlaceholderFor(true) in account/key.go
  assert.equal(node.sent('eth_estimateUserOperationGas').signature, `${sdk.placeholder}${'55'.repeat(64)}1b`);
  assert.equal(op.signature.length, 2 + 2 * 2485);
});

const order = 0xfffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141n;
const word = n => toHex(n, { size: 32 });

test('the forms wallets give a signature are made the one the account takes', async () => {
  const forms = {
    'v of 0 or 1': x => concat([slice(x, 0, 64), toHex(Number(slice(x, 64)) - 27, { size: 1 })]),
    'high s': x => concat([slice(x, 0, 32), word(order - BigInt(slice(x, 32, 64))), toHex(55 - Number(slice(x, 64)))]),
    'high s, v of 0 or 1': x => concat([slice(x, 0, 32), word(order - BigInt(slice(x, 32, 64))), toHex(28 - Number(slice(x, 64)), { size: 1 })]),
    '64 bytes': x => concat([slice(x, 0, 32), word(BigInt(slice(x, 32, 64)) | BigInt(Number(slice(x, 64)) - 27) << 255n)]),
    capitals: x => `0x${x.slice(2).toUpperCase()}`,
  };
  const seen = new Set();
  for (const [name, form] of Object.entries(forms))
    for (let n = 1; n <= 8; n++) { // both values of v come up
      const k = hybrid(0, owner(n, x => (seen.add(slice(x, 64)), form(x)))), file = sdk.keyFile({ key: k }), node = endpoint(1);
      await send(node, file, [{ to: file.account }], k);
      const op = node.sent('eth_sendUserOperation');
      assert.ok(await acceptsBoth(k, hashOf(op), op.signature), name);
    }
  assert.equal(seen.size, 2);
});

test('nothing is sent with what is no signature of the second key', async () => {
  const refuse = async (error, answer, replies) => {
    const k = hybrid(0, owner(1, answer)), file = sdk.keyFile({ key: k });
    for (const node of [endpoint(undefined, replies), endpoint(1, replies)]) {
      await assert.rejects(send(node, file, [{ to: file.account }], k), error);
      assert.equal(node.sent('eth_sendUserOperation'), undefined);
    }
    const node = endpoint(1, replies);
    await assert.rejects(sdk.replaceKey(chain(node), file, { ...key(1), ecdsa: k.ecdsa }), error);
  };
  const other = /^Error: Signed by another address, 0x\w{40} instead of 0x\w{40}$/, none = /^Error: Not an ECDSA signature/;
  const end = (x, v) => concat([slice(x, 0, 64), v]);
  for (const answer of [() => '0x', () => undefined, () => null, () => 5, () => ({}), () => `0x${'11'.repeat(400)}`, () => `0x${'00'.repeat(65)}`,
    () => `0x${'ff'.repeat(65)}`, x => x.slice(2), x => `${x}\n`, x => x.slice(0, -1), x => concat([x, '0x00']), x => end(x, '0x02'),
    x => end(x, '0x1a'), x => end(x, '0x1d'), x => end(x, '0x25'), x => concat([slice(x, 0, 32), word(0n), slice(x, 64)]),
    x => concat([slice(x, 0, 32), word(order), slice(x, 64)]), x => concat([slice(x, 0, 32), word(order + 1n), slice(x, 64)]),
    x => concat([word(order), slice(x, 32)])]) await refuse(none, answer);
  await refuse(other, x => end(x, slice(x, 64) === '0x1b' ? '0x1c' : '0x1b'));
  await refuse(other, () => privateKeyToAccount(pad('0x02')).signMessage({ message: { raw: pad('0x01') } }));
  // A node that recovers nothing, or something else, is no pass.
  for (const eth_call of [() => '0x', () => null, () => pad('0x01', { size: 64 })])
    await refuse(none, x => x, { eth_call: ([call], ...rest) => call.to === pad('0x01', { size: 20 }) ? eth_call()
      : pad(toHex(call.data === '0x900cf0cf' ? 1 : 0)) });
});

test('what the wallet throws arrives as it is', async () => {
  for (const thrown of [Object.assign(new Error('User rejected'), { code: 4001 }), { word: 'x' }, 'text', null]) {
    const k = hybrid(0, { ...owner(), signMessage: async () => { throw thrown; } }), file = sdk.keyFile({ key: k });
    for (const sent of [() => send(endpoint(), file, [{ to: file.account }], k), () => sdk.replaceKey(chain(endpoint(1)), file, { ...key(1), ecdsa: k.ecdsa })])
      assert.equal(await sent().then(() => 'sent', error => error), thrown);
  }
});

test('an account with a second key is handed over twice', async () => {
  const ecdsa = owner();
  let file = sdk.keyFile({ key: hybrid(0, ecdsa) });
  for (const n of [0, 1]) {
    const node = endpoint(n), next = await sdk.replaceKey(chain(node), file, hybrid(n + 1, ecdsa));
    assert.deepEqual(next.file, { ...file, epoch: n + 1, mldsaSeed: sdk.keyFile({ key: key(n + 1) }).mldsaSeed });
    assert.deepEqual(sdk.readKeyFile(JSON.stringify(next.file)), next.file);
    await send(node, file, next.calls, hybrid(n, ecdsa));
    const op = node.sent('eth_sendUserOperation'), [signer, recovery, proof] = decode(decode(op.callData).args[0][1].data).args;
    assert.equal(signer.ecdsa, ecdsa.address);
    assert.ok(await acceptsBoth(hybrid(n, ecdsa), hashOf(op), op.signature));
    assert.ok(await acceptsBoth(hybrid(n + 1, ecdsa), proofHash(file.account, BigInt(n), signer, recovery), proof));
    file = next.file;
  }
  assert.equal(ecdsa.asked.length, 4);
});

test('the second key stays and is not taken off or added', async () => {
  const both = sdk.keyFile({ key: hybrid(0) }), alone = sdk.keyFile({ key: key(0) }), node = endpoint(1);
  await assert.rejects(sdk.replaceKey(chain(node), both, key(1)), /needs a signature of/);
  await assert.rejects(sdk.replaceKey(chain(node), both, hybrid(1, owner(2))), /names 0x.*, the key has 0x/);
  await assert.rejects(sdk.replaceKey(chain(node), alone, hybrid(1)), /names no second key/);
  // A recovery key on the chain that the file does not name.
  const wallet = owner(), named = endpoint(1, { eth_call: () => pad('0xee') });
  for (const file of [both, { ...both, recovery: pad('0xee') }])
    await assert.rejects(sdk.replaceKey(chain(named), file, hybrid(1, wallet)), /another recovery key than the key file$/);
  assert.deepEqual(wallet.asked, []);
});

test('the second key is told what the hash stands for', async () => {
  const told = [], { address, signMessage } = owner();
  const ecdsa = { address, signMessage: m => (told.push(m), signMessage(m)) };
  const file = sdk.keyFile({ key: hybrid(0, ecdsa) }), node = endpoint(3);
  const { calls } = await sdk.replaceKey(chain(node), file, hybrid(1, ecdsa));
  await send(node, file, calls, hybrid(0, ecdsa));
  await (await sdk.toAccount(chain(node), file, hybrid(0, ecdsa))).signMessage({ message: 'hello' });
  const [proof, operation, message] = told, [signer, recovery] = decode(calls[1].data).args;
  assert.deepEqual(proof, { message: { raw: proofHash(file.account, 3n, signer, recovery) }, next: signer, recovery, epoch: 3n, account: file.account });
  assert.deepEqual(Object.keys(operation), ['message', 'operation']);
  assert.equal(operation.message.raw, getUserOperationHash({
    chainId: 19480, entryPointAddress: entryPoint07Address, entryPointVersion: '0.7', userOperation: operation.operation }));
  assert.equal(operation.message.raw, hashOf(node.sent('eth_sendUserOperation')));
  assert.equal(operation.operation.sender, file.account);
  assert.deepEqual(Object.keys(message), ['message']);
  // An account of viem takes the message alone.
  const local = privateKeyToAccount(pad('0x01')), { raw } = operation.message;
  for (const x of told) assert.equal(await local.signMessage(x), await local.signMessage({ message: x.message }));
  assert.equal(await recoverMessageAddress({ message: { raw }, signature: await local.signMessage(operation) }), local.address);
});

test('a damaged seed is not quoted', () => {
  const file = sdk.keyFile({ key: key(0) }), seed = file.mldsaSeed;
  for (const mldsaSeed of [seed.slice(1), `${seed.slice(1)}z`, `${seed}00`, `0x${seed}`, `${seed}\n`, '', null])
    for (const given of [undefined, key(0)])
      assert.throws(() => sdk.toAccount({}, { ...file, mldsaSeed }, given), { message: 'This key file is damaged' });
});

test('a key outside of the program signs together with a second key', async () => {
  const outside = n => { const { publicKey, sign } = key(n); return { publicKey, sign: async message => sign(message), ecdsa: owner() }; };
  const node = endpoint(), file = sdk.keyFile({ key: outside(0) });
  assert.equal(file.mldsaSeed, undefined);
  assert.deepEqual(sdk.readKeyFile(JSON.stringify(file)), file);
  assert.throws(() => sdk.toAccount({}, file), /holds no seed/);
  await send(node, file, [{ to: file.account }], outside(0));
  const op = node.sent('eth_sendUserOperation');
  assert.ok(await acceptsBoth(outside(0), hashOf(op), op.signature));
  const next = await sdk.replaceKey(chain(endpoint(0)), file, outside(1));
  assert.deepEqual(next.file, { ...file, epoch: 1 });
});

test('without a second key the node is asked what it was asked before', async () => {
  const asked = [], node = endpoint(1), file = sdk.keyFile({ key: key(0) });
  const request = custom({ request: x => (asked.push(x.params?.[0]?.to), node.transport({}).request(x)) });
  await send({ ...node, transport: request }, file, [{ to: file.account }]);
  assert.ok(!asked.includes(pad('0x01', { size: 20 })));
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
  assert.throws(() => sdk.readKeyFile(JSON.stringify(both)), /not a key file/);
  for (const file of [recovered, replaced, both])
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
    const k = hybrid(0), two = sdk.keyFile({ key: k }), signed = await (await sdk.toAccount(client, two, k)).signMessage({ message: 'hello' });
    assert.ok(await acceptsBoth(k, messageHash(two.account, BigInt(epoch ?? 0)), parseErc6492Signature(signed).signature));
  }
});
