//go:build !windows

package main

import "errors"

// runNetsh: there is no netsh off Windows (firewallMain refuses first).
func runNetsh([]string) ([]byte, error) { return nil, errors.New("netsh is Windows only") }
