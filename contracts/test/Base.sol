// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {IEntryPoint, PackedUserOperation} from "../src/ERC4337.sol";
import {IMLDSAVerifier, MLDSA44Account, Signer} from "../src/MLDSA44Account.sol";
import {MLDSA44AccountFactory} from "../src/MLDSA44AccountFactory.sol";
import {EntryPoint, IEntryPointFull, SenderCreator} from "./EntryPoint.sol";
import {Vm} from "./Vm.sol";

/// The verifier and its helper with the bytecode they have on QMS, at their addresses there, and two ways to sign:
/// stored ML-DSA-44 signatures of two real keys, and an open key that anyone can sign for.
abstract contract Base {
    Vm internal constant vm = Vm(0x7109709ECfa91a80626fF3989D68f67F5b1DD12D);
    IEntryPointFull internal constant ENTRY = IEntryPointFull(0x0000000071727De22E5E9d8BAf0edAc6f37da032);
    address internal constant CREATOR = 0xEFC2c1444eBCC4Db75e7613d20C6a62fF67A167C;
    address internal constant VERIFIER = 0xDc1CcdcEbAff06356563a85489F329dda01bE18c;
    address internal constant HELPER = 0x642375fbAC5fb029c1D730eCe9c1BC2cc1225670;
    bytes32 internal constant VERIFIER_HASH = 0x478f3c15d746f22026973b8815915f45df5a1d04af056e0638ec6422e1dbc68a;
    uint256 internal constant ECDSA_KEY = 0xec;
    address payable internal constant BUNDLER = payable(address(0xb0b));

    MLDSA44AccountFactory internal factory;
    string internal fixtures;
    address internal openKey;
    address internal keyA;
    address internal keyB;

    event log_named_uint(string key, uint256 value);

    function setUp() public virtual {
        vm.chainId(19480);
        vm.warp(1_766_500_000);
        vm.etch(VERIFIER, vm.parseBytes(vm.readFile("test/testdata/verifier.hex")));
        vm.etch(HELPER, vm.parseBytes(vm.readFile("test/testdata/helper.hex")));
        _placeEntryPoint();
        fixtures = vm.readFile("test/testdata/signatures.json");
        factory = new MLDSA44AccountFactory(IEntryPoint(address(ENTRY)), VERIFIER, VERIFIER_HASH);
        openKey = factory.deployKey(new bytes(20545));
        keyA = factory.deployKey(vm.parseJsonBytes(fixtures, ".keys.a.code"));
        keyB = factory.deployKey(vm.parseJsonBytes(fixtures, ".keys.b.code"));
        vm.deal(address(this), 1000 ether);
    }

    function _placeEntryPoint() internal virtual {
        vm.etch(address(ENTRY), type(EntryPoint).runtimeCode);
        vm.etch(CREATOR, type(SenderCreator).runtimeCode);
    }

    // Signers and signatures

    function _signer(address key, address ecdsa) internal view returns (Signer memory) {
        return Signer(VERIFIER, key, key.codehash, ecdsa);
    }

    function _open() internal view returns (Signer memory) {
        return _signer(openKey, address(0));
    }

    function _openBoth() internal view returns (Signer memory) {
        return _signer(openKey, vm.addr(ECDSA_KEY));
    }

    /// Signs for the open key, from public data alone. Its key contract holds only zeros, so A, t1 and the hash of
    /// the public key are zero, z = 0 gives the commitment 0, and the challenge is a hash that anyone can compute.
    function _openSign(bytes32 hash) internal view returns (bytes memory) {
        bytes32 challenge = bytes32(_shake256(abi.encodePacked(_mu(hash), new bytes(768))));
        bytes memory z = hex"000002000800200080"; // four coefficients of 0, 18 bits each
        for (uint256 i; i < 8; ++i) {
            z = abi.encodePacked(z, z);
        }
        return abi.encodePacked(challenge, z, new bytes(84));
    }

    function _mu(bytes32 hash) private view returns (bytes memory mu) {
        mu = _shake256(abi.encodePacked(new bytes(66), hash));
        assembly {
            mstore(mu, 64)
        }
    }

    function _shake256(bytes memory data) private view returns (bytes memory out) {
        (, out) = HELPER.staticcall(data);
    }

    function _ecdsaSign(bytes32 hash) internal pure returns (bytes memory) {
        (uint8 v, bytes32 r, bytes32 s) = vm.sign(ECDSA_KEY, _prefixed(hash));
        return abi.encodePacked(r, s, v);
    }

    function _prefixed(bytes32 hash) internal pure returns (bytes32) {
        return keccak256(abi.encodePacked("\x19Ethereum Signed Message:\n32", hash));
    }

    function _bothSign(bytes32 hash) internal view returns (bytes memory) {
        return abi.encodePacked(_openSign(hash), _ecdsaSign(hash));
    }

    /// A signature of a real key from testdata/signatures.json, made for exactly this hash.
    function _stored(string memory name, bytes32 hash) internal view returns (bytes memory) {
        string memory entry = string.concat(".signatures.", name);
        bytes32 message = vm.parseJsonBytes32(fixtures, string.concat(entry, ".message"));
        require(message == hash, string.concat("signatures.json: ", name, " must sign ", vm.toString(hash)));
        return vm.parseJsonBytes(fixtures, string.concat(entry, ".signature"));
    }

    function _placeholder() internal pure returns (bytes memory out) {
        out = new bytes(2420);
        for (uint256 i; i < 2336; ++i) {
            out[i] = 0x55;
        }
    }

    // Accounts and operations

    function _create(Signer memory signer, bytes32 recovery, uint256 salt) internal returns (MLDSA44Account account) {
        account =
            MLDSA44Account(payable(factory.createAccount(signer.key, signer.keyHash, signer.ecdsa, recovery, salt)));
        vm.deal(address(account), 10 ether);
    }

    /// An account at a chosen address, so that the stored signatures do not depend on the compiled code.
    function _createAt(address at, Signer memory signer, bytes32 recovery) internal returns (MLDSA44Account) {
        vm.etch(at, abi.encodePacked(type(MLDSA44Account).creationCode, abi.encode(ENTRY, signer, recovery)));
        (bool ok, bytes memory code) = at.call("");
        require(ok, "constructor");
        vm.etch(at, code);
        vm.deal(at, 10 ether);
        return MLDSA44Account(payable(at));
    }

    function _op(address sender, bytes memory callData) internal view returns (PackedUserOperation memory op) {
        op.sender = sender;
        op.nonce = ENTRY.getNonce(sender, 0);
        op.callData = callData;
        op.accountGasLimits = _pack(8_000_000, 4_000_000);
        op.preVerificationGas = 100_000;
        op.gasFees = _pack(1, 1 gwei);
    }

    function _pack(uint128 high, uint128 low) internal pure returns (bytes32) {
        return bytes32(uint256(high) << 128 | low);
    }

    function _handle(PackedUserOperation memory op) internal {
        PackedUserOperation[] memory ops = new PackedUserOperation[](1);
        ops[0] = op;
        ENTRY.handleOps(ops, BUNDLER);
    }

    /// Signs with the open key and sends a call of the account to itself, which must succeed.
    function _send(MLDSA44Account account, bytes memory callData) internal {
        PackedUserOperation memory op = _op(address(account), callData);
        bytes32 hash = ENTRY.getUserOpHash(op);
        (,,, address ecdsa) = account.signer();
        op.signature = ecdsa == address(0) ? _openSign(hash) : _bothSign(hash);
        _handle(op);
    }

    function _expectFailedOp(string memory reason) internal {
        vm.expectRevert(abi.encodeWithSelector(EntryPoint.FailedOp.selector, 0, reason));
    }

    function _validate(MLDSA44Account account, bytes32 hash, bytes memory signature) internal returns (uint256) {
        PackedUserOperation memory op;
        op.signature = signature;
        vm.prank(address(ENTRY));
        return account.validateUserOp(op, hash, 0);
    }

    function _hash(Signer memory signer) internal pure returns (bytes32) {
        return keccak256(abi.encode(signer));
    }

    function _assertSigner(MLDSA44Account account, Signer memory expected) internal view {
        (address verifier, address key, bytes32 keyHash, address ecdsa) = account.signer();
        require(_hash(Signer(verifier, key, keyHash, ecdsa)) == _hash(expected), "signer");
    }
}
