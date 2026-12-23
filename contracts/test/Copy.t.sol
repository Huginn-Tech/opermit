// SPDX-License-Identifier: Apache-2.0
pragma solidity 0.8.30;

import {MLDSA44Account} from "../src/MLDSA44Account.sol";

interface Files {
    function parseBytes(string calldata hexadecimal) external pure returns (bytes memory);
    function readFile(string calldata path) external view returns (string memory);
    function trim(string calldata text) external pure returns (string memory);
}

/// The command and the JavaScript module compute addresses from a copy of the account's creation code.
contract CopyTest {
    Files private constant vm = Files(0x7109709ECfa91a80626fF3989D68f67F5b1DD12D);

    function test_accountHexIsTheCreationCode() public view {
        bytes memory copy = vm.parseBytes(vm.trim(vm.readFile("../account/account.hex")));
        require(keccak256(copy) == keccak256(type(MLDSA44Account).creationCode));
    }
}
