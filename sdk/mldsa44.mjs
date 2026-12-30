// ERC-4337 accounts controlled by an ML-DSA-44 key (FIPS 204) on QMS, for viem.
// From https://github.com/Huginn-Tech/opermit (Apache-2.0): contracts in contracts/src, the same in Go in account/.
//
//   const file = keyFile({ key: generate() }); // to be saved: it holds the secret
//   const account = await toAccount(client, file);
//   const hash = await bundler.sendUserOperation({ account, calls: [{ to }] });
//
// client and bundler are viem's, made with createClient and createBundlerClient. The account pays its gas,
// unless the bundler client has `paymaster: true` and sponsoredFees.
import { shake128, shake256 } from '@noble/hashes/sha3.js';
import { ml_dsa44 } from '@noble/post-quantum/ml-dsa.js';
import {
  bytesToHex, concat, decodeFunctionData, defineChain, encodeAbiParameters, encodeFunctionData,
  getAddress, getContractAddress, hashMessage, hashTypedData, hexToBytes, isAddress, keccak256, pad, parseAbi,
  slice, toHex, zeroAddress, zeroHash,
} from 'viem';
import { entryPoint07Abi, entryPoint07Address, getUserOperationHash, toSmartAccount } from 'viem/account-abstraction';
import { getBlock, getCode, readContract } from 'viem/actions';

export const qms = defineChain({
  id: 19480,
  name: 'QMS Testnet',
  nativeCurrency: { name: 'QMS', symbol: 'QMS', decimals: 18 },
  rpcUrls: { default: { http: ['https://rpc.testnet.qms.finance'] } },
});

/** Creates the accounts. */
export const accountFactory = '0x2fF1bfBaa9C6816Bb3A8eCDC77A15ee9B95164bC';

const verifier = '0xDc1CcdcEbAff06356563a85489F329dda01bE18c';

const abi = parseAbi([
  'struct Signer { address verifier; address key; bytes32 keyHash; address ecdsa; }',
  'struct Call { address target; uint256 value; bytes data; }',
  'function deployKey(bytes code)',
  'function createAccount(address key, bytes32 keyHash, address ecdsa, bytes32 recovery, uint256 salt)',
  'function createAccountWithKey(bytes code, address ecdsa, bytes32 recovery, uint256 salt)',
  'function execute(address target, uint256 value, bytes data)',
  'function executeBatch(Call[] calls)',
  'function replaceKeys(Signer next, bytes32 recovery, bytes proof)',
  'function epoch() view returns (uint64)',
  'function recovery() view returns (bytes32)',
]);
const signerType = abi.find(f => f.name === 'replaceKeys').inputs[0];
const encode = (types, values) =>
  encodeAbiParameters(types.map(t => typeof t === 'string' ? { type: t } : t), values);

/** A signature to estimate gas with: the verifier does all of its work before it refuses it. */
export const placeholder = `0x${'55'.repeat(2336)}${'00'.repeat(84)}`;

export const generate = () => fromSeed(crypto.getRandomValues(new Uint8Array(32)));

/** The key of a seed of 32 bytes, which is the secret. A key in an HSM or a KMS has only `publicKey` and `sign`. */
export const fromSeed = seed => {
  const { publicKey, secretKey } = ml_dsa44.keygen(seed);
  return { seed, publicKey, sign: message => ml_dsa44.sign(message, secretKey) };
};

/** Signs a 32-byte hash as a raw message with an empty context. */
export const sign = (seed, hash) => bytesToHex(fromSeed(seed).sign(hexToBytes(hash)));

// Both keys sign the same hash, the second one with the prefix of personal_sign. `of` is what was hashed, for a
// signMessage that shows it.
async function signWith(client, key, hash, of) {
  const signature = bytesToHex(await key.sign(hexToBytes(hash)));
  if (!key.ecdsa) return signature;
  const second = rsv(await key.ecdsa.signMessage({ message: { raw: hash }, ...of }));
  // The account would only answer that the signature is wrong. ecrecover says who signed, or nothing.
  const data = concat([hashMessage({ raw: hash }), pad(slice(second, 64)), slice(second, 0, 64)]);
  const by = await client.request({ method: 'eth_call', params: [{ to: ecrecover, data }, 'latest'] });
  if (!/^0x0{24}[0-9a-f]{40}$/i.test(by)) throw new Error('Not an ECDSA signature: it names no address');
  const address = getAddress(slice(by, 12)), expected = getAddress(key.ecdsa.address);
  if (address !== expected) throw new Error(`Signed by another address, ${address} instead of ${expected}`);
  return concat([signature, second]);
}

