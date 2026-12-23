// Writes signatures.json: two key contracts and the ML-DSA-44 signatures of the messages listed in it.
// A test that finds another message than the stored one prints it. Put it into the file and run: node sign.mjs
import { createHash, createPrivateKey, createPublicKey, sign } from 'node:crypto';
import { readFileSync, writeFileSync } from 'node:fs';

const Q = 8380417;
const file = new URL('signatures.json', import.meta.url);
const data = JSON.parse(readFileSync(file));

const shake = (alg, input, size) => createHash(alg, { outputLength: size }).update(input).digest();
const mul = (a, b) => Number(BigInt(a) * BigInt(b) % BigInt(Q));

// 1753 to the power of each index with its eight bits reversed.
const zetas = Array.from({ length: 256 }, (_, i) => {
  let e = parseInt(i.toString(2).padStart(8, '0').split('').reverse().join(''), 2), z = 1;
  while (e--) z = mul(z, 1753);
  return z;
});

// FIPS 204, algorithm 41.
function ntt(w) {
  let m = 0;
  for (let n = 128; n >= 1; n /= 2)
    for (let start = 0; start < 256; start += 2 * n) {
      const z = zetas[++m];
      for (let j = start; j < start + n; j++) {
        const t = mul(z, w[j + n]);
        w[j + n] = (w[j] - t + Q) % Q;
        w[j] = (w[j] + t) % Q;
      }
    }
  return w;
}

// FIPS 204, algorithm 30.
function sampleNTT(seed) {
  const stream = shake('shake128', seed, 1344), out = [];
  for (let i = 0; out.length < 256; i += 3) {
    const v = stream[i] | stream[i + 1] << 8 | (stream[i + 2] & 127) << 16;
    if (v < Q) out.push(v);
  }
  return out;
}

// The code of a key contract: a zero byte, SHAKE256 of the key, t1 scaled and in the NTT domain, the matrix A.
// Eight coefficients to a word, the first in the low bits.
function expand(pk) {
  const pack = p => {
    const out = Buffer.alloc(1024);
    p.forEach((v, i) => out.writeUInt32BE(v, 4 * (i ^ 7)));
    return out;
  };
  const parts = [Buffer.alloc(1), shake('shake256', pk, 64)];
  for (let i = 0; i < 4; i++) {
    const t = Array.from({ length: 256 }, (_, k) => pk.readUInt16LE(32 + 320 * i + (10 * k >> 3)) >> 10 * k % 8 & 1023);
    parts.push(pack(ntt(t.map(v => v * 8192))));
  }
  for (let i = 0; i < 4; i++)
    for (let j = 0; j < 4; j++) parts.push(pack(sampleNTT(Buffer.concat([pk.subarray(0, 32), Buffer.from([j, i])]))));
  return Buffer.concat(parts);
}

const bytes = hex => Buffer.from(hex.slice(2), 'hex');
// The PKCS #8 form of a 32-byte seed.
const secret = seed => createPrivateKey({
  key: Buffer.concat([bytes('0x3034020100300b060960864801650304031104228020'), seed]),
  format: 'der',
  type: 'pkcs8',
});

for (const key of Object.values(data.keys)) {
  const pk = createPublicKey(secret(bytes(key.seed))).export({ format: 'der', type: 'spki' }).subarray(-1312);
  key.code = '0x' + expand(pk).toString('hex');
}
for (const s of Object.values(data.signatures))
  s.signature = '0x' + sign(null, bytes(s.message), secret(bytes(data.keys[s.key].seed))).toString('hex');
writeFileSync(file, JSON.stringify(data, null, 1) + '\n');
