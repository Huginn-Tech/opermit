// The scripts of the site have no job of their own: here they are parsed, and their plain functions called.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import test from 'node:test';
import { runInNewContext, Script } from 'node:vm';

const web = new URL('../internal/web/', import.meta.url);
const read = name => readFileSync(new URL(name, web), 'utf8');
const pick = (script, name) =>
  runInNewContext(`(${read(`static/${script}`).match(new RegExp(`^function ${name}\\([^]*?^}`, 'm'))[0]})`);

test('the scripts parse', () => {
  for (const name of ['site.js', 'simulate.js', 'try.js']) new Script(read(`static/${name}`), { filename: name });
});

test('ages and durations', () => {
  const age = pick('site.js', 'age'), s = 1000, m = 60 * s, h = 60 * m, d = 24 * h;
  for (const [ms, text] of [
    [-5 * s, '0s'], [59 * s, '59s'], [m, '1m 00s'], [m + 59 * s, '1m 55s'], [10 * m, '10m'], [h - s, '59m'],
    [h + 5 * m, '1h 05m'], [d, '1d 0h'], [9 * d + 23 * h, '9d 23h'], [10 * d, '10d'],
  ]) assert.equal(age(ms), text);
  const time = pick('try.js', 'time');
  for (const [ms, text] of [[0, '1 ms'], [94, '94 ms'], [95, '0.1 s'], [9940, '9.9 s'], [9950, '10 s'], [61000, '61 s']])
    assert.equal(time(ms), text);
});

test('the live demo knows the contracts by the names of the site', () => {
  const script = read('static/try.js'), names = read('../aa/names.go');
  const sponsors = script.match(/const sponsors = \[(.+?)\]/)[1].match(/0x\w{40}/g);
  assert.deepEqual(names.match(/0x\w{40}(?=": "SponsorPaymaster")/g).sort(), sponsors.sort());
  assert.ok(read('try.go').includes(script.match(/const replaceKeys = ("\w+")/)[1]));
});

test('the live demo knows the words of the bundler', () => {
  const words = [...read('static/try.js').matchAll(/if \(\/(.+?)\/\.test\(text\)/g)].map(m => m[1]);
  const go = ['', '../bundle/'].flatMap(dir => readdirSync(new URL(dir, web))
    .filter(name => /(?<!_test)\.go$/.test(name)).map(name => read(dir + name))).join('\n');
  assert.ok(words.length > 3);
  for (const w of words.flatMap(w => w.split('|'))) assert.match(go, new RegExp(w.replace('$', '"')));
});

test('a pasted operation', () => {
  const operationIn = runInNewContext(`${read('static/simulate.js').split('\n{\n')[0]}\noperationIn`); // what stands before the page's own part
  const find = text => {
    const { wrong, text: found } = operationIn(text) ?? {};
    return wrong || (found && JSON.parse(found));
  };
  const a = `0x${'aB'.repeat(20)}`, op = {
    sender: a, nonce: '0x0', factory: a, factoryData: '0x1234', callData: '0xb61d', callGasLimit: '0x5208', verificationGasLimit: '0x2dc6c0',
    preVerificationGas: '0x186a0', maxFeePerGas: '0xb', maxPriorityFeePerGas: '0x3b9aca01', signature: '0x5555',
  };
  const { callData, nonce, signature } = op;
  // UserOperationExecutionError of viem 2.58: the fields by name, a blank line, what the bundler said.
  const error = `UserOperationExecutionError: Signature provided for the User Operation is invalid.

Request Arguments:
  callData:              ${callData}
  callGasLimit:          21000
  factory:               ${a}
  factoryData:           0x1234
  maxFeePerGas:          0.000000011 gwei
  maxPriorityFeePerGas:  1.000000001 gwei
  nonce:                 0
  preVerificationGas:    100000
  sender:                ${a}
  signature:             ${signature}
  verificationGasLimit:  3000000

Details: AA24 signature error
Version: viem@2.58.15`;
  const log = `{
  sender: '${a}',
  nonce: 0n,
  factory: '${a}',
  factoryData: '0x1234',
  callData: '${callData}',
  callGasLimit: 21000n,
  verificationGasLimit: 3000000n,
  preVerificationGas: 100000n,
  maxFeePerGas: 11n,
  maxPriorityFeePerGas: 1000000001n,
  paymaster: undefined,
  signature: '${signature}'
}`;
  const request = { method: 'eth_sendUserOperation', params: [op, a] };
  for (const text of [error, error.replaceAll('\n', '\r\n'), log, `op ${log} 1`, JSON.stringify(op, null, 2), `sent ${JSON.stringify(op, null, 2)}`])
    assert.deepEqual(find(text), op);
  assert.deepEqual(find(log.replace('0n,', "BigNumber { _hex: '0x00', _isBigNumber: true },")), { ...op, nonce: '0x00' });
  assert.deepEqual(find(JSON.stringify(op, null, 2).replace('"0x0",', '"0x0", // first')), op);
  assert.deepEqual(find(JSON.stringify(op, null, 2).replace('  "nonce"', '  // one line\n  "paymaster": null, // none\n  "nonce"')), op);
  assert.deepEqual(find(JSON.stringify(request)), request);
  assert.deepEqual(find(`RPC Request failed.\n\nURL: x\nRequest body: ${JSON.stringify(request)}\n\nDetails: no`), request);
  const packed = { sender: a, nonce, initCode: '0x', callData, accountGasLimits: '0x', signature };
  assert.deepEqual(find(JSON.stringify(packed)), packed); // the server says what is wrong with it

  // Nothing is taken that was not read to its end.
  const cut = name => `${name} is cut off in the pasted text`;
  for (const [text, wrong] of [
    [log.replace("'0x5555'", "'0x5555'... 4838 more characters"), cut('signature')],
    [error.replace('0x1234', '0x12…'), cut('factoryData')],
    [log.replace('0n', "BigNumber { _hex: '0x00… }"), cut('nonce')],
    [error.replace('0x1234', '0x123'), cut('factoryData')],
    [error.replace('0xb61d', '0xb6\n1d'), cut('callData')],
    [log.replace(`'${a}'`, "'0xabab'"), 'sender is not an address in the pasted text'],
    [error.replace(`factory:               ${a}`, 'factory:               0x7702'), 'factory is not an address in the pasted text'],
    [log.replace('0n', 'next()'), 'nonce cannot be read in the pasted text'],
    [error.replace('factory: ', 'initCode:'), 'initCode is not a field of the v0.7 RPC format'],
    [log.replace('  sender', '  authorization: {\n    nonce: 7\n  },\n  sender'), 'authorization is not a field of the v0.7 RPC format'],
  ]) assert.equal(find(text), wrong);
  for (const text of ['', '0x1234', '12', '"sender"', '[1]', '{"nonce":1}', 'sender: 0x12', error.slice(0, error.indexOf('  nonce')), error.replace('callData', 'data')])
    assert.equal(find(text), undefined);

  // JSON is not rounded.
  const large = '{"sender":"0x","nonce":33177669246148765758940086534144}';
  assert.equal(operationIn(large).text, large);

  const from = performance.now();
  for (const junk of ['nonce: 1\n', '{"\n', '{"sender":', '  callData: 0x\n', ' ', '[', '9']) operationIn(junk.repeat(2 ** 20 / junk.length));
  assert.ok(performance.now() - from < 5000);
});
