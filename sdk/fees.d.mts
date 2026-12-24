import type { Chain, Client } from 'viem';

export declare const qms: Chain;
export declare function sponsoredFees(
  parameters: { bundlerClient: Client },
): Promise<{ maxFeePerGas: bigint; maxPriorityFeePerGas: bigint }>;
