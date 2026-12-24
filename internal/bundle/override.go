package bundle

import (
	"encoding/json"
	"regexp"
	"strings"
)

// state is what an operation is simulated on: the state after a block, such as
// "latest", with some accounts changed.
type state struct {
	block   string
	changed overrides
}

// overrides is the State Override Set of ERC-7769, as eth_call takes it: by
// address, the members of an account that are to be others.
type overrides map[string]map[string]any

var (
	isQuantity = regexp.MustCompile(`^0x[0-9a-fA-F]{1,64}$`)
	isNonce    = regexp.MustCompile(`^0x[0-9a-fA-F]{1,16}$`)
	isCode     = regexp.MustCompile(`^0x([0-9a-fA-F]{2})*$`)
	isDelegate = regexp.MustCompile(`^0xef0100[0-9a-f]{40}$`) // EIP-7702
	isWord     = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)
)

// parseOverrides reads the overrides of a client. The node gets nothing it
// could refuse, or its error would pass for one of the bundler's.
func parseOverrides(raw json.RawMessage) (overrides, error) {
	var set overrides
	if json.Unmarshal(raw, &set) != nil {
		return nil, refuse("invalid state override set: expected an object of accounts by address")
	}
	changed := overrides{}
	for address, fields := range set {
		address = strings.ToLower(address)
		if !isAddress.MatchString(address) {
			return nil, refuse("invalid state override set: one of its keys is not an address")
		}
		if fields == nil {
			return nil, refuse("invalid state override: %s is null", address)
		}
		for name, value := range fields {
			var ok bool
			switch name {
			case "balance":
				ok = matches(isQuantity, value)
			case "nonce":
				// An account with the highest nonce can send nothing.
				ok = matches(isNonce, value) && !strings.EqualFold(value.(string), "0xffffffffffffffff")
			case "code":
				code, _ := value.(string)
				code = strings.ToLower(code)
				// Without the EntryPoint's code a simulation shows nothing.
				ok = isCode.MatchString(code) && address != EntryPoint &&
					(!strings.HasPrefix(code, "0xef01") || isDelegate.MatchString(code))
			case "state", "stateDiff":
				var slots map[string]any
				slots, ok = value.(map[string]any)
				for slot, word := range slots {
					ok = ok && isWord.MatchString(slot) && matches(isWord, word)
				}
				ok = ok && (fields["state"] == nil || fields["stateDiff"] == nil)
			default:
				return nil, refuse("a state override can have balance, nonce, code and state or stateDiff")
			}
			if !ok {
				return nil, refuse("invalid state override: %s of %s", name, address)
			}
		}
		changed[address] = fields
	}
	return changed, nil
}

func matches(form *regexp.Regexp, value any) bool {
	s, ok := value.(string)
	return ok && form.MatchString(s)
}
