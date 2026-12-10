//go:build !darwin

package main

// rotateServiceLog: launchd's log is macOS only (the Windows service
// opens its own log, service_windows.go).
func rotateServiceLog() error { return nil }
