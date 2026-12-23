// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {Base, MLDSA44Account, PackedUserOperation, Signer} from "./Base.sol";

contract RecoveryTest is Base {
    MLDSA44Account private account;
    Signer private spare;
    Signer private next;

    /// An account of the open key, a recovery signer of the open key with ECDSA, and a new signer.
    function setUp() public override {
        super.setUp();
        spare = _openBoth();
        next = _open();
        account = _create(_open(), _hash(spare), 0);
    }

    function test_recoverAfterTwoDays() public {
        _start(account, 0);
        require(account.readyAt() == block.timestamp + 2 days);
        vm.warp(block.timestamp + 2 days - 1);
        _refuseFinish(next, 0);
        vm.warp(block.timestamp + 1);
        _refuseFinish(spare, 0);
        _refuseFinish(next, bytes32(uint256(1)));
        account.finishRecovery(next, 0);
        _assertSigner(account, next);
        require(account.epoch() == 1 && account.pending() == 0 && account.recovery() == 0);
        _refuseFinish(next, 0);
    }

    /// The account of two schemes holds as long as one of them holds, so ML-DSA alone must not recover it.
    function test_twoSchemesAreNotRecoveredWithOne() public {
        MLDSA44Account both = _create(_openBoth(), _hash(spare), 1);
        bytes memory proof = _openSign(both.proofHash(next, 0));
        bytes memory approval = _openSign(both.approvalHash(next, 0));
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        both.startRecovery(spare, approval, next, 0, proof);
        Signer memory half = spare;
        half.ecdsa = address(0);
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        both.startRecovery(half, approval, next, 0, proof);

        // Not even if the owner chose such a recovery signer.
        both = _create(_openBoth(), _hash(half), 2);
        proof = _openSign(both.proofHash(next, 0));
        approval = _openSign(both.approvalHash(next, 0));
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        both.startRecovery(half, approval, next, 0, proof);
    }

    function test_startNeedsApprovalAndProof() public {
        bytes memory proof = _openSign(account.proofHash(next, 0));
        bytes memory approval = _bothSign(account.approvalHash(next, 0));
        bytes memory proofAsApproval = _bothSign(account.proofHash(next, 0));
        bytes memory approvalAsProof = _openSign(account.approvalHash(next, 0));
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, "", next, 0, proof);
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, proofAsApproval, next, 0, proof);
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, approval, next, 0, approvalAsProof);
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, approval, spare, 0, proof); // another new signer than the approved one
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, approval, next, bytes32(uint256(1)), proof);
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.startRecovery(next, approval, next, 0, proof); // not the recovery signer
        account.startRecovery(spare, approval, next, 0, proof);
    }

    function test_accountWithoutRecovery() public {
        MLDSA44Account closed = _create(_open(), 0, 1);
        Signer memory zero;
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        closed.startRecovery(zero, "", next, 0, "");
        vm.expectRevert(MLDSA44Account.NotReady.selector);
        closed.finishRecovery(zero, 0);
    }

    function test_approvalIsForOneAccountAndChain() public {
        MLDSA44Account other = _create(_open(), _hash(spare), 1);
        bytes memory proof = _prove(other, 0);
        bytes memory approval = _bothSign(account.approvalHash(next, 0));
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        other.startRecovery(spare, approval, next, 0, proof);
        vm.chainId(1);
        proof = _prove(account, 0);
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, approval, next, 0, proof);
    }

    /// Someone who sends the approval again must not push the end of the two days away.
    function test_approvalDoesNotStartTwice() public {
        (bytes memory approval, bytes memory proof) = _start(account, 0);
        uint48 readyAt = account.readyAt();
        vm.warp(block.timestamp + 1 days);
        vm.expectRevert(MLDSA44Account.RecoveryPending.selector);
        account.startRecovery(spare, approval, next, 0, proof);
        require(account.readyAt() == readyAt);
    }

    function test_cancel() public {
        (bytes memory approval,) = _start(account, 0);
        _send(account, abi.encodeCall(MLDSA44Account.cancelRecovery, ()));
        vm.warp(block.timestamp + 3 days);
        _refuseFinish(next, 0);
        bytes memory proof = _prove(account, 0);
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, approval, next, 0, proof);
        _start(account, 0); // the recovery signer can approve again
    }

    function test_cancelVoidsAnUnusedApproval() public {
        bytes memory approval = _bothSign(account.approvalHash(next, 0));
        _send(account, abi.encodeCall(MLDSA44Account.cancelRecovery, ()));
        bytes memory proof = _prove(account, 0);
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.startRecovery(spare, approval, next, 0, proof);
    }

    /// The answer to a stolen recovery signer is one operation. The thief cannot make its proof stale by starting
    /// in front of it, because only the owner raises the epoch.
    function test_ownerShutsOutAStolenRecoverySigner() public {
        Signer memory present = _open();
        bytes32 fresh = keccak256("another recovery signer");
        bytes memory proof = _openSign(account.proofHash(present, fresh));
        PackedUserOperation memory op =
            _op(address(account), abi.encodeCall(MLDSA44Account.replaceKeys, (present, fresh, proof)));
        op.signature = _openSign(ENTRY.getUserOpHash(op));

        next = _openBoth(); // the thief's
        _start(account, 0);
        _handle(op);

        require(account.pending() == 0 && account.recovery() == fresh);
        vm.warp(block.timestamp + 3 days);
        _refuseFinish(next, 0);
        bytes memory approval = _bothSign(account.approvalHash(next, 0));
        proof = _bothSign(account.proofHash(next, 0));
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.startRecovery(spare, approval, next, 0, proof);
    }

    /// Steps in any order, against a model of what may change: the signer changes only by the present signer or
    /// two days after a start that nobody cancelled.
    function testFuzz_anyOrder(uint256 steps) public {
        account = _create(_openBoth(), _hash(spare), 9);
        Signer memory present = _openBoth();
        uint256 epoch;
        uint256 ready;
        bool pending;
        for (; steps != 0; steps >>= 3) {
            uint256 step = steps & 7;
            if (step < 2) {
                if (account.recovery() == 0) continue;
                (bool started,) = address(account).call(_startCall(account, 0));
                require(started != pending, "start");
                if (started) (pending, ready) = (true, block.timestamp + 2 days);
            } else if (step == 2) {
                (bool ok,) = address(account).call(abi.encodeCall(MLDSA44Account.finishRecovery, (next, 0)));
                require(ok == (pending && block.timestamp >= ready), "finish");
                if (ok) (pending, present, epoch) = (false, next, epoch + 1);
            } else if (step == 3) {
                vm.prank(address(ENTRY));
                account.cancelRecovery();
                (pending, epoch) = (false, epoch + 1);
            } else if (step == 4) {
                Signer memory to = _openBoth();
                bytes memory proof = _bothSign(account.proofHash(to, _hash(spare)));
                vm.prank(address(ENTRY));
                account.replaceKeys(to, _hash(spare), proof);
                (pending, present, epoch) = (false, to, epoch + 1);
            } else {
                vm.warp(block.timestamp + (step - 4) * 20 hours);
            }
            _assertSigner(account, present);
            require(account.epoch() == epoch && (account.pending() != 0) == pending, "state");
        }
    }

    function _start(MLDSA44Account on, bytes32 recovery) private returns (bytes memory approval, bytes memory proof) {
        approval = _bothSign(on.approvalHash(next, recovery));
        proof = _prove(on, recovery);
        on.startRecovery(spare, approval, next, recovery, proof);
    }

    function _startCall(MLDSA44Account on, bytes32 recovery) private view returns (bytes memory) {
        bytes memory approval = _bothSign(on.approvalHash(next, recovery));
        return abi.encodeCall(MLDSA44Account.startRecovery, (spare, approval, next, recovery, _prove(on, recovery)));
    }

    function _prove(MLDSA44Account on, bytes32 recovery) private view returns (bytes memory) {
        bytes32 hash = on.proofHash(next, recovery);
        return next.ecdsa == address(0) ? _openSign(hash) : _bothSign(hash);
    }

    function _refuseFinish(Signer memory to, bytes32 recovery) private {
        vm.expectRevert(MLDSA44Account.NotReady.selector);
        account.finishRecovery(to, recovery);
    }
}
