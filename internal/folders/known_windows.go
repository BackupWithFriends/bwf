package folders

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// knownFolder asks Windows for the real folder, which differs from
// %USERPROFILE%\Documents when the user or OneDrive moved it.
func knownFolder(id string) (string, error) {
	var f *windows.KNOWNFOLDERID
	switch id {
	case "Documents":
		f = windows.FOLDERID_Documents
	case "Desktop":
		f = windows.FOLDERID_Desktop
	case "Pictures":
		f = windows.FOLDERID_Pictures
	default:
		return "", fmt.Errorf("unknown folder %q", id)
	}
	return windows.KnownFolderPath(f, 0)
}
