//go:build !windows

package main

// isWindowsService is false off Windows: there is no service control
// manager.
func isWindowsService() (bool, error) { return false, nil }
