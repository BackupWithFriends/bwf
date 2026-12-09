package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/backupwithfriends/bwf/internal/localapi"
	"github.com/backupwithfriends/bwf/internal/localapi/localapitest"
)

// Contracts §28.1.1: a time that was never set is a word, not a date.

func chicago(t *testing.T) {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Skip("no zone database: " + err.Error())
	}
	old := displayZone
	displayZone = loc
	t.Cleanup(func() { displayZone = old })
}

func TestFormatTimeZero(t *testing.T) {
	chicago(t)
	var z time.Time
	if got := formatTime(z); got != "never" {
		t.Errorf("formatTime(zero) = %q", got)
	}
	if got := formatTimeOr(z, "not planned"); got != "not planned" {
		t.Errorf("formatTimeOr(zero) = %q", got)
	}
	if got := formatLayout(z, "2006-01-02"); got != "never" {
		t.Errorf("formatLayout(zero) = %q", got)
	}
	set := time.Date(2026, 12, 8, 18, 30, 0, 0, time.UTC)
	if got := formatTime(set); got != "2026-12-08 12:30 CST" {
		t.Errorf("formatTime(set) = %q", got)
	}
	if got := formatLayout(set, "2006-01-02"); got != "2026-12-08" {
		t.Errorf("formatLayout(set) = %q", got)
	}
}

func noZeroText(t *testing.T, what, out string) {
	t.Helper()
	for _, bad := range []string{"0000", "0001-01-01", "LMT"} {
		if strings.Contains(out, bad) {
			t.Errorf("%s prints %q:\n%s", what, bad, out)
		}
	}
	if !strings.Contains(out, "never") && !strings.Contains(what, "status") {
		t.Errorf("%s does not say \"never\":\n%s", what, out)
	}
}

func TestNoZeroTimeInOutput(t *testing.T) {
	chicago(t)
	f := localapitest.New(t)
	env := map[string]string{"BWF_SOCKET": f.Socket}
	set := localapi.Set{ID: "0123456789abcdef0123456789abcdef", Label: "Docs", Destinations: []localapi.SetDestination{}}
	f.Set("GET /v1/sets/docs", 200, set)
	f.Set("GET /v1/status", 200, localapi.Status{Role: "box", Sets: []localapi.Set{set}})
	f.Set("GET /v1/devices/laptop", 200, localapi.Device{Name: "laptop", Connection: "never_connected",
		Runs: []localapi.DeviceRun{}, Warnings: []localapi.Warning{}, Destinations: []string{}})
	for _, args := range [][]string{{"set", "show", "docs"}, {"status"}, {"client", "show", "laptop"}} {
		code, out, errs := runCLI(t, env, "", args...)
		if code != 0 {
			t.Fatalf("%v: %d %q %q", args, code, out, errs)
		}
		noZeroText(t, strings.Join(args, " "), out)
	}

	g := localapitest.New(t)
	denv := map[string]string{"BWF_SOCKET": g.Socket}
	self := localapi.DeviceSelf{Box: localapi.DeviceBox{Name: "Home", Connection: "connected"},
		Sources: []string{"/x"}, Excludes: []string{}, Warnings: []localapi.Warning{}}
	g.Set("GET /v1/device", 200, self)
	g.Set("GET /v1/status", 200, localapi.Status{Role: "device", Device: &self})
	for _, args := range [][]string{{"backup", "show"}, {"status"}} {
		code, out, errs := runCLI(t, denv, "", args...)
		if code != 0 {
			t.Fatalf("%v: %d %q %q", args, code, out, errs)
		}
		noZeroText(t, strings.Join(args, " "), out)
	}
}

// TestNoRawTimeFormat keeps new code on the three helpers: a .Format call
// whose receiver chain contains .Local() is allowed only in them.
func TestNoRawTimeFormat(t *testing.T) {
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
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			switch fd.Name.Name {
			case "formatTime", "formatTimeOr", "formatLayout":
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Format" {
					return true
				}
				ast.Inspect(sel.X, func(m ast.Node) bool {
					if c, ok := m.(*ast.CallExpr); ok {
						if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Local" {
							t.Errorf("%s: %s formats a time with .Local().Format; use formatTime, formatTimeOr or formatLayout", fset.Position(call.Pos()), fd.Name.Name)
						}
					}
					return true
				})
				return true
			})
		}
	}
}
