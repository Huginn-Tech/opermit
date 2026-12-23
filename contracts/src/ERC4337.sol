// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

/// A user operation as the EntryPoint v0.7 passes it to accounts and paymasters.
struct PackedUserOperation {
    address sender;
    uint256 nonce;
    bytes initCode;
    bytes callData;
    bytes32 accountGasLimits; // verificationGasLimit, callGasLimit
    uint256 preVerificationGas;
    bytes32 gasFees; // maxPriorityFeePerGas, maxFeePerGas
    bytes paymasterAndData;
    bytes signature;
}

/// The two functions of the EntryPoint that the factory and the paymaster call.
interface IEntryPoint {
    function addStake(uint32 unstakeDelay) external payable;
    function withdrawTo(address payable to, uint256 amount) external;
}