const ecrecover = pad('0x01', { size: 20 });
const order = 0xfffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141n; // of secp256k1

// r, s and v as the account takes them: s in the lower half, v 27 or 28. Wallets also give v as 0 or 1.
function rsv(signature) {
  const [, r, b, c] = /^0x([0-9a-f]{64})([0-9a-f]{64})([0-9a-f]{2})?$/i.exec(signature) ?? [];
  let s = BigInt(`0x${b ?? 0}`), v = parseInt(c, 16);
  if (!c) [s, v] = [BigInt.asUintN(255, s), Number(s >> 255n)]; // 64 bytes: v is the first bit of s (EIP-2098)
  if (v < 2) v += 27;
  if (s > order / 2n) [s, v] = [order - s, 55 - v];
  if (!r || s <= 0n || v !== 27 && v !== 28) throw new Error('Not an ECDSA signature of 65 bytes');
  return concat([`0x${r}`, toHex(s, { size: 32 }), toHex(v)]);
}

const isSeed = text => /^[0-9a-f]{64}$/i.test(text);
const secretOf = ({ seed }) => seed && { mldsaSeed: bytesToHex(seed).slice(2) };

const Q = 8380417;

/**
 * Returns the code of the contract that holds a public key for the verifier: a zero byte, the hash of the
 * key, t1 and the matrix A, both in the NTT domain. Refuses a degenerate key, whose t1 is mostly close to zero.
 */
export function expandKey(publicKey) {
  if (publicKey.length !== 1312) throw new Error('An ML-DSA-44 public key has 1,312 bytes');
  const code = new Uint8Array(20545), view = new DataView(code.buffer), rho = publicKey.subarray(0, 32);
  code.set(shake256(publicKey, { dkLen: 64 }), 1);
  // Eight coefficients to a word, the first in the lowest bits.
  const put = (poly, i) => poly.forEach((v, k) => view.setUint32(65 + 1024 * i + 4 * (k ^ 7), v));
  let large = 0;
  for (let i = 0; i < 4; i++) {
    const t = Array.from({ length: 256 }, (_, k) => {
      const bit = 10 * k, at = 32 + 320 * i + (bit >> 3);
      return (publicKey[at] | publicKey[at + 1] << 8) >> (bit & 7) & 1023;
    });
    // Outside of these, t1 scaled by 2^13 is close to zero modulo Q.
    large += t.filter(v => v >= 12 && v <= 1011).length;
    put(ntt(t.map(v => v * 8192)), i);
  }
  // A challenge is multiplied by t1. When most of t1 is close to zero it drops out, and no secret is needed
  // to sign. In a key that was generated 98% are large.
  if (large < 512) throw new Error('This public key is degenerate: a signature for it needs no secret key');
  for (let i = 0; i < 16; i++) put(sampleNTT(rho, i & 3, i >> 2), 4 + i);
  return bytesToHex(code);
}

// 1753 to the power of each index with its eight bits reversed.
const zetas = [];
for (let i = 0, power = 1; i < 256; i++, power = power * 1753 % Q)
  zetas[parseInt(i.toString(2).padStart(8, '0').split('').reverse().join(''), 2)] = power;

// Algorithm 41 of FIPS 204. Products stay below 2^46, so numbers are exact.
function ntt(w) {
  let m = 0;
  for (let size = 128; size > 0; size >>= 1)
    for (let start = 0; start < 256; start += 2 * size) {
      const zeta = zetas[++m];
      for (let j = start; j < start + size; j++) {
        const t = zeta * w[j + size] % Q;
        w[j + size] = (w[j] - t + Q) % Q;
        w[j] = (w[j] + t) % Q;
      }
    }
  return w;
}

// Algorithm 30 of FIPS 204.
function sampleNTT(rho, column, row) {
  const xof = shake128.create().update(rho).update(Uint8Array.of(column, row)), poly = [];
  while (poly.length < 256) {
    const [a, b, c] = xof.xof(3), v = a | b << 8 | (c & 127) << 16;
    if (v < Q) poly.push(v);
  }
  return poly;
}

