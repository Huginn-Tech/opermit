package aa

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// The names of contracts, as in the source verified on the public explorer or in
// the source and the addresses that their team has published, read on 22 to 24
// December 2026. Four EntryPoints whose source calls them only "EntryPoint" are
// left out, and the tokens of the live demo go by their symbols. SHAKE256 is what
// that contract computes: its code gave the hash for inputs of 23 lengths.
// Verifiers have a table of their own, and SponsorPaymaster and MLDSA44AccountFactory are
// the contracts in contracts/src.
var names = map[string]string{
	"0x0000000071727de22e5e9d8baf0edac6f37da032": "EntryPoint v0.7",
	qshield: "QShieldEntryPoint",

	"0x864c10f5151b6c1c2844a844c6de3e3282f7b82c": "VerifyingPaymaster",
	"0x6a0dad332e9d847d6742550b3fb11903770eea5e": "BasicPaymaster",
	"0x6960d44539cb600d780d2c08199ce13809f31610": "BasicPaymaster",
	"0x027985143467e4b5b9a5f808e98dea80c14ea5d0": "BasicPaymaster",
	"0xfb18d10d985d634d2a539144eab7348ed030843e": "SponsorPaymaster",
	"0xd9591c3d386ee885a1589b69731f80e72f02a8ee": "SponsorPaymaster",
	"0xe97408a04d91cc9502d79577b6113c384f9ae606": "BasicPaymaster",
	"0x05d9e21fb4a3b0e875735a2556c0ba29fd428ad7": "QShieldPaymaster",
	"0xeeae6f639299643f34a1529a4e2b4b2a88187763": "SingletonPaymasterV7",

	"0x2ff1bfbaa9c6816bb3a8ecdc77a15ee9b95164bc": "MLDSA44AccountFactory",
	SimpleFactory: "SimpleAccountFactory",
	"0xc0e3f6e65979466694c74e10a09019a3279ded21": "PQAccountV2Factory",
	"0xbb92204312007d08a1568ed67afb877034e9023a": "QuantumSafeAccountFactory",
	"0x251e9521be6b4a42a8f424a0778e13f85fe9fb1e": "QuantumSafeAccountFactory",
	"0x95c9666200751695fda00db6d41e22565464244c": "QuantumSafeAccountFactory",
	"0x8c5667b112d9e44eb129832afa9ea71d8639efdd": "HybridAccountFactory",
	"0x63b8db21f404188d47ec5a0157d4f2e67afc5a9d": "NexusAccountFactory",
	"0x63bc2009bf6bc07fdc1aeeae04ffbf827104d374": "PQAccountFactory",

	"0x59ca63b6c1e0b42377edb27d93aa9c1a211f1cb1": "QwapRouter",
	"0xb425a4454917be86c8799daa4101afa53a5fd237": "UniswapV2Router02",
	"0xd46c4d6bfd8116dd3d34fe1085145de19f4f26db": "TestTokenFaucet",
	"0xdd4d61df875cc613e1372c78827a5f4c2741bf11": "MintableERC20",
	"0x5ca17ea8209c1c3c391e2a9f190d91e37f56f47c": "kUSDT",
	"0x5c903c36e3fa2620c3ac55da38a9e794a5acab67": "kUSDC",
	"0x9eea0020b5e30e9b6a3dffb0f38723155c275f81": "UNI-V2",
	"0xe28b660d434d4279cf50871f7fba8963877a4937": "TokenLaunchFactory",
	"0x1de24a07d0bd287d2d0eee1c646b9ddc2809ed78": "Vault",
	"0x9aa510295ac664a3d5a3182a3efe959de2b12c34": "WQMS",
	shake256:         "SHAKE256",
	precompile(0x04): "identity",
}

// Token is what a token says of itself.
type Token struct {
	Symbol   string
	Decimals int
}

// Tokens are those whose amounts an operation can be shown with before it has
// moved any. Their symbols and decimals were read on 29 December 2026.
var Tokens = map[string]Token{
	"0x5ca17ea8209c1c3c391e2a9f190d91e37f56f47c": {"kUSDT", 18},
	"0x5c903c36e3fa2620c3ac55da38a9e794a5acab67": {"kUSDC", 18},
	"0x9aa510295ac664a3d5a3182a3efe959de2b12c34": {"WQMS", 18},
	"0xf2b80bc57f5e42d491840f9961c151d346768f37": {"USDT", 6},
}

const (
	// Opermit is the wallet of Opermit's bundler, Opermit2 the one of a second
	// instance. They have their names only as bundlers: as the target of a call
	// they would read as a payment to the site.
	Opermit  = "0x676708b02232eaeb663d0de7110b97840fa1c995"
	Opermit2 = "0x2ea82ae46b281111a50ff5334310d23ae85a069e"

	// SimpleFactory creates accounts that an ECDSA key signs for.
	SimpleFactory = "0x91e60e0613810449d098b0b5ec8b51a0fe8c8985"

	qshield  = "0x6fee8dae46233b883e43f452dccdfba9d5017f35"
	shake256 = "0x642375fbac5fb029c1d730ece9c1bc2cc1225670" // MLDSA44Verifier calls it
)

