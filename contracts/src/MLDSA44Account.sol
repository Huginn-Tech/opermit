// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {PackedUserOperation} from "./ERC4337.sol";

interface IMLDSAVerifier {
    function verify(address key, bytes calldata message, bytes calldata signature) external view returns (bool);
}

/// Who controls an account: an ML-DSA-44 key and, if `ecdsa` is set, an ECDSA key that must sign as well.
struct Signer {
    address verifier;
    address key; // contract whose code is the expanded ML-DSA-44 public key
    bytes32 keyHash; // its code hash
    address ecdsa;
}

/// An ERC-4337 v0.7 account controlled by an ML-DSA-44 key (FIPS 204), alone or together with an ECDSA key.
///
/// A signature is the 2,420 bytes of ML-DSA-44 over a 32-byte hash, as a raw message with an empty context.
/// If `ecdsa` is set, 65 bytes r, s, v follow: ECDSA over the same hash with the prefix of personal_sign.
/// The hash is the operation hash, `messageHash`, `proofHash` or `approvalHash`.
///
/// The account binds a key, it does not judge it. A key contract can be made so that anyone can sign for it, so
/// whoever creates an account or accepts a signer expands the key and compares `keyHash`.
contract MLDSA44Account {
    struct Call {
        address target;
        uint256 value;
        bytes data;
    }

    uint256 public constant DELAY = 2 days;

    uint256 private constant MLDSA_SIZE = 2420;
    uint256 private constant HALF_ORDER = 0x7fffffffffffffffffffffffffffffff5d576e7357a4501ddfe92f46681b20a0;
    bytes32 private constant MESSAGE = keccak256("MLDSA44Account.message");
    bytes32 private constant PROOF = keccak256("MLDSA44Account.proof");
    bytes32 private constant APPROVAL = keccak256("MLDSA44Account.approval");

    address public immutable entryPoint;

    Signer public signer;
    bytes32 public recovery; // keccak256(abi.encode(Signer)) of the signer that can start a recovery, or zero
    uint64 public epoch; // raised by every key change and cancellation; voids earlier proofs, approvals and messages
    uint48 public readyAt;
    bytes32 public pending; // keccak256(abi.encode(Signer, recovery)) of what takes over at readyAt, or zero

    event SignerReplaced(uint64 indexed epoch, Signer signer, bytes32 recovery);
    event RecoveryStarted(uint64 indexed epoch, uint48 readyAt, Signer signer, bytes32 recovery);
    event RecoveryCancelled(uint64 indexed epoch);

    error Unauthorized();
    error BadKey();
    error BadSignature();
    error RecoveryPending();
    error NotReady();

    constructor(address entryPoint_, Signer memory signer_, bytes32 recovery_) {
        if (signer_.key.codehash != signer_.keyHash) revert BadKey();
        entryPoint = entryPoint_;
        signer = signer_;
        recovery = recovery_;
    }

    /// The account itself is a caller of its own functions through `execute` and `executeBatch`.
    modifier authorized() {
        if (msg.sender != entryPoint && msg.sender != address(this)) revert Unauthorized();
        _;
    }

    function validateUserOp(PackedUserOperation calldata op, bytes32 opHash, uint256 missingFunds)
        external
        returns (uint256 failed)
    {
        if (msg.sender != entryPoint) revert Unauthorized();
        failed = _signed(signer, opHash, op.signature) ? 0 : 1;
        if (missingFunds != 0) {
            // The EntryPoint checks its own balance, so a failure needs no handling here.
            (bool paid,) = msg.sender.call{value: missingFunds}("");
            paid;
        }
    }

    function execute(address target, uint256 value, bytes calldata data) external authorized {
        _call(target, value, data);
    }

    function executeBatch(Call[] calldata calls) external authorized {
        for (uint256 i; i < calls.length; ++i) {
            _call(calls[i].target, calls[i].value, calls[i].data);
        }
    }

    /// Replaces the signer and the recovery hash, and ends a pending recovery. The new signer signs `proofHash`,
    /// so that a wrong address cannot lock the account.
    function replaceKeys(Signer calldata next, bytes32 recovery_, bytes calldata proof) external authorized {
        if (!_signed(next, proofHash(next, recovery_), proof)) revert BadSignature();
        _replace(next, recovery_);
    }

    /// Starts a recovery for an owner who lost the keys. Anyone can send it: `by` is the signer whose hash is
    /// `recovery`, its approval names the new signer, and the new signer proves itself. The present signer has
    /// DELAY to cancel. An account with two schemes accepts only a recovery signer with two.
    function startRecovery(
        Signer calldata by,
        bytes calldata approval,
        Signer calldata next,
        bytes32 recovery_,
        bytes calldata proof
    ) external {
        if (pending != 0) revert RecoveryPending();
        if (keccak256(abi.encode(by)) != recovery) revert Unauthorized();
        if (by.ecdsa == address(0) && signer.ecdsa != address(0)) revert Unauthorized();
        if (!_signed(by, approvalHash(next, recovery_), approval)) revert BadSignature();
        if (!_signed(next, proofHash(next, recovery_), proof)) revert BadSignature();
        readyAt = uint48(block.timestamp + DELAY);
        pending = keccak256(abi.encode(next, recovery_));
        emit RecoveryStarted(epoch, readyAt, next, recovery_);
    }

    /// Anyone can finish a recovery, since only the approved signer can take over.
    function finishRecovery(Signer calldata next, bytes32 recovery_) external {
        if (pending != keccak256(abi.encode(next, recovery_)) || block.timestamp < readyAt) revert NotReady();
        _replace(next, recovery_);
    }

    /// Ends a pending recovery and voids approvals that were not used yet. If the recovery keys are in wrong
    /// hands, `replaceKeys` with another recovery hash does the same and keeps them out.
    function cancelRecovery() external authorized {
        pending = 0;
        emit RecoveryCancelled(++epoch);
    }

    /// ERC-1271. The signer signs `messageHash(hash)`, not the hash itself.
    function isValidSignature(bytes32 hash, bytes calldata signature) external view returns (bytes4) {
        return _signed(signer, messageHash(hash), signature) ? this.isValidSignature.selector : bytes4(0xffffffff);
    }

    function messageHash(bytes32 hash) public view returns (bytes32) {
        return keccak256(abi.encode(MESSAGE, block.chainid, address(this), epoch, hash));
    }

    /// What a new signer signs before it takes over, by either route.
    function proofHash(Signer calldata next, bytes32 recovery_) public view returns (bytes32) {
        return keccak256(abi.encode(PROOF, block.chainid, address(this), epoch, next, recovery_));
    }

    /// What the recovery signer signs to start a recovery.
    function approvalHash(Signer calldata next, bytes32 recovery_) public view returns (bytes32) {
        return keccak256(abi.encode(APPROVAL, block.chainid, address(this), epoch, next, recovery_));
    }

    /// Never reverts because of the signature. A placeholder of the right length costs what a signature costs:
    /// both schemes run whatever the first one answers.
    function _signed(Signer memory by, bytes32 hash, bytes calldata signature) private view returns (bool ok) {
        bool both = by.ecdsa != address(0);
        if (signature.length != (both ? MLDSA_SIZE + 65 : MLDSA_SIZE)) return false;
        if (by.key.codehash != by.keyHash) return false;
        (bool done, bytes memory out) = by.verifier
            .staticcall(abi.encodeCall(IMLDSAVerifier.verify, (by.key, abi.encodePacked(hash), signature[:MLDSA_SIZE])));
        ok = done && out.length == 32 && uint256(bytes32(out)) == 1;
        if (both) {
            bytes calldata rsv = signature[MLDSA_SIZE:];
            bytes32 s = bytes32(rsv[32:64]);
            address recovered = ecrecover(
                keccak256(abi.encodePacked("\x19Ethereum Signed Message:\n32", hash)),
                uint8(rsv[64]),
                bytes32(rsv[:32]),
                s
            );
            // The upper half of s would give every signature a second form.
            ok = ok && recovered == by.ecdsa && uint256(s) <= HALF_ORDER;
        }
    }

    function _replace(Signer calldata next, bytes32 recovery_) private {
        signer = next;
        recovery = recovery_;
        pending = 0;
        emit SignerReplaced(++epoch, next, recovery_);
    }

    function _call(address target, uint256 value, bytes calldata data) private {
        (bool ok, bytes memory out) = target.call{value: value}(data);
        if (!ok) {
            assembly ("memory-safe") {
                revert(add(out, 32), mload(out))
            }
        }
    }

    receive() external payable {}

    function onERC721Received(address, address, uint256, bytes calldata) external pure returns (bytes4) {
        return this.onERC721Received.selector;
    }

    function onERC1155Received(address, address, uint256, uint256, bytes calldata) external pure returns (bytes4) {
        return this.onERC1155Received.selector;
    }

    function onERC1155BatchReceived(address, address, uint256[] calldata, uint256[] calldata, bytes calldata)
        external
        pure
        returns (bytes4)
    {
        return this.onERC1155BatchReceived.selector;
    }

    /// ERC-165: ERC-165 itself and the ERC-1155 receiver.
    function supportsInterface(bytes4 id) external pure returns (bool) {
        return id == 0x01ffc9a7 || id == 0x4e2312e0;
    }
}
