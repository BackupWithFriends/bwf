//go:build !windows

// Command runas is Windows only (main_windows.go).
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "runas: Windows only")
	os.Exit(125)
}