// A key as an account stores it. The factory deploys key contracts at addresses that follow from their code.
function signer(factory, code, ecdsa = zeroAddress) {
  const key = getContractAddress({
    opcode: 'CREATE2', from: factory, salt: zeroHash, bytecode: concat(['0x61504180600a3d393df3', code]),
  });
  return { verifier, key, keyHash: keccak256(code), ecdsa };
}

// The arguments of the call that creates the account of a key file, if it has them.
const created = ({ factoryData }) => factoryData ? decodeFunctionData({ abi, data: factoryData }).args : [];

// Returns the address of the second key, if there is one. File and key have to agree on it.
function secondKey(file, key) {
  const named = file.ecdsa && getAddress(file.ecdsa), given = key.ecdsa && getAddress(key.ecdsa.address);
  if (named && !given) throw new Error(`This account needs a signature of ${named} as well: pass a key with \`ecdsa\``);
  if (named !== given) throw new Error(`The key file names ${named ?? 'no second key'}, the key has ${given}`);
  return given;
}

/** The address of the account that this call of the factory creates. */
export function accountAddress({ chainId, factory, factoryData }) {
  const { functionName, args: [key, keyHash, ecdsa, recovery, salt] } = decodeFunctionData({ abi, data: factoryData });
  if (functionName !== 'createAccount') throw new Error('The factory data is not a createAccount call');
  return getContractAddress({
    opcode: 'CREATE2',
    from: factory,
    salt: keccak256(encode(['uint256', 'uint256'], [BigInt(chainId), salt])),
    bytecode: concat([creationCode, encode(['address', signerType, 'bytes32'],
      [entryPoint07Address, { verifier, key, keyHash, ecdsa }, recovery])]),
  });
}

/**
 * The key file of a new account, as opermit-account writes it. Save it before anything is sent: it holds the
 * secret, and the address, which does not follow from the key once that has been replaced. `recovery` is the
 * public key of the recovery key, which can put a new key in place of a lost one. Of a key without a seed the
 * file holds no secret, and of a second key, `ecdsa`, only the address: from then on both have to sign.
 */
export function keyFile({ key, chainId = qms.id, factory = accountFactory, recovery }) {
  const ecdsa = key.ecdsa ? getAddress(key.ecdsa.address) : zeroAddress;
  if (key.ecdsa && ecdsa === zeroAddress) throw new Error('The zero address cannot sign');
  if (key.ecdsa && recovery)
    throw new Error('The recovery key of an account with two keys needs two as well: use opermit-account new --ecdsa');
  const { key: at, keyHash } = signer(factory, expandKey(key.publicKey));
  const by = recovery ? keccak256(encode([signerType], [signer(factory, expandKey(recovery))])) : zeroHash;
  const factoryData = encodeFunctionData({
    abi, functionName: 'createAccount', args: [at, keyHash, ecdsa, by, 0n],
  });
  return {
    chainId, account: accountAddress({ chainId, factory, factoryData }), factory: getAddress(factory), factoryData,
    ...(key.ecdsa && { ecdsa }), ...secretOf(key),
  };
}

/**
 * Reads the text of a key file and checks that its account is the one its factory data creates. A file that
 * `opermit-account recover` wrote has no factory data, the file of a key in an HSM or a KMS no seed.
 */
export function readKeyFile(text) {
  let file, good;
  try {
    file = JSON.parse(text);
    good = Number.isSafeInteger(file.chainId) && isAddress(file.account) && isAddress(file.factory)
      && (file.mldsaSeed === undefined || isSeed(file.mldsaSeed))
      && (!file.factoryData || accountAddress(file) === getAddress(file.account));
    // A second key stays for good and has no recovery key beside it, so the address commits to both.
    // Files with ecdsaKey are refused below.
    const [, , ecdsa, recovery] = created(file);
    good &&= file.ecdsa !== undefined
      ? isAddress(file.ecdsa) && ecdsa === getAddress(file.ecdsa) && ecdsa !== zeroAddress
        && recovery === zeroHash && file.recovery === undefined
      : !file.factoryData || !!file.ecdsaKey || ecdsa === zeroAddress;
  } catch { // the parser's message could quote the secret
    good = false;
  }
  if (!good) throw new Error('This is not a key file, or it is damaged');
  if (file.ecdsaKey) throw new Error('This account needs an ECDSA signature as well: use opermit-account');
  return file;
}

/**
 * The account of a key file for viem's bundler client. Its first operation creates it. `client` reads the chain.
 * `key` signs when the file holds no seed: `sign` takes the 32 bytes to sign as they are and returns the signature.
 * If the file names a second key, `key` has `ecdsa` too: its address and signMessage, as an account of viem has them.
 */
