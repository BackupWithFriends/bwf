//go:build !windows

package main

// newWinOps: only on Windows.
func newWinOps() *winOps { return nil }
