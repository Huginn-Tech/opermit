// Package sdk holds the JavaScript module of the account, for the site to serve.
package sdk

import _ "embed"

//go:embed mldsa44.mjs
var Module []byte
