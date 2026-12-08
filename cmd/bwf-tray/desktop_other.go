//go:build !linux

package main

// checkDesktop: off Linux the tray library needs no session bus (Win32,
// Cocoa).
func checkDesktop() error { return nil }
