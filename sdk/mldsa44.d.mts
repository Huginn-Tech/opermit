import type { Address, Chain, Client, Hash, Hex } from 'viem';
import type {
  entryPoint07Abi, SmartAccount, SmartAccountImplementation, UserOperation,
} from 'viem/account-abstraction';

/** What the hash that a second key signs stands for: an operation, or the next key of an account. */
export interface Signed {
  operation?: UserOperation<'0.7'>;
  next?: { verifier: Address; key: Address; keyHash: Hash; ecdsa: Address };
  recovery?: Hash;
  epoch?: bigint;
  account?: Address;
}

/** An ML-DSA-44 key. `sign` signs the message itself, with an empty context. */
export interface Key {
  publicKey: Uint8Array;
  sign(message: Uint8Array): Uint8Array | Promise<Uint8Array>;
  /** An ECDSA key that signs as well, with personal_sign: a wallet, or a local account of viem. */
  ecdsa?: { address: Address; signMessage(parameters: { message: { raw: Hex } } & Signed): Promise<Hex> };
}

export interface SeedKey extends Key {
  seed: Uint8Array;
  sign(message: Uint8Array): Uint8Array;
}

export interface KeyFile {
  chainId: number;
  account: Address;
  factory: Address;
  factoryData?: Hex;
  /** The account's epoch from when this key signs, left out for its first key. */
  epoch?: number;
  /** Hash of the signer that may replace a lost key, left out when it is the one in factoryData, or none. */
  recovery?: Hash;
  /** The address of the ECDSA key that signs as well. Its secret is not in the file. Needs factoryData. */
  ecdsa?: Address;
  /** The secret, 32 bytes in hex. */
  mldsaSeed?: string;
}

export type MLDSA44Account = SmartAccount<SmartAccountImplementation<typeof entryPoint07Abi, '0.7'>>;

export declare const qms: Chain;
export declare const accountFactory: Address;
export declare const placeholder: Hex;

export declare function generate(): SeedKey;
export declare function fromSeed(seed: Uint8Array): SeedKey;
export declare function sign(seed: Uint8Array, hash: Hash): Hex;
export declare function expandKey(publicKey: Uint8Array): Hex;
export declare function accountAddress(
  created: { chainId: number; factory: Address; factoryData: Hex },
): Address;
/** The key file of a new account, to be saved first. `recovery` is the public key of its recovery key. */
export declare function keyFile(
  options: { key: Key; chainId?: number; factory?: Address; recovery?: Uint8Array },
): KeyFile;
export declare function readKeyFile(text: string): KeyFile;
/** The account for viem's bundler client. `key` signs when the file holds no seed or names a second key. */
export declare function toAccount(client: Client, file: KeyFile, key?: Key): Promise<MLDSA44Account>;
/** The key file for the new key, to be saved first, and the calls that put it in use, for the present key to sign. */
export declare function replaceKey(
  client: Client, file: KeyFile, key: Key,
): Promise<{ file: KeyFile; calls: { to: Address; data: Hex }[] }>;
export declare function sponsoredFees(
  parameters: { bundlerClient: Client },
): Promise<{ maxFeePerGas: bigint; maxPriorityFeePerGas: bigint }>;
