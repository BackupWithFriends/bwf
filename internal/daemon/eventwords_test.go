package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/backupwithfriends/bwf/internal/localapi"
)

// TestEventKindWords: every event kind the daemon sends (a const evXxx in
// this package) has a word in the web UI's list of recent events, and the
// word is not an old word or a raw value (contracts §30).
func TestEventKindWords(t *testing.T) {
	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	isEv := regexp.MustCompile(`^ev[A-Z]`)
	bad := regexp.MustCompile(`(?i)\b(box|device|devices|partner|enrol\w*|rendezvous)\b|_`)
	kinds := map[string]string{}
	fs := token.NewFileSet()
	for _, e := range ents {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fs, n, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, sp := range g.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if !isEv.MatchString(name.Name) || i >= len(vs.Values) {
						continue
					}
					if bl, ok := vs.Values[i].(*ast.BasicLit); ok && bl.Kind == token.STRING {
						kinds[name.Name], _ = strconv.Unquote(bl.Value)
					}
				}
			}
		}
	}
	if len(kinds) < 28 {
		t.Fatalf("found only %d event kinds: %v", len(kinds), kinds)
	}
	for name, k := range kinds {
		w := localapi.EventKindWord(k)
		if (w == k && k != "restic") || bad.MatchString(w) {
			t.Errorf("%s (%q) reads %q", name, k, w)
		}
	}
}
