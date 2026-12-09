package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// nameServer matches a friend's name followed by "'s server": a friend's
// name is already the name of their server (contracts §30), so the text
// would read "Server B's server".
var nameServer = regexp.MustCompile(`%[a-z]'s (server|box)|^'s (server|box)`)

// TestNoNamePlusServer: no text of the command line puts "'s server"
// after a format verb or appends it to a name.
func TestNoNamePlusServer(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if nameServer.MatchString(s) {
				t.Errorf("%s: %q puts \"'s server\" after a friend's name; the name already is the server's name", fset.Position(lit.Pos()), s)
			}
			return true
		})
	}
}
