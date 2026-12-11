// Package web holds the built console assets.
//
// The bundle is committed so that `go build` works without a Node toolchain;
// `make web` regenerates it. The token is injected at request time, so a built
// asset never contains a secret.
package web

import "embed"

//go:embed all:dist
var FS embed.FS
