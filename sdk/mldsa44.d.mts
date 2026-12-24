import type { Address, Chain, Client, Hash, Hex } from 'viem';
import type { entryPoint07Abi, SmartAccount, SmartAccountImplementation } from 'viem/account-abstraction';

/** An ML-DSA-44 key. `sign` signs the message itself, with an empty context. */
export interface Key {
  publicKey: Uint8Array;
  sign(message: Uint8Array): Uint8Array | Promise<Uint8Array>;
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
export declare function keyFile(
  options: { key: Key; chainId?: number; factory?: Address; recovery?: Hash },
): KeyFile;
export declare function readKeyFile(text: string): KeyFile;
export declare function toAccount(client: Client, file: KeyFile, key?: Key): Promise<MLDSA44Account>;
export declare function replaceKey(
  client: Client, file: KeyFile, key: Key,
): Promise<{ file: KeyFile; calls: { to: Address; data: Hex }[] }>;
export declare function sponsoredFees(
  parameters: { bundlerClient: Client },
): Promise<{ maxFeePerGas: bigint; maxPriorityFeePerGas: bigint }>;
