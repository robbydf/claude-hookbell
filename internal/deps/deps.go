//go:build tools

// Package deps pins dependencies that are only imported by platform-specific
// code written later, so that `go mod tidy` keeps them in go.mod.
package deps

import (
	_ "github.com/zalando/go-keyring"
	_ "golang.org/x/sys/windows"
)
