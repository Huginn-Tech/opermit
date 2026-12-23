// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {IEntryPoint} from "../src/ERC4337.sol";
import {SponsorPaymaster} from "../src/SponsorPaymaster.sol";
import {Base, MLDSA44Account, PackedUserOperation} from "./Base.sol";

contract PaymasterTest is Base {
    address internal constant OWNER = address(0x0113);
    uint256 internal constant APPROVER = 0xa99;

    SponsorPaymaster private paymaster;
    MLDSA44Account private account;

    function setUp() public override {
        super.setUp();
        paymaster = new SponsorPaymaster(IEntryPoint(address(ENTRY)), vm.addr(APPROVER), OWNER);
        ENTRY.depositTo{value: 1 ether}(address(paymaster));
        account = _create(_open(), 0, 0);
        vm.deal(address(account), 0);
    }

    function test_paysForAnAccountWithoutBalance() public {
        _handle(_signed(_approved(uint48(block.timestamp))));
        require(address(account).balance == 0 && ENTRY.balanceOf(address(paymaster)) < 1 ether);
        require(ENTRY.balanceOf(address(account)) == 0);
    }

    function test_approvalIsGoodOnce() public {
        PackedUserOperation memory op = _signed(_approved(uint48(block.timestamp + 40 minutes)));
        _handle(op);
        _expectFailedOp("AA25 invalid account nonce");
        _handle(op);
        op.nonce++;
        op.signature = _openSign(ENTRY.getUserOpHash(op));
        _expectFailedOp("AA34 signature error");
        _handle(op);
    }

    function test_approvalEnds() public {
        PackedUserOperation memory op = _signed(_approved(uint48(block.timestamp + 40 minutes)));
        vm.warp(block.timestamp + 40 minutes + 1);
        _expectFailedOp("AA32 paymaster expired or not due");
        _handle(op);
        require(!_accepts(_approved(0)), "no end");
    }

    /// Whatever changes after the approval, the paymaster does not pay.
    function testFuzz_approvalCoversEveryField(uint256 change) public {
        if (change == 0) change = 1;
        uint48 validUntil = uint48(block.timestamp + 40 minutes);
        for (uint256 which; which < 9; ++which) {
            PackedUserOperation memory op = _approved(validUntil);
            if (which == 0) op.sender = address(uint160(op.sender) ^ uint160(change | 1));
            if (which == 1) op.nonce ^= change;
            if (which == 2) op.initCode = abi.encodePacked(change);
            if (which == 3) op.callData = abi.encodePacked(change);
            if (which == 4) op.accountGasLimits ^= bytes32(change);
            if (which == 5) op.preVerificationGas ^= change;
            if (which == 6) op.gasFees ^= bytes32(change);
            if (which == 7) op.paymasterAndData = abi.encodePacked(op.paymasterAndData, change);
            if (which == 8) vm.chainId(1);
            require(!_accepts(op));
        }
    }

    function test_approvalCoversEveryByteOfThePaymasterData() public {
        PackedUserOperation memory op = _approved(uint48(block.timestamp + 40 minutes));
        for (uint256 i; i < 123; ++i) {
            op.paymasterAndData[i] ^= 0x01;
            require(!_accepts(op));
            op.paymasterAndData[i] ^= 0x01;
        }
        require(_accepts(op));
    }

    function test_accountSignsAfterTheApproval() public {
        PackedUserOperation memory op = _approved(uint48(block.timestamp + 40 minutes));
        op.signature = "any";
        require(_accepts(op));
    }

    function test_approvalOfAnotherPaymaster() public {
        SponsorPaymaster second = new SponsorPaymaster(IEntryPoint(address(ENTRY)), vm.addr(APPROVER), OWNER);
        PackedUserOperation memory op = _approved(uint48(block.timestamp + 40 minutes));
        vm.prank(address(ENTRY));
        (, uint256 answer) = second.validatePaymasterUserOp(op, 0, 0);
        require(uint160(answer) == 0); // the same bytes: the EntryPoint would have called the first
        for (uint256 i; i < 20; ++i) {
            op.paymasterAndData[i] = bytes20(address(second))[i];
        }
        vm.prank(address(ENTRY));
        (, answer) = second.validatePaymasterUserOp(op, 0, 0);
        require(uint160(answer) == 1);
    }

    function test_onlyEntryPointAsks() public {
        PackedUserOperation memory op = _approved(0);
        vm.expectRevert(SponsorPaymaster.Unauthorized.selector);
        paymaster.validatePaymasterUserOp(op, 0, 0);
    }

    function test_onlyOwnerWithdraws() public {
        vm.expectRevert(SponsorPaymaster.Unauthorized.selector);
        paymaster.withdraw(payable(address(this)), 1);
        vm.prank(OWNER);
        paymaster.withdraw(payable(OWNER), 1 ether);
        require(OWNER.balance == 1 ether && ENTRY.balanceOf(address(paymaster)) == 0);
    }

    function test_needsASigner() public {
        vm.expectRevert(SponsorPaymaster.BadSigner.selector);
        new SponsorPaymaster(IEntryPoint(address(ENTRY)), address(0), OWNER);
    }

    function _accepts(PackedUserOperation memory op) private returns (bool) {
        vm.prank(address(ENTRY));
        (bytes memory context, uint256 answer) = paymaster.validatePaymasterUserOp(op, 0, 0);
        require(context.length == 0);
        return uint160(answer) == 0;
    }

    function _approved(uint48 validUntil) private view returns (PackedUserOperation memory op) {
        op = _op(address(account), "");
        op.callData = abi.encodeCall(MLDSA44Account.execute, (address(0xF00D), 0, ""));
        op.paymasterAndData = abi.encodePacked(paymaster, _pack(100_000, 0), validUntil);
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(APPROVER, _prefixed(paymaster.approvalHash(op)));
        op.paymasterAndData = abi.encodePacked(op.paymasterAndData, r, s, v);
    }

    function _signed(PackedUserOperation memory op) private view returns (PackedUserOperation memory) {
        op.signature = _openSign(ENTRY.getUserOpHash(op));
        return op;
    }
}
