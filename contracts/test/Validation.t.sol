// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {IEntryPoint} from "../src/ERC4337.sol";
import {SponsorPaymaster} from "../src/SponsorPaymaster.sol";
import {Base, MLDSA44Account, MLDSA44AccountFactory, PackedUserOperation, Signer} from "./Base.sol";
import {DebugStep} from "./Vm.sol";

/// ERC-7562 for our own code: opcodes and storage of the factory, the account and the paymaster while an operation
/// is validated. The verifier is replaced by one that accepts everything, since its steps are not ours.
/// The recording of steps needs `forge test` with -vvv, which foundry.toml sets; -vv turns it off.
contract ValidationTest is Base {
    address internal constant TARGET = address(0xF00D);
    uint256 private creations;
    address private sender;
    address private key; // of an operation that brings it

    function test_laterOperation() public {
        MLDSA44Account account = _create(_openBoth(), 0, 0);
        _silenceVerifier();
        PackedUserOperation memory op = _op(address(account), "");
        op.signature = _bothSign(0);
        vm.record();
        vm.startDebugTraceRecording();
        vm.prank(address(ENTRY));
        account.validateUserOp(op, 0, 1);
        _checkOpcodes(vm.stopAndReturnDebugTraceRecording(), address(account));
        require(creations == 0);
        (, bytes32[] memory writes) = vm.accesses(address(account));
        require(writes.length == 0);
    }

    function test_creationInTwoSteps() public {
        _silenceVerifier();
        vm.record();
        vm.startDebugTraceRecording();
        sender = factory.createAccount(keyA, keyA.codehash, address(0), 0, 5);
        _checkOpcodes(vm.stopAndReturnDebugTraceRecording(), address(factory));
        require(creations == 1);
        (bytes32[] memory reads,) = vm.accesses(address(factory));
        require(reads.length == 0, "an unstaked factory has no storage");
    }

    /// Two CREATE2 and a slot of its own: what a staked factory may do.
    function test_creationInOneStep() public {
        bytes memory code = new bytes(20545);
        MLDSA44AccountFactory fresh = new MLDSA44AccountFactory(IEntryPoint(address(ENTRY)), VERIFIER, VERIFIER_HASH);
        vm.startDebugTraceRecording();
        sender = fresh.createAccountWithKey(code, address(0), 0, 5);
        (, key,,) = MLDSA44Account(payable(sender)).signer();
        _checkOpcodes(vm.stopAndReturnDebugTraceRecording(), address(fresh));
        require(creations == 2);
    }

    function test_paymaster() public {
        SponsorPaymaster paymaster = new SponsorPaymaster(IEntryPoint(address(ENTRY)), address(1), address(1));
        PackedUserOperation memory op = _op(TARGET, "");
        op.paymasterAndData = abi.encodePacked(paymaster, new bytes(103));
        vm.record();
        vm.startDebugTraceRecording();
        vm.prank(address(ENTRY));
        paymaster.validatePaymasterUserOp(op, 0, 0);
        _checkOpcodes(vm.stopAndReturnDebugTraceRecording(), address(paymaster));
        (bytes32[] memory reads,) = vm.accesses(address(paymaster));
        require(reads.length == 0);
    }

    function _checkOpcodes(DebugStep[] memory steps, address required) private {
        bool seen;
        for (uint256 i; i < steps.length; ++i) {
            address at = steps[i].contractAddr;
            if (at == address(this) || at == address(vm)) continue;
            if (at == required) seen = true;
            uint8 op = steps[i].opcode;
            // ORIGIN, GASPRICE, BLOCKHASH to GASLIMIT, SELFBALANCE, BASEFEE to BLOBBASEFEE, BALANCE,
            // TLOAD and TSTORE, CREATE, INVALID, SELFDESTRUCT
            bool blocked = op == 0x32 || op == 0x3a || (op >= 0x40 && op <= 0x45) || (op >= 0x47 && op <= 0x4a)
                || op == 0x31 || op == 0x5c || op == 0x5d || op == 0xf0 || op >= 0xfe;
            require(!blocked, "blocked opcode");
            if (op == 0xf5) ++creations;
            if (op == 0x3b || op == 0x3c || op == 0x3f) {
                // OP-041: only the sender may be looked at while it has no code.
                address target = address(uint160(steps[i].stack[0]));
                require(target == sender || (target.code.length != 0 && (target != key || creations != 0)), "no code");
            }
            if (op == 0x5a) {
                uint8 next = steps[i + 1].opcode;
                require(next == 0xf1 || next == 0xf4 || next == 0xfa, "GAS without a call");
            }
        }
        require(seen, "nothing recorded");
    }

    function _silenceVerifier() private {
        // PUSH1 1, PUSH0, MSTORE, PUSH1 32, PUSH0, RETURN
        vm.etch(VERIFIER, hex"60015f5260205ff3");
    }
}
