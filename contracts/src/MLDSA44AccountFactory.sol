// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {IEntryPoint} from "./ERC4337.sol";
import {MLDSA44Account, Signer} from "./MLDSA44Account.sol";

/// Creates MLDSA44Account contracts and the key contracts they use.
///
/// The address of an account commits to the EntryPoint, the verifier, the expanded key, the ECDSA key, the
/// recovery hash, the salt and the chain, so it can receive funds before it exists and nobody can create it
/// with other keys.
contract MLDSA44AccountFactory {
    uint256 private constant KEY_SIZE = 20545;

    IEntryPoint public immutable entryPoint;
    address public immutable verifier;

    /// Key contracts of this factory. ERC-7562 forbids an operation to look at an address without code, but a
    /// staked factory may read its own storage. Without this, anyone could publish the key of a waiting
    /// operation first and make its CREATE2 burn all gas.
    mapping(address key => bool) public deployed;

    event KeyDeployed(address indexed key, bytes32 keyHash);
    event AccountCreated(address indexed account, address indexed key, address indexed ecdsa, bytes32 recovery);

    error BadVerifier();
    error BadKey();

    /// `verifierHash` keeps this factory's address from existing on a network where other code sits at `verifier_`.
    constructor(IEntryPoint entryPoint_, address verifier_, bytes32 verifierHash) {
        if (verifier_.codehash != verifierHash) revert BadVerifier();
        entryPoint = entryPoint_;
        verifier = verifier_;
    }

    /// Stores an expanded ML-DSA-44 public key as the code of a contract. The same key gets the same address.
    function deployKey(bytes calldata code) public returns (address key) {
        // The zero byte in front is STOP: a key contract can do nothing when called.
        if (code.length != KEY_SIZE || code[0] != 0) revert BadKey();
        // PUSH2 20545, DUP1, PUSH1 10, RETURNDATASIZE, CODECOPY, RETURNDATASIZE, RETURN
        bytes memory init = abi.encodePacked(hex"61504180600a3d393df3", code);
        key = _address(0, keccak256(init));
        if (!deployed[key]) {
            deployed[key] = true;
            assembly ("memory-safe") {
                key := create2(0, add(init, 32), mload(init), 0)
            }
            if (key == address(0)) revert BadKey();
            emit KeyDeployed(key, key.codehash);
        }
    }

    /// Creates an account for a key contract that exists. Returns the address if the account exists already.
    function createAccount(address key, bytes32 keyHash, address ecdsa, bytes32 recovery, uint256 salt)
        public
        returns (address account)
    {
        account = accountAddress(key, keyHash, ecdsa, recovery, salt);
        if (account.code.length == 0) {
            if (key.code.length != KEY_SIZE) revert BadKey();
            new MLDSA44Account{salt: _salt(salt)}(address(entryPoint), Signer(verifier, key, keyHash, ecdsa), recovery);
            emit AccountCreated(account, key, ecdsa, recovery);
        }
    }

    /// Both steps in one call, for an account whose first operation brings its key. Gives the same address.
    function createAccountWithKey(bytes calldata code, address ecdsa, bytes32 recovery, uint256 salt)
        external
        returns (address)
    {
        return createAccount(deployKey(code), keccak256(code), ecdsa, recovery, salt);
    }

    function accountAddress(address key, bytes32 keyHash, address ecdsa, bytes32 recovery, uint256 salt)
        public
        view
        returns (address)
    {
        bytes memory arguments = abi.encode(entryPoint, Signer(verifier, key, keyHash, ecdsa), recovery);
        return _address(_salt(salt), keccak256(abi.encodePacked(type(MLDSA44Account).creationCode, arguments)));
    }

    /// Adds to the stake that ERC-7562 asks of a factory with two CREATE2 in one operation. It stays locked.
    function stake() external payable {
        entryPoint.addStake{value: msg.value}(1 days);
    }

    /// A key replaced on one network must not control the account of the same address on another.
    function _salt(uint256 salt) private view returns (bytes32) {
        return keccak256(abi.encode(block.chainid, salt));
    }

    function _address(bytes32 salt, bytes32 initHash) private view returns (address) {
        return address(uint160(uint256(keccak256(abi.encodePacked(bytes1(0xff), address(this), salt, initHash)))));
    }
}
