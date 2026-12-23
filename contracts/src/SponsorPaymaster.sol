// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {IEntryPoint, PackedUserOperation} from "./ERC4337.sol";

/// An ERC-4337 v0.7 paymaster that pays for the operations its signer approved, from its deposit in the EntryPoint.
///
/// paymasterAndData is this address, the two gas limits (16 bytes each), the last second of the approval (6 bytes)
/// and the ECDSA signature r, s, v over `approvalHash` with the prefix of personal_sign. The nonce of the operation
/// makes an approval good for one use. There is no storage and no postOp.
contract SponsorPaymaster {
    IEntryPoint public immutable entryPoint;
    address public immutable signer;
    address public immutable owner;

    error Unauthorized();
    error BadSigner();

    constructor(IEntryPoint entryPoint_, address signer_, address owner_) {
        if (signer_ == address(0)) revert BadSigner(); // what ecrecover answers to an invalid signature
        entryPoint = entryPoint_;
        signer = signer_;
        owner = owner_;
    }

    /// Answers a wrong signature with 1 in the lowest bit instead of a revert, so that gas can be estimated.
    function validatePaymasterUserOp(PackedUserOperation calldata op, bytes32, uint256)
        external
        view
        returns (bytes memory context, uint256 validationData)
    {
        if (msg.sender != address(entryPoint)) revert Unauthorized();
        bytes calldata data = op.paymasterAndData;
        bytes32 digest = keccak256(abi.encodePacked("\x19Ethereum Signed Message:\n32", approvalHash(op)));
        address by = ecrecover(digest, uint8(data[122]), bytes32(data[58:90]), bytes32(data[90:122]));
        uint48 validUntil = uint48(bytes6(data[52:58]));
        // The EntryPoint reads an end of 0 as no end.
        uint256 failed = by == signer && validUntil != 0 && data.length == 123 ? 0 : 1;
        return ("", failed | uint256(validUntil) << 160);
    }

    /// Covers every field of the operation except the signature of the account, which is made after the approval.
    /// The first 58 bytes of paymasterAndData are this address, the gas limits and the expiry.
    function approvalHash(PackedUserOperation calldata op) public view returns (bytes32) {
        return keccak256(
            abi.encode(
                block.chainid,
                op.sender,
                op.nonce,
                keccak256(op.initCode),
                keccak256(op.callData),
                op.accountGasLimits,
                op.preVerificationGas,
                op.gasFees,
                keccak256(op.paymasterAndData[:58])
            )
        );
    }

    function withdraw(address payable to, uint256 amount) external {
        if (msg.sender != owner) revert Unauthorized();
        entryPoint.withdrawTo(to, amount);
    }
}
