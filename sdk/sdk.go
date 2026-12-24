// Package sdk holds the JavaScript modules for viem, for the site to serve.
package sdk

import "embed"

//go:embed mldsa44.mjs mldsa44.d.mts fees.mjs fees.d.mts
var Files embed.FS
