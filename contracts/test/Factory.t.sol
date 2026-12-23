// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {IEntryPoint} from "../src/ERC4337.sol";
import {Base, MLDSA44Account, MLDSA44AccountFactory, PackedUserOperation, Signer} from "./Base.sol";

contract FactoryTest is Base {
    address internal constant ALICE = address(0xA11CE);

    function test_keyContractHoldsTheKey() public {
        bytes memory code = vm.parseJsonBytes(fixtures, ".keys.a.code");
        require(keccak256(keyA.code) == keccak256(code) && factory.deployed(keyA));
        // The value that an independent expansion of the seed 00 01 .. 1f gives.
        require(keyA.codehash == 0x82471dd36b224304267a561d4e07e431ec75a505c90309904a17f1705db0c209);
        require(factory.deployKey(code) == keyA, "again");
        (bool ok, bytes memory out) = keyA.call(code);
        require(ok && out.length == 0, "a key contract does nothing");
    }

    function test_onlyKeysOfTheRightForm() public {
        vm.expectRevert(MLDSA44AccountFactory.BadKey.selector);
        factory.deployKey(new bytes(20544));
        vm.expectRevert(MLDSA44AccountFactory.BadKey.selector);
        factory.deployKey(new bytes(20546));
        bytes memory code = new bytes(20545);
        code[0] = 0xff; // SELFDESTRUCT
        vm.expectRevert(MLDSA44AccountFactory.BadKey.selector);
        factory.deployKey(code);
        bytes32 hash = VERIFIER.codehash;
        vm.expectRevert(MLDSA44AccountFactory.BadKey.selector);
        factory.createAccount(VERIFIER, hash, address(0), 0, 0);
        vm.expectRevert(MLDSA44AccountFactory.BadKey.selector);
        factory.createAccount(address(0xdead), 0, address(0), 0, 0);
    }

    function test_bothRoutesGiveOneAddress() public {
        MLDSA44AccountFactory fresh = _freshFactory();
        bytes memory code = vm.parseJsonBytes(fixtures, ".keys.a.code");
        uint256 clean = vm.snapshotState();
        address first = fresh.createAccountWithKey(code, ALICE, "recovery", 7);
        require(fresh.createAccountWithKey(code, ALICE, "recovery", 7) == first, "one step again");

        vm.revertToState(clean);
        require(first.code.length == 0);
        address key = fresh.deployKey(code);
        require(fresh.createAccount(key, key.codehash, ALICE, "recovery", 7) == first, "two steps");
        require(fresh.createAccount(key, key.codehash, ALICE, "recovery", 7) == first, "two steps again");
        require(fresh.accountAddress(key, key.codehash, ALICE, "recovery", 7) == first, "address");

        MLDSA44Account account = MLDSA44Account(payable(first));
        _assertSigner(account, _signer(key, ALICE));
        require(account.recovery() == "recovery" && account.entryPoint() == address(ENTRY));
        require(first.code.length < 5500, "creation in one operation has to fit the validation gas of a bundler");
    }

    function testFuzz_everyArgumentIsInTheAddress(uint8 which, uint256 change) public view {
        if (change == 0) change = 1;
        which %= 6;
        address expected = factory.accountAddress(keyA, keyA.codehash, address(0), 0, 0);
        address other = factory.accountAddress(
            which == 0 ? address(uint160(keyA) ^ uint160(change | 1)) : keyA,
            which == 1 ? bytes32(uint256(keyA.codehash) ^ change) : keyA.codehash,
            which == 2 ? address(uint160(change | 1)) : address(0),
            which == 3 ? bytes32(change) : bytes32(0),
            which == 4 ? change : 0
        );
        require((other == expected) == (which == 5));
    }

    /// A key that was replaced on one network must not open the account on the next.
    function test_addressDependsOnTheChain() public {
        address here = factory.accountAddress(keyA, keyA.codehash, address(0), 0, 0);
        vm.chainId(1);
        require(factory.accountAddress(keyA, keyA.codehash, address(0), 0, 0) != here);
    }

    function test_verifierIsCheckedOnDeployment() public {
        vm.expectRevert(MLDSA44AccountFactory.BadVerifier.selector);
        new MLDSA44AccountFactory(IEntryPoint(address(ENTRY)), HELPER, VERIFIER_HASH);
    }

    function test_stake() public {
        factory.stake{value: 0.1 ether}();
        factory.stake{value: 0.2 ether}();
        (, bool staked, uint112 stake, uint32 delay, uint48 withdrawTime) = ENTRY.getDepositInfo(address(factory));
        require(staked && stake == 0.3 ether && delay == 1 days && withdrawTime == 0);
    }

    /// One operation publishes the key, creates the account and makes a call.
    function test_firstOperationBringsTheKey() public {
        MLDSA44AccountFactory fresh = _freshFactory();
        _handle(_firstOperation(fresh));
        require(ALICE.balance == 1 ether);
    }

    /// The same when somebody read the waiting operation and published its key first.
    function test_publishedKeyDoesNotStopTheFirstOperation() public {
        MLDSA44AccountFactory fresh = _freshFactory();
        PackedUserOperation memory op = _firstOperation(fresh);
        fresh.deployKey(new bytes(20545));
        _handle(op);
        require(ALICE.balance == 1 ether);
    }

    function _firstOperation(MLDSA44AccountFactory fresh) private returns (PackedUserOperation memory op) {
        bytes memory code = new bytes(20545);
        uint256 clean = vm.snapshotState();
        address sender = fresh.createAccountWithKey(code, address(0), 0, 0);
        vm.revertToState(clean);
        vm.deal(sender, 2 ether);
        op = _op(sender, abi.encodeCall(MLDSA44Account.execute, (ALICE, 1 ether, "")));
        op.initCode = abi.encodePacked(
            fresh, abi.encodeCall(MLDSA44AccountFactory.createAccountWithKey, (code, address(0), 0, 0))
        );
        op.signature = _openSign(ENTRY.getUserOpHash(op));
    }

    function _freshFactory() private returns (MLDSA44AccountFactory) {
        return new MLDSA44AccountFactory(IEntryPoint(address(ENTRY)), VERIFIER, VERIFIER_HASH);
    }

    /// Whoever creates the account first creates the owner's account.
    function test_accountCreatedByAnother() public {
        bytes32 keyHash = keyA.codehash;
        address expected = factory.accountAddress(keyA, keyHash, ALICE, 0, 0);
        vm.prank(address(0xbad));
        require(factory.createAccount(keyA, keyHash, ALICE, 0, 0) == expected);
        _assertSigner(MLDSA44Account(payable(expected)), _signer(keyA, ALICE));
    }
}
