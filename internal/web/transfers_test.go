package web

import (
	"strings"
	"testing"

	"github.com/Huginn-Tech/cupel/internal/bundle"
	"github.com/Huginn-Tech/cupel/internal/store"
)

func TestTransferAmount(t *testing.T) {
	places := func(n int) bundle.TokenInfo { return bundle.TokenInfo{Decimals: &n} }
	for _, c := range []struct {
		value, id string
		token     bundle.TokenInfo
		want      string
	}{
		{"25000000000000000000", "", places(18), "25"},
		{"1", "", places(18), `<span data-tip="0.000000000000000001">&lt;0.000001</span>`},
		{"1234567891", "", places(6), `1,234.567891`},
		{"12345678912", "", places(7), `<span data-tip="1,234.5678912">1,234.567891</span>`},
		{"1500", "", places(0), "1,500"},
		{"0", "", places(18), "0"},
		{"1500", "", bundle.TokenInfo{}, "1,500 base units"},
		{maxUint256, "", places(0), `<span data-tip="` + num(maxUint256) + `">1.157e77</span>`},
		{maxUint256, "", places(18), `">1.157e59</span>`},
		{"", "1234", bundle.TokenInfo{}, "#1234"},
		{"", maxUint256, bundle.TokenInfo{}, `<span data-tip="` + maxUint256 + `">#115792…9935</span>`},
	} {
		got := string(transfer{store.Transfer{Value: c.value, TokenID: c.id}, c.token}.Amount())
		if got != c.want && !(strings.HasPrefix(c.want, `">`) && strings.HasSuffix(got, c.want)) {
			t.Errorf("%s%s: %s", c.value, c.id, got)
		}
	}
}
