// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {PackedUserOperation} from "../src/ERC4337.sol";

interface IEntryPointFull {
    function handleOps(PackedUserOperation[] calldata ops, address payable beneficiary) external;
    function getUserOpHash(PackedUserOperation calldata op) external view returns (bytes32);
    function getNonce(address sender, uint192 key) external view returns (uint256);
    function balanceOf(address account) external view returns (uint256);
    function depositTo(address account) external payable;
    function getDepositInfo(address account)
        external
        view
        returns (uint256 deposit, bool staked, uint112 stake, uint32 unstakeDelay, uint48 withdrawTime);
}

interface IAccount {
    function validateUserOp(PackedUserOperation calldata op, bytes32 opHash, uint256 missingFunds)
        external
        returns (uint256);
}

interface IPaymaster {
    function validatePaymasterUserOp(PackedUserOperation calldata op, bytes32 opHash, uint256 maxCost)
        external
        returns (bytes memory, uint256);
}

/// Calls the factory from another address than the EntryPoint's, as ERC-4337 asks.
contract SenderCreator {
    function createSender(bytes calldata initCode) external returns (address sender) {
        (bool ok, bytes memory out) = address(bytes20(initCode[:20])).call(initCode[20:]);
        if (ok) sender = abi.decode(out, (address));
    }
}

/// The part of ERC-4337 v0.7 that accounts, factories and paymasters meet, written from the standard.
/// It charges the full gas limits and refunds nothing.
contract EntryPoint is IEntryPointFull {
    struct Deposit {
        uint256 amount;
        uint112 stake;
        uint32 unstakeDelay;
    }

    SenderCreator public constant CREATOR = SenderCreator(0xEFC2c1444eBCC4Db75e7613d20C6a62fF67A167C);

    mapping(address => Deposit) private deposits;
    mapping(address => mapping(uint192 => uint256)) private sequence;

    event UserOperationEvent(
        bytes32 indexed userOpHash,
        address indexed sender,
        address indexed paymaster,
        uint256 nonce,
        bool success,
        uint256 actualGasCost,
        uint256 actualGasUsed
    );

    error FailedOp(uint256 opIndex, string reason);

    function handleOps(PackedUserOperation[] calldata ops, address payable beneficiary) external {
        uint256 total;
        for (uint256 i; i < ops.length; ++i) {
            total += _validate(i, ops[i]);
        }
        for (uint256 i; i < ops.length; ++i) {
            PackedUserOperation calldata op = ops[i];
            (bool ok,) = op.sender.call{gas: uint128(uint256(op.accountGasLimits))}(op.callData);
            address payer = op.paymasterAndData.length == 0 ? address(0) : address(bytes20(op.paymasterAndData[:20]));
            emit UserOperationEvent(getUserOpHash(op), op.sender, payer, op.nonce, ok, 0, 0);
        }
        (bool paid,) = beneficiary.call{value: total}("");
        require(paid);
    }

    function _validate(uint256 i, PackedUserOperation calldata op) private returns (uint256 cost) {
        bytes32 opHash = getUserOpHash(op);
        uint256 verificationGas = uint256(op.accountGasLimits) >> 128;
        uint256 gasLimits = verificationGas + uint128(uint256(op.accountGasLimits)) + op.preVerificationGas;
        if (op.paymasterAndData.length != 0) {
            gasLimits += uint128(bytes16(op.paymasterAndData[20:36])) + uint128(bytes16(op.paymasterAndData[36:52]));
        }
        cost = gasLimits * uint128(uint256(op.gasFees));

        if (op.initCode.length != 0) {
            if (op.sender.code.length != 0) revert FailedOp(i, "AA10 sender already constructed");
            address created = CREATOR.createSender{gas: verificationGas}(op.initCode);
            if (created == address(0)) revert FailedOp(i, "AA13 initCode failed or OOG");
            if (created != op.sender) revert FailedOp(i, "AA14 initCode must return sender");
        }
        bool sponsored = op.paymasterAndData.length != 0;
        uint256 balance = deposits[op.sender].amount;
        uint256 missing = sponsored || balance > cost ? 0 : cost - balance;
        uint256 answer = IAccount(op.sender).validateUserOp{gas: verificationGas}(op, opHash, missing);
        if (!sponsored) {
            if (deposits[op.sender].amount < cost) revert FailedOp(i, "AA21 didn't pay prefund");
            deposits[op.sender].amount -= cost;
        }
        if (sequence[op.sender][uint192(op.nonce >> 64)]++ != uint64(op.nonce)) {
            revert FailedOp(i, "AA25 invalid account nonce");
        }
        if (uint160(answer) != 0) revert FailedOp(i, "AA24 signature error");
        if (sponsored) _validatePaymaster(i, op, opHash, cost);
    }

    function _validatePaymaster(uint256 i, PackedUserOperation calldata op, bytes32 opHash, uint256 cost) private {
        address paymaster = address(bytes20(op.paymasterAndData[:20]));
        if (deposits[paymaster].amount < cost) revert FailedOp(i, "AA31 paymaster deposit too low");
        deposits[paymaster].amount -= cost;
        uint256 gasLimit = uint128(bytes16(op.paymasterAndData[20:36]));
        (, uint256 answer) = IPaymaster(paymaster).validatePaymasterUserOp{gas: gasLimit}(op, opHash, cost);
        if (uint160(answer) != 0) revert FailedOp(i, "AA34 signature error");
        uint48 validUntil = uint48(answer >> 160);
        if ((validUntil != 0 && block.timestamp > validUntil) || block.timestamp < answer >> 208) {
            revert FailedOp(i, "AA32 paymaster expired or not due");
        }
    }

    function getUserOpHash(PackedUserOperation calldata op) public view returns (bytes32) {
        bytes32 fields = keccak256(
            abi.encode(
                op.sender,
                op.nonce,
                keccak256(op.initCode),
                keccak256(op.callData),
                op.accountGasLimits,
                op.preVerificationGas,
                op.gasFees,
                keccak256(op.paymasterAndData)
            )
        );
        return keccak256(abi.encode(fields, address(this), block.chainid));
    }

    function getNonce(address sender, uint192 key) external view returns (uint256) {
        return uint256(key) << 64 | sequence[sender][key];
    }

    function balanceOf(address account) external view returns (uint256) {
        return deposits[account].amount;
    }

    function depositTo(address account) public payable {
        deposits[account].amount += msg.value;
    }

    receive() external payable {
        depositTo(msg.sender);
    }

    function addStake(uint32 unstakeDelay) external payable {
        Deposit storage d = deposits[msg.sender];
        require(unstakeDelay != 0 && unstakeDelay >= d.unstakeDelay);
        d.unstakeDelay = unstakeDelay;
        d.stake += uint112(msg.value);
    }

    function getDepositInfo(address account) external view returns (uint256, bool, uint112, uint32, uint48) {
        Deposit storage d = deposits[account];
        return (d.amount, d.stake != 0, d.stake, d.unstakeDelay, 0);
    }

    function withdrawTo(address payable to, uint256 amount) external {
        deposits[msg.sender].amount -= amount;
        (bool ok,) = to.call{value: amount}("");
        require(ok);
    }
}
