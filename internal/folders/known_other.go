//go:build !windows

package folders

import "errors"

// knownFolder exists on Windows only.
func knownFolder(string) (string, error) {
	return "", errors.New("known folders exist on Windows only")
}
