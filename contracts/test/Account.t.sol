// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {Base, IMLDSAVerifier, MLDSA44Account, PackedUserOperation, Signer} from "./Base.sol";

/// Stands for a verifier that answers in a way the account must not take for a yes.
contract OddVerifier {
    bytes private answer;
    bool private fails;

    constructor(bytes memory answer_, bool fails_) {
        answer = answer_;
        fails = fails_;
    }

    fallback() external {
        bytes memory out = answer;
        bool failing = fails;
        assembly {
            if failing { revert(add(out, 32), mload(out)) }
            return(add(out, 32), mload(out))
        }
    }
}

/// Accepts everything, to keep the gas of the account's own steps apart from the verifier's.
contract NewVerifier is IMLDSAVerifier {
    function verify(address, bytes calldata, bytes calldata) external pure returns (bool) {
        return true;
    }
}

/// Uses every call it receives to call the account back.
contract Reentrant {
    MLDSA44Account private account;
    bytes private data;
    bool public entered;

    function aim(MLDSA44Account account_, bytes calldata data_) external {
        account = account_;
        data = data_;
    }

    receive() external payable {
        (entered,) = address(account).call(data);
    }
}

contract Refusing {
    error No(uint256 why);

    fallback() external payable {
        revert No(7);
    }
}

