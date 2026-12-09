package main

import (
	"errors"
	"fmt"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/backupwithfriends/bwf/internal/daemon"
)

// groupLookup finds a group by name or by numeric id. osGroups is the
// real one; tests use a table.
type groupLookup interface {
	LookupGroup(name string) (gid int, err error)
	LookupGroupID(id string) (gid int, err error)
}

// osGroups looks groups up with os/user. With CGO_ENABLED=0 (the
// release builds) Go reads /etc/group only: no NSS, LDAP or SSSD.
type osGroups struct{}

func (osGroups) LookupGroup(name string) (int, error) {
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

func (osGroups) LookupGroupID(id string) (int, error) {
	g, err := user.LookupGroupId(id)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(g.Gid)
}

// parseSocketGroup checks --socket-group or BWF_SOCKET_GROUP (contracts
// §27.4.1). value is the trimmed, non-empty value and src "flag" or
// "env"; dataDir and socket are the data directory and the --socket
// value ("" for the default, which is inside the data directory).
//
//   - Windows: refused (no file modes on the socket there).
//   - The group must exist: a name is looked up as a name, all digits as
//     a numeric id.
//   - The socket must be outside the data directory: the data directory
//     is 0700, so a group member could never reach a socket inside it.
func parseSocketGroup(goos, value, src, dataDir, socket string, groups groupLookup) (*daemon.SocketGroup, error) {
	name := "--socket-group"
	if src == "env" {
		name = "BWF_SOCKET_GROUP (env)"
	}
	if goos == "windows" {
		return nil, errors.New(name + ": --socket-group is not supported on Windows")
	}
	var gid int
	var err error
	if isDigits(value) {
		gid, err = groups.LookupGroupID(value)
		if err != nil {
			return nil, fmt.Errorf("%s: no group with id %s: %v", name, value, err)
		}
	} else {
		gid, err = groups.LookupGroup(value)
		if err != nil {
			var unknown user.UnknownGroupError
			if errors.As(err, &unknown) {
				return nil, fmt.Errorf("%s: group %s not found in /etc/group: give its numeric id instead", name, value)
			}
			return nil, fmt.Errorf("%s: cannot look up group %s: %v", name, value, err)
		}
	}
	if socket == "" || inside(dataDir, socket) {
		return nil, fmt.Errorf("%s: a group-readable socket must be outside the data directory (which is private); give --socket too, for example /run/bwf/bwfd.sock", name)
	}
	return &daemon.SocketGroup{Name: value, GID: gid}, nil
}

// inside reports whether path is dir or below it, comparing cleaned
// absolute paths.
func inside(dir, path string) bool {
	d, err1 := filepath.Abs(dir)
	p, err2 := filepath.Abs(path)
	if err1 != nil || err2 != nil {
		return true // cannot tell: refuse
	}
	rel, err := filepath.Rel(d, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// isDigits reports whether s is a non-empty string of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
