//go:build windows

package main

import "golang.org/x/sys/windows/svc"

// isWindowsService reports whether the service control manager started
// this process (contracts §35.2.1).
func isWindowsService() (bool, error) { return svc.IsWindowsService() }