export function toAccount(client, file, key) {
  // viem's message would quote it.
  if (file.mldsaSeed !== undefined && !isSeed(file.mldsaSeed)) throw new Error('This key file is damaged');
  key ??= file.mldsaSeed && fromSeed(hexToBytes(`0x${file.mldsaSeed}`));
  if (!key) throw new Error('This key file holds no seed: pass the key that signs');
  const { account: address, chainId, factory } = file, second = secondKey(file, key);

  // ERC-1271: the account checks a hash that names itself, the chain and its current keys.
  const signHash = async hash => {
    const exists = await getCode(client, { address });
    const epoch = exists ? await readContract(client, { abi, address, functionName: 'epoch' }) : 0n;
    return signWith(client, key, keccak256(encode(['bytes32', 'uint256', 'address', 'uint64', 'bytes32'],
      [keccak256(toHex('MLDSA44Account.message')), BigInt(chainId), address, epoch, hash])));
  };

  return toSmartAccount({
    client,
    entryPoint: { abi: entryPoint07Abi, address: entryPoint07Address, version: '0.7' },
    getAddress: async () => address,
    getFactoryArgs: async () => {
      const code = expandKey(key.publicKey);
      const [at, , ecdsa, recovery, salt] = created(file);
      if (at !== signer(factory, code).key || ecdsa !== (second ?? zeroAddress))
        throw new Error('The account does not exist, and this key file cannot create it');
      return {
        factory,
        factoryData: encodeFunctionData({
          abi, functionName: 'createAccountWithKey', args: [code, ecdsa, recovery, salt],
        }),
      };
    },
    encodeCalls: async calls => {
      const args = calls.map(c => ({ target: c.to, value: c.value ?? 0n, data: c.data ?? '0x' }));
      return args.length === 1
        ? encodeFunctionData({ abi, functionName: 'execute', args: Object.values(args[0]) })
        : encodeFunctionData({ abi, functionName: 'executeBatch', args: [args] });
    },
    getStubSignature: async () => second ? `${placeholder}${'55'.repeat(64)}1b` : placeholder,
    signUserOperation: async op => {
      // The same limits as in account/client.go.
      const gas = ['preVerificationGas', 'verificationGasLimit', 'callGasLimit', 'paymasterVerificationGasLimit',
        'paymasterPostOpGasLimit'].reduce((sum, name) => sum + (op[name] ?? 0n), 0n);
      if (gas > 1n << 24n || op.maxFeePerGas > 100_000_000_000n)
        throw new Error('The operation would cost far more than usual: check the bundler and the RPC');
      const operation = { ...op, sender: address };
      return signWith(client, key, getUserOperationHash({
        chainId, entryPointAddress: entryPoint07Address, entryPointVersion: '0.7', userOperation: operation,
      }), { operation });
    },
    sign: ({ hash }) => signHash(hash),
    signMessage: ({ message }) => signHash(hashMessage(message)),
    signTypedData: data => signHash(hashTypedData(data)),
  });
}

/**
 * Hands an account over to another key. Returns the key file for the new key, to be saved first, and the
 * calls for sendUserOperation, which the present key signs. The recovery key stays the one the key file names:
 * an endpoint that names another could take the account over with it. A second key stays as well, and signs that
 * the new key works, so `key` has the same `ecdsa`.
 */
export async function replaceKey(client, file, key) {
  const { mldsaSeed, ...rest } = file, { account: address, chainId, factory } = file;
  const code = expandKey(key.publicKey), next = signer(factory, code, secondKey(file, key));
  const [epoch, recovery] = await Promise.all(
    ['epoch', 'recovery'].map(functionName => readContract(client, { abi, address, functionName })));
  const known = file.ecdsa ? zeroHash : file.recovery ?? created(file)[3] ?? zeroHash;
  if (recovery !== known) {
    const text = 'The chain names another recovery key than the key file';
    throw new Error(file.ecdsa ? text : `${text}: use opermit-account rotate --recovery`);
  }
  // The new key proves itself, so that a wrong one cannot lock the account.
  const hash = keccak256(encode(['bytes32', 'uint256', 'address', 'uint64', signerType, 'bytes32'],
    [keccak256(toHex('MLDSA44Account.proof')), BigInt(chainId), address, epoch, next, recovery]));
  const proof = await signWith(client, key, hash, { next, recovery, epoch, account: address });
  return {
    file: { ...rest, epoch: Number(epoch) + 1, ...secretOf(key) },
    calls: [
      { to: factory, data: encodeFunctionData({ abi, functionName: 'deployKey', args: [code] }) },
      { to: address, data: encodeFunctionData({ abi, functionName: 'replaceKeys', args: [next, recovery, proof] }) },
    ],
  };
}