contract AccountTest is Base {
    address internal constant HOME = address(0xACC0);
    address internal constant FRIEND = address(0xF00D);

    // Real keys

    function test_operationWithRealSignature() public {
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), 0);
        PackedUserOperation memory op = _payFriend(HOME);
        op.signature = _stored("operation", ENTRY.getUserOpHash(op));
        _handle(op);
        require(FRIEND.balance == 1 ether && ENTRY.getNonce(address(account), 0) == 1);
    }

    function test_operationWithBothSchemes() public {
        MLDSA44Account account = _createAt(HOME, _signer(keyA, vm.addr(ECDSA_KEY)), 0);
        PackedUserOperation memory op = _payFriend(HOME);
        bytes32 hash = ENTRY.getUserOpHash(op);
        bytes memory mldsa = _stored("operation", hash);

        require(_validate(account, hash, mldsa) == 1, "ML-DSA alone");
        require(_validate(account, hash, _ecdsaSign(hash)) == 1, "ECDSA alone");
        require(_validate(account, hash, abi.encodePacked(mldsa, new bytes(65))) == 1, "zero ECDSA");
        require(_validate(account, hash, abi.encodePacked(mldsa, _ecdsaSign(~hash))) == 1, "ECDSA over another hash");
        require(_validate(account, hash, abi.encodePacked(_placeholder(), _ecdsaSign(hash))) == 1, "wrong ML-DSA");

        op.signature = abi.encodePacked(mldsa, _ecdsaSign(hash));
        _handle(op);
        require(FRIEND.balance == 1 ether);
    }

    function test_wrongSignatureAnswersOne() public {
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), 0);
        PackedUserOperation memory op = _payFriend(HOME);
        bytes32 hash = ENTRY.getUserOpHash(op);
        bytes memory signature = _stored("operation", hash);
        require(_validate(account, hash, signature) == 0, "right");
        require(_validate(account, bytes32(uint256(hash) ^ 1), signature) == 1, "other message");
        require(_validate(account, hash, "") == 1, "empty");
        require(_validate(account, hash, abi.encodePacked(signature, hex"00")) == 1, "one byte more");

        MLDSA44Account other = _createAt(address(0xACC1), _signer(keyB, address(0)), 0);
        require(_validate(other, hash, signature) == 1, "other key");

        op.signature = signature;
        op.callData = "";
        _expectFailedOp("AA24 signature error");
        _handle(op);
    }

    function testFuzz_changedByteIsRefused(uint256 at, uint8 change) public {
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), 0);
        bytes32 hash = ENTRY.getUserOpHash(_payFriend(HOME));
        bytes memory signature = _stored("operation", hash);
        at %= signature.length;
        if (change == 0) change = 1;
        signature[at] ^= bytes1(change);
        require(_validate(account, hash, signature) == 1);
    }

    /// Wallets estimate gas with this placeholder, so it has to cost what a signature costs.
    function test_placeholderCostsAsMuchAsASignature() public {
        bytes32 hash = ENTRY.getUserOpHash(_payFriend(HOME));
        bytes memory real = _stored("operation", hash);
        bytes memory fake = _placeholder();
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), 0);
        (uint256 used, uint256 estimated) = _compareGas("ML-DSA-44", account, hash, real, fake);
        account = _createAt(HOME, _signer(keyA, vm.addr(ECDSA_KEY)), 0);
        bytes memory tail = abi.encodePacked(bytes32(hex"55"), bytes32(hex"55"), hex"55");
        (uint256 usedBoth, uint256 estimatedBoth) = _compareGas(
            "ML-DSA-44 and ECDSA", account, hash, abi.encodePacked(real, _ecdsaSign(hash)), abi.encodePacked(fake, tail)
        );
        require(usedBoth - used < estimatedBoth - estimated + 200, "ECDSA is not estimated");
    }

    function _compareGas(string memory name, MLDSA44Account account, bytes32 hash, bytes memory real, bytes memory fake)
        private
        returns (uint256 used, uint256 estimated)
    {
        require(_validate(account, hash, fake) == 1); // both runs below find the same warm addresses
        uint256 start = gasleft();
        require(_validate(account, hash, real) == 0);
        used = start - gasleft();
        start = gasleft();
        require(_validate(account, hash, fake) == 1);
        estimated = start - gasleft();
        emit log_named_uint(string.concat(name, ", signature"), used);
        emit log_named_uint(string.concat(name, ", placeholder"), estimated);
        require(estimated * 100 >= used * 98 && estimated * 100 <= used * 102);
    }

    function test_messageSignature() public {
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), 0);
        bytes32 hash = keccak256("message");
        bytes memory signature = _stored("message", account.messageHash(hash));
        require(account.isValidSignature(hash, signature) == 0x1626ba7e);
        require(account.isValidSignature(~hash, signature) == 0xffffffff);
        require(account.isValidSignature(hash, "") == 0xffffffff);
        // An application that asks for a signature over an operation hash does not get an operation.
        require(_validate(account, hash, signature) == 1);
        // The same key in another account.
        require(
            _createAt(address(0xACC1), _signer(keyA, address(0)), 0).isValidSignature(hash, signature) == 0xffffffff
        );
        vm.chainId(1);
        require(account.isValidSignature(hash, signature) == 0xffffffff);
    }

    function test_replaceKeysWithRealSignatures() public {
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), 0);
        Signer memory next = _signer(keyB, address(0));
        bytes memory proof = _stored("proof", account.proofHash(next, 0));
        vm.prank(address(ENTRY));
        account.replaceKeys(next, 0, proof);

        PackedUserOperation memory op = _payFriend(HOME);
        bytes32 hash = ENTRY.getUserOpHash(op);
        op.signature = _stored("operation", hash);
        _expectFailedOp("AA24 signature error");
        _handle(op);
        op.signature = _stored("afterChange", hash);
        _handle(op);
        require(FRIEND.balance == 1 ether);
    }

    function test_recoverWithRealSignatures() public {
        Signer memory spare = _signer(keyB, address(0));
        MLDSA44Account account = _createAt(HOME, _signer(keyA, address(0)), _hash(spare));
        account.startRecovery(
            spare,
            _stored("approval", account.approvalHash(spare, 0)),
            spare,
            0,
            _stored("proof", account.proofHash(spare, 0))
        );
        vm.warp(block.timestamp + 2 days);
        account.finishRecovery(spare, 0);
        _assertSigner(account, spare);
    }

    // The key contract

    /// The verifier alone accepts a signature that nobody needed a secret for, if the key contract is not the
    /// expansion of a real key. The account holds the hash of the key contract's code and refuses.
    function test_forgedSignatureOverZeroKey() public {
        bytes32 hash = keccak256("anything");
        bytes memory forged = _openSign(hash);
        require(IMLDSAVerifier(VERIFIER).verify(openKey, abi.encodePacked(hash), forged), "verifier");

        bytes32 keyHash = keyA.codehash;
        vm.expectRevert(MLDSA44Account.BadKey.selector);
        factory.createAccount(openKey, keyHash, address(0), 0, 0);

        // The same after creation, if a chain ever allowed code to change.
        MLDSA44Account account = _create(_signer(keyA, address(0)), 0, 0);
        require(_validate(account, hash, forged) == 1);
        vm.etch(keyA, new bytes(20545));
        require(IMLDSAVerifier(VERIFIER).verify(keyA, abi.encodePacked(hash), forged));
        require(_validate(account, hash, forged) == 1, "account");
        vm.etch(keyA, "");
        require(_validate(account, hash, forged) == 1, "no key contract");
    }

    function test_oddVerifierAnswersAreRefused() public {
        bytes[5] memory answers =
            [bytes(""), abi.encode(uint256(2)), abi.encode(uint256(1), uint256(1)), hex"01", abi.encode(uint256(0))];
        for (uint256 i; i < 6; ++i) {
            Signer memory signer = _open();
            signer.verifier = address(new OddVerifier(i < 5 ? answers[i] : abi.encode(true), i == 5));
            require(_validate(_createAt(HOME, signer, 0), 0, _placeholder()) == 1);
        }
        Signer memory none = _open();
        none.verifier = address(0xdead);
        require(_validate(_createAt(HOME, none, 0), 0, _placeholder()) == 1, "no verifier");
    }

    /// Whoever sends the operation chooses the gas. Running out of it in the verifier must not count as a yes.
    function testFuzz_littleGasIsNeverAYes(uint256 limit) public {
        MLDSA44Account account = _create(_openBoth(), 0, 0);
        PackedUserOperation memory op;
        op.signature = abi.encodePacked(_openSign("other"), _ecdsaSign("operation"));
        vm.prank(address(ENTRY));
        (bool ok, bytes memory out) = address(account).call{gas: limit % 1_400_000}(
            abi.encodeCall(MLDSA44Account.validateUserOp, (op, "operation", 0))
        );
        require(!ok || abi.decode(out, (uint256)) == 1);
    }

    function test_secondFormOfEcdsaSignatureIsRefused() public {
        MLDSA44Account account = _create(_openBoth(), 0, 0);
        bytes32 hash = keccak256("operation");
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(ECDSA_KEY, _prefixed(hash));
        require(_validate(account, hash, abi.encodePacked(_openSign(hash), r, s, v)) == 0);
        uint256 order = 0xfffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141;
        bytes memory other = abi.encodePacked(_openSign(hash), r, order - uint256(s), v ^ 7);
        require(ecrecover(_prefixed(hash), v ^ 7, r, bytes32(order - uint256(s))) == vm.addr(ECDSA_KEY));
        require(_validate(account, hash, other) == 1);
    }

    // Calls

    function test_onlyEntryPointAndAccountCall() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        PackedUserOperation memory op;
        MLDSA44Account.Call[] memory calls = new MLDSA44Account.Call[](1);
        calls[0] = MLDSA44Account.Call(FRIEND, 1, "");
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.validateUserOp(op, 0, 1 ether);
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.execute(FRIEND, 1, "");
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.executeBatch(calls);
        Signer memory next = _open();
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.replaceKeys(next, 0, "");
        vm.expectRevert(MLDSA44Account.Unauthorized.selector);
        account.cancelRecovery();
    }

    function test_batch() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        MLDSA44Account.Call[] memory calls = new MLDSA44Account.Call[](2);
        calls[0] = MLDSA44Account.Call(FRIEND, 1 ether, "");
        calls[1] = MLDSA44Account.Call(address(account), 0, abi.encodeCall(MLDSA44Account.cancelRecovery, ()));
        _send(account, abi.encodeCall(MLDSA44Account.executeBatch, (calls)));
        require(FRIEND.balance == 1 ether && account.epoch() == 1);
    }

    function test_revertOfTheTargetIsPassedOn() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        address target = address(new Refusing());
        vm.prank(address(ENTRY));
        vm.expectRevert(abi.encodeWithSelector(Refusing.No.selector, 7));
        account.execute(target, 0, "");
    }

    function test_targetCannotCallBack() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        Reentrant target = new Reentrant();
        target.aim(account, abi.encodeCall(MLDSA44Account.execute, (address(target), 1 ether, "")));
        _send(account, abi.encodeCall(MLDSA44Account.execute, (address(target), 1 ether, "")));
        require(address(target).balance == 1 ether && !target.entered());
    }

    function test_receives() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        (bool ok,) = address(account).call{value: 1 ether, gas: 2300}("");
        require(ok && address(account).balance == 11 ether);
        uint256[] memory none;
        require(account.onERC721Received(FRIEND, FRIEND, 0, "") == 0x150b7a02);
        require(account.onERC1155Received(FRIEND, FRIEND, 0, 0, "") == 0xf23a6e61);
        require(account.onERC1155BatchReceived(FRIEND, FRIEND, none, none, "") == 0xbc197c81);
        require(account.supportsInterface(0x4e2312e0) && !account.supportsInterface(0xffffffff));
    }

    /// An account that cannot pay is the EntryPoint's to refuse; the account does not revert.
    function test_validationWithoutBalance() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        vm.deal(address(account), 0);
        PackedUserOperation memory op = _op(address(account), "");
        op.signature = _openSign(ENTRY.getUserOpHash(op));
        _expectFailedOp("AA21 didn't pay prefund");
        _handle(op);
    }

    // Change of keys

    function test_replaceKeysMovesToAnotherVerifier() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        Signer memory next = _signer(keyB, vm.addr(ECDSA_KEY));
        next.verifier = address(new NewVerifier());
        bytes memory proof = abi.encodePacked(_placeholder(), _ecdsaSign(account.proofHash(next, bytes32(uint256(5)))));
        _send(account, abi.encodeCall(MLDSA44Account.replaceKeys, (next, bytes32(uint256(5)), proof)));
        _assertSigner(account, next);
        require(account.recovery() == bytes32(uint256(5)) && account.epoch() == 1);
        require(address(account) == factory.accountAddress(openKey, openKey.codehash, address(0), 0, 0), "address");

        PackedUserOperation memory op = _payFriend(address(account));
        op.signature = abi.encodePacked(_placeholder(), _ecdsaSign(ENTRY.getUserOpHash(op)));
        _handle(op);
        require(FRIEND.balance == 1 ether);
    }

    function test_replaceKeysNeedsTheNewSigner() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        MLDSA44Account other = _create(_open(), 0, 1);
        Signer memory next = _openBoth();

        _refuseReplacement(account, next, 0, "");
        _refuseReplacement(account, next, 0, _openSign(account.proofHash(next, 0)));
        _refuseReplacement(account, next, 0, _bothSign(other.proofHash(next, 0)));
        _refuseReplacement(account, next, 0, _bothSign(account.approvalHash(next, 0)));
        bytes memory proof = _bothSign(account.proofHash(next, 0));
        _refuseReplacement(account, next, bytes32(uint256(1)), proof);
        vm.chainId(1);
        _refuseReplacement(account, next, 0, proof);
        vm.chainId(19480);
        _send(account, abi.encodeCall(MLDSA44Account.cancelRecovery, ()));
        _refuseReplacement(account, next, 0, proof);

        Signer memory absent = next;
        absent.key = address(0xdead);
        absent.keyHash = 0;
        _refuseReplacement(account, absent, 0, _bothSign(account.proofHash(absent, 0)));
    }

    function _refuseReplacement(MLDSA44Account account, Signer memory next, bytes32 recovery, bytes memory proof)
        private
    {
        vm.prank(address(ENTRY));
        vm.expectRevert(MLDSA44Account.BadSignature.selector);
        account.replaceKeys(next, recovery, proof);
    }

    /// Going back to a key does not bring back what it signed before.
    function test_oldMessagesStayVoidWhenAKeyReturns() public {
        MLDSA44Account account = _create(_open(), 0, 0);
        bytes memory signature = _openSign(account.messageHash("order"));
        require(account.isValidSignature("order", signature) == 0x1626ba7e);
        Signer memory next = _openBoth();
        bytes memory proof = _bothSign(account.proofHash(next, 0));
        _send(account, abi.encodeCall(MLDSA44Account.replaceKeys, (next, 0, proof)));
        Signer memory first = _open();
        proof = _openSign(account.proofHash(first, 0));
        _send(account, abi.encodeCall(MLDSA44Account.replaceKeys, (first, 0, proof)));
        require(account.isValidSignature("order", signature) == 0xffffffff);
    }

    function _payFriend(address sender) private view returns (PackedUserOperation memory) {
        return _op(sender, abi.encodeCall(MLDSA44Account.execute, (FRIEND, 1 ether, "")));
    }
}
