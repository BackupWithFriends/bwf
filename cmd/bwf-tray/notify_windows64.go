//go:build windows && (amd64 || arm64)

package main

import "unsafe"

// NOTIFYICONDATAW is 976 bytes on 64-bit Windows: either line fails to
// compile (go vet GOOS=windows included) when the struct is not.
var (
	_ [976 - unsafe.Sizeof(notifyIconData{})]struct{}
	_ [unsafe.Sizeof(notifyIconData{}) - 976]struct{}
)