/** The price Opermit's paymaster pays, for `userOperation.estimateFeesPerGas` of a bundler client. */
export async function sponsoredFees({ bundlerClient }) {
  const { baseFeePerGas } = await getBlock(bundlerClient.client);
  return { maxFeePerGas: baseFeePerGas * 3n / 2n + 1n, maxPriorityFeePerGas: 1n };
}

// The creation code of MLDSA44Account, from account/account.hex. An account's address follows from it.
const creationCode = '0x60a0604052346101765760405161164638819003601f8101601f191683016001600160401b03811184821017610162578392829160405283398101039060c0821261017657608061004f8261017a565b92601f1901126101765760405191608083016001600160401b03811184821017610162576040526100826020830161017a565b83526100906040830161017a565b926020810190848252606084015192604082019380855260a06100b56080880161017a565b60608501908152960151966001600160a01b03163f0361015357608052515f80546001600160a01b03199081166001600160a01b03938416179091559151600180548416918316919091179055915160025591516003805490931691161790556004556040516114b7908161018f82396080518181816105b00152818161074a015281816107aa015281816109a101528181610af60152610c990152f35b63ee9f2d5360e01b5f5260045ffd5b634e487b7160e01b5f52604160045260245ffd5b5f80fd5b51906001600160a01b03821682036101765756fe608080604052600436101561001c575b50361561001a575f80fd5b005b5f3560e01c90816301ffc9a714610d28575080630ba234d614610c8657806310095ec714610c51578063150b7a0214610bfb5780631626ba7e14610b8157806319822f7c14610ac0578063238ac93314610a795780632f2d043c14610a3957806334fcd5be1461096e57806369b4117014610951578063900cf0cf1461092b5780639439ed7a146107d9578063b0d691fe14610795578063b61d27f61461070e578063b67c23c314610572578063bc197c81146104da578063bc9ffa17146104b4578063ca4ca9d1146101d6578063db8ce8a4146101ae578063ddceafa914610191578063e20ccec3146101745763f23a6e611461011a575f61000f565b346101705760a036600319011261017057610133610d97565b5061013c610dad565b506084356001600160401b0381116101705761015c903690600401610dd7565b505060405163f23a6e6160e01b8152602090f35b5f80fd5b34610170575f366003190112610170576020600654604051908152f35b34610170575f366003190112610170576020600454604051908152f35b34610170575f36600319011261017057602065ffffffffffff60055460401c16604051908152f35b34610170573660031901610160811261017057608013610170576084356001600160401b0381116101705761020f903690600401610dd7565b60803660a3190112610170576101243591610144356001600160401b03811161017057610240903690600401610dd7565b9190926006546104a557604051602081016004356001600160a01b038116908190036101705781526024356001600160a01b0381169081900361017057604083015260443560608301526064356001600160a01b0381169290919083830361017057836080820152608081526102b760a082610fef565b5190206004540361048357501580610491575b61048357610317916001600160401b0360055416604051610306816102f88a60a46020840196304689610f60565b03601f198101835282610fef565b51902061031236611103565b6111d0565b15610474576001600160401b0360055416604051610342816102f88760a46020840196304689610efc565b519020916040519261035384610fc0565b60a4356001600160a01b038116810361017057845260c4356001600160a01b038116810361017057602085015260e435604085015261010435936001600160a01b0385168503610170576103ab9460608201526111d0565b15610474576202a30042018042116104605760c06001600160401b037fca8726ebd59db9ac35faf9b663d77e93e4cbe299a77448ad7c353d5844b1da0b9265ffffffffffff60401b6005549160401b1665ffffffffffff60401b198216179485600555604051602081019061041f82610e51565b8260a082015260a081526104338682610fef565b51902060065565ffffffffffff6040519660401c16865261045660208701610e51565b60a08601521692a2005b634e487b7160e01b5f52601160045260245ffd5b635cd5d23360e01b5f5260045ffd5b6282b42960e81b5f5260045ffd5b506003546001600160a01b031615156102ca565b630916c16b60e11b5f5260045ffd5b346101705760203660031901126101705760206104d260043561116c565b604051908152f35b346101705760a0366003190112610170576104f3610d97565b506104fc610dad565b506044356001600160401b0381116101705761051c903690600401610e04565b50506064356001600160401b0381116101705761053d903690600401610e04565b50506084356001600160401b0381116101705761055e903690600401610dd7565b505060405163bc197c8160e01b8152602090f35b3461017057366003190160c08112610170576080136101705760843560a4356001600160401b038111610170576105ad903690600401610dd7565b337f00000000000000000000000000000000000000000000000000000000000000006001600160a01b0316141580610704575b6104835761060e916001600160401b0360055416604051610306816102f88860046020840196304689610efc565b15610474576004356001600160a01b0381168103610170575f80546001600160a01b0319166001600160a01b03928316179055602435908116810361017057600180546001600160a01b0319166001600160a01b03928316179055604435600255606435908116810361017057600380546001600160a01b0319166001600160a01b03909216919091179055806004555f6006557fed47aea8cff9a888c64c171e7c2a53ceaefad293b4b025bf280c4cc8e7181ddb60a0600554926001600160401b036106dc818616610e34565b1680946001600160401b03191617600555604051906106fc826004610ea7565b6080820152a2005b50303314156105e0565b3461017057606036600319011261017057610727610d97565b6044356001600160401b03811161017057610746903690600401610dd7565b90337f00000000000000000000000000000000000000000000000000000000000000006001600160a01b031614158061078b575b6104835761001a9260243590611450565b503033141561077a565b34610170575f366003190112610170576040517f00000000000000000000000000000000000000000000000000000000000000006001600160a01b03168152602090f35b34610170576107e736610d7b565b9060065460405160208101906107fd8285610ea7565b8460a082015260a0815261081260c082610fef565b51902014801590610915575b610906577fed47aea8cff9a888c64c171e7c2a53ceaefad293b4b025bf280c4cc8e7181ddb9060a0906001600160a01b03610858826110ef565b166001600160601b03831b5f5416175f55610895610878602083016110ef565b60018060a01b03166001600160601b0360a01b6001541617600155565b60408101356002556108c96108ac606083016110ef565b60018060a01b03166001600160601b0360a01b6003541617600355565b836004555f600655600554936001600160401b036108e8818716610e34565b1680956001600160401b031916176005556106fc6040518093610ea7565b634a44555360e11b5f5260045ffd5b5065ffffffffffff60055460401c16421061081e565b34610170575f3660031901126101705760206001600160401b0360055416604051908152f35b34610170575f3660031901126101705760206040516202a3008152f35b34610170576020366003190112610170576004356001600160401b0381116101705761099e903690600401610e04565b337f00000000000000000000000000000000000000000000000000000000000000006001600160a01b0316141580610a2f575b610483575f5b8181106109e057005b80610a296109f96109f460019486886110b9565b6110ef565b6020610a068487896110b9565b013590610a21610a1785888a6110b9565b6040810190611049565b929091611450565b016109d7565b50303314156109d1565b34610170576020610a4936610d7b565b610a6e6001600160401b0360055416926102f860405193849287840196304689610f60565b519020604051908152f35b34610170575f366003190112610170575f54600154600254600354604080516001600160a01b03958616815293851660208501528301919091529091166060820152608090f35b34610170576060366003190112610170576004356001600160401b038111610170576101206003198236030112610170576044357f00000000000000000000000000000000000000000000000000000000000000006001600160a01b0316330361048357610b47610b3b836101046020950190600401611049565b90602435610312611010565b15610b79575f905b80610b61575b5060ff60405191168152f35b5f80808093335af150610b7261107b565b5082610b55565b600190610b4f565b34610170576040366003190112610170576024356001600160401b03811161017057610bb4610bc8913690600401610dd7565b90610bc060043561116c565b610312611010565b15610beb576020630b135d3f60e11b5b6040516001600160e01b03199091168152f35b60206001600160e01b0319610bd8565b3461017057608036600319011261017057610c14610d97565b50610c1d610dad565b506064356001600160401b03811161017057610c3d903690600401610dd7565b5050604051630a85bd0160e11b8152602090f35b34610170576020610c6136610d7b565b610a6e6001600160401b0360055416926102f860405193849287840196304689610efc565b34610170575f36600319011261017057337f00000000000000000000000000000000000000000000000000000000000000006001600160a01b0316141580610d1e575b610483575f6006556005546001600160401b03610ce7818316610e34565b1680916001600160401b031916176005557f915d67395c872643c398c551d0d2ed701f9936405d339650cda51ecd8c62eca45f80a2005b5030331415610cc9565b34610170576020366003190112610170576004359063ffffffff60e01b8216809203610170576020916301ffc9a760e01b8114908115610d6a575b5015158152f35b630271189760e51b14905083610d63565b6003190160a08112610170576080136101705760049060843590565b600435906001600160a01b038216820361017057565b602435906001600160a01b038216820361017057565b35906001600160a01b038216820361017057565b9181601f84011215610170578235916001600160401b038311610170576020838186019501011161017057565b9181601f84011215610170578235916001600160401b038311610170576020808501948460051b01011161017057565b6001600160401b03166001600160401b0381146104605760010190565b60a4356001600160a01b0381169081900361017057815260c4356001600160a01b0381169081900361017057602082015260e4356040820152610104356001600160a01b03811691908290036101705760600152565b6060906001600160a01b03610ebb82610dc3565b1683526001600160a01b03610ed260208301610dc3565b166020840152604081810135908401526001600160a01b0390610ef6908301610dc3565b16910152565b91936001600160401b0361010094610f5c939897966101208601997f9f390dd2930352897c9658acdd395f822bb241d59bc948c3c7fdd5c57069bcf88752602087015260018060a01b031660408601521660608401526080830190610ea7565b0152565b91936001600160401b0361010094610f5c939897966101208601997f2aa61acd06d8368c0414a59db94e3d655f93b7a76a32c5868ff88f769257144e8752602087015260018060a01b031660408601521660608401526080830190610ea7565b608081019081106001600160401b03821117610fdb57604052565b634e487b7160e01b5f52604160045260245ffd5b90601f801991011681019081106001600160401b03821117610fdb57604052565b6040519061101d82610fc0565b5f546001600160a01b039081168352600154811660208401526002546040840152600354166060830152565b903590601e198136030182121561017057018035906001600160401b0382116101705760200191813603831361017057565b3d156110b4573d906001600160401b038211610fdb57604051916110a9601f8201601f191660200184610fef565b82523d5f602084013e565b606090565b91908110156110db5760051b81013590605e1981360301821215610170570190565b634e487b7160e01b5f52603260045260245ffd5b356001600160a01b03811681036101705790565b6080906003190112610170576040519061111c82610fc0565b816004356001600160a01b03811681036101705781526024356001600160a01b03811681036101705760208201526044356040820152606435906001600160a01b03821682036101705760600152565b6001600160401b0360055416906040519060208201927fe980ab943e96a301030170336a6113df9ceb822f56624b713ffe5eedc8e53ef28452466040840152306060840152608083015260a082015260a081526111ca60c082610fef565b51902090565b6060810180516001600160a01b0316158015969594919290611448576109b55b850361143e5760018060a01b0360208201511690813f6040820151036114335751604080516020808201888152908252909390926001600160a01b0316916112389085610fef565b8761097411610170575f936112bf6109a08695604051936020850195635ade663360e01b875260248601526060604486015251809181608487015260a486015e8660a48286010152601f8019910116830186610a3860a486840301926023198401606488015261097460a48201526109748c60c48301370152610980810184520182610fef565b51915afa936112cc61107b565b85611427575b856113f7575b5084966112e7575b5050505050565b90919293949550610973190180604011610170576109948201359360405160208101917f19457468657265756d205369676e6564204d6573736167653a0a3332000000008352603c820152603c8152611341605c82610fef565b5190209080604010156110db576020116101705760805f916020936109b461097482013591604051938452013560f81c85830152604082015285606082015282805260015afa156113ec575f5190836113d4575b5050816113a9575b50905f808080806112e0565b7f7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0915011155f61139d565b516001600160a01b0391821691161491505f80611395565b6040513d5f823e3d90fd5b6001919550602081519101519060208110611416575b5014935f6112d8565b5f199060200360031b1b165f61140d565b805160201495506112d2565b505f96505050505050565b505f955050505050565b6109746111f0565b90925f938493826040519384928337810185815203925af161147061107b565b90156114795750565b602081519101fdfea26469706673582212208b1d33598a47440a9c4b903378a29e7e46153eca968d46a36b048ad09f05606764736f6c634300081e0033';
