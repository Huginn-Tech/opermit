// What a viem or permissionless client of any account needs to use Opermit: the chain and the sponsored price.
// From https://github.com/Huginn-Tech/opermit. Apache-2.0.
import { defineChain } from 'viem';
import { getBlock } from 'viem/actions';

export const qms = defineChain({
  id: 19480,
  name: 'QMS Testnet',
  nativeCurrency: { name: 'QMS', symbol: 'QMS', decimals: 18 },
  rpcUrls: { default: { http: ['https://rpc.testnet.qms.finance'] } },
});

/** The price Opermit's paymaster pays, for `userOperation.estimateFeesPerGas` of a bundler client. */
export async function sponsoredFees({ bundlerClient }) {
  const { baseFeePerGas } = await getBlock(bundlerClient.client);
  return { maxFeePerGas: baseFeePerGas * 3n / 2n + 1n, maxPriorityFeePerGas: 1n };
}