// shared counts the contracts behind each name.
var shared = map[string]int{}

func init() {
	for address, v := range Verifiers {
		if v.Name != "" {
			names[address] = v.Name
		}
	}
	for _, name := range names {
		shared[name]++
	}
}

// Name returns the name of an address in a role ("account", "paymaster",
// "bundler", "entrypoint", "factory" or "contract"), or "".
func Name(address, role string) string {
	switch {
	case role != "bundler":
	case address == Opermit:
		return "Opermit"
	case address == Opermit2:
		return "Opermit 2"
	}
	return names[address]
}

// Tail returns the last four characters of an address whose name belongs to
// other contracts too, to stand behind that name.
func Tail(address string) string {
	if shared[names[address]] > 1 {
		return address[len(address)-4:]
	}
	return ""
}

// Named lists the addresses that have a name whatever their role, by name.
func Named() []string {
	return slices.SortedFunc(maps.Keys(names), func(a, b string) int {
		return strings.Compare(names[a]+a, names[b]+b)
	})
}

// IsVerifier reports whether an address is a known verifier contract.
func IsVerifier(address string) bool {
	_, ok := Verifiers[address]
	return ok
}

// DataOnly reports whether a contract is called with plain data: the first
// four bytes of such a call are not a selector.
func DataOnly(address string) bool {
	return address == shake256
}

// Functions maps a selector to the full signature of its function: those of the
// EntryPoint and of common token and account standards, and those in the source
// of contracts on QMS.
var Functions = map[string]string{}

// parameters maps it to the same with the names of the parameters, where they
// are known. Contracts name them differently, a standard names them once.
var parameters = map[string]string{}

var parameter = regexp.MustCompile(` \w+`)

func init() {
	const signer = "(address,address,bytes32,address)"
	for _, signature := range []string{
		"transfer(address to,uint256 value)", "transferFrom(address from,address to,uint256 value)", "approve(address spender,uint256 value)",
		"deposit()", "withdraw(uint256 amount)", "set(uint256)", "mint(uint256)", "claim(address token)", "claimAll()", "rotateKey(bytes32)",
		"revokeSessionKey(address)",
		"swapExactTokensForTokens(uint256 amountIn,uint256 amountOutMin,address[] path,address to,uint256 deadline)",
		"swapExactETHForTokens(uint256 amountOutMin,address[] path,address to,uint256 deadline)",
		"swapExactTokensForETH(uint256 amountIn,uint256 amountOutMin,address[] path,address to,uint256 deadline)",
		"addLiquidityETH(address token,uint256 amountTokenDesired,uint256 amountTokenMin,uint256 amountETHMin,address to,uint256 deadline)",
		"addLiquidity(address tokenA,address tokenB,uint256 amountADesired,uint256 amountBDesired,uint256 amountAMin,uint256 amountBMin,address to,uint256 deadline)",
		"execute(address,uint256,bytes)", "execute(bytes32,bytes)",
		"executeBatch(address[],uint256[],bytes[])", "executeBatch(address[],bytes[])",
		"executeBatch((address,uint256,bytes)[])",
		"validateUserOp(" + op07 + ",bytes32,uint256)", "validateUserOp(" + op06 + ",bytes32,uint256)",
		"validateUserOp(" + op07 + ",bytes32)",
		"createAccount(address owner,uint256 salt)", "incrementNonce(uint192 key)", "depositTo(address account)", "withdrawTo(address withdrawAddress,uint256 withdrawAmount)",
		"addStake(uint32 unstakeDelaySec)", "unlockStake()", "withdrawStake(address withdrawAddress)",
		"verify(address,bytes,bytes)", "verify(uint8,bytes,bytes,bytes)", "verify(bytes32,bytes32,bytes32,bytes)", "validateSignature(address,bytes32,bytes)", "setValidator(address,bytes)",
		"proposeValidatorSwitch(address,bytes)", "executeValidatorSwitch(address,bytes)", "cancelValidatorSwitch()",
		"addSessionKey(address,uint48,uint48,uint256,uint256,address)",
		"proposeKeyRotation(bytes16 I,bytes32 root)", "finalizeKeyRotation(bytes32 root)", "cancelKeyRotation()",
		"setDailyLimit(uint128 newLimit)", "mintLusd(uint256 amount)", "depositNative()",
		"launchToken((string,string,uint8,uint256,string,string,address,uint256,uint256,uint256,uint256,bool))",

		// contracts/src
		"replaceKeys(" + signer + ",bytes32,bytes)", "cancelRecovery()", "finishRecovery(" + signer + ",bytes32)",
		"startRecovery(" + signer + ",bytes," + signer + ",bytes32,bytes)",
		"deployKey(bytes)", "createAccount(address key,bytes32 keyHash,address ecdsa,bytes32 recovery,uint256 salt)",
		"createAccountWithKey(bytes,address,bytes32,uint256)", "stake()", "withdraw(address to,uint256 amount)",
	} {
		types := parameter.ReplaceAllString(signature, "")
		Functions[Selector(types)], parameters[Selector(types)] = types, signature
	}
}

// Function returns the name of a function without its arguments, or "".
func Function(selector string) string {
	name, _, _ := strings.Cut(Functions[selector], "(")
	return name
}
