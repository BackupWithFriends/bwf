//go:build container

// Package container holds the M8 container tests (contracts §27.15.3,
// §27.15.4): the acceptance test, which follows the user guide's own
// commands with two boxes and a rendezvous in containers, and the package
// test, which installs the .deb and the .rpm in systemd containers. They
// need a container engine (BWF_CONTAINER_ENGINE, default podman) and the
// network for image and package pulls; run them with
//
//	scripts/test.sh container [-run REGEX]
//
// Every container, network, volume and image they make is named
// ${BWF_CT_PREFIX:-bwf-ct-}NAME-RANDOM and removed when the test ends,
// also after a failure. No container they start can reach the internet,
// except the package test's image builds (which install packages); the
// boxes use a local rendezvous, never the public one.
package container

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// engine is the container engine's program ("podman" or "docker").
var engine string

// prefix starts the name of everything the tests create.
var prefix string

// repoRoot is the repository's top directory.
var repoRoot string

// setup reads the environment shared by the suites; a missing engine
// fails (the build tag means "run them").
func setup() error {
	engine = os.Getenv("BWF_CONTAINER_ENGINE")
	if engine == "" {
		engine = "podman"
	}
	if _, err := exec.LookPath(engine); err != nil {
		return fmt.Errorf("container engine %s not found (set BWF_CONTAINER_ENGINE): %v", engine, err)
	}
	prefix = os.Getenv("BWF_CT_PREFIX")
	if prefix == "" {
		prefix = "bwf-ct-"
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	repoRoot = filepath.Clean(filepath.Join(wd, "..", ".."))
	return nil
}

// name is a fresh object name: PREFIX + what + "-" + 6 random hex.
func name(what string) string {
	b := make([]byte, 3)
	rand.Read(b)
	return prefix + what + "-" + hex.EncodeToString(b)
}

// result is a finished command.
type result struct {
	stdout, stderr string
	err            error
}

// run runs the engine (or another program when argv[0] is not "docker")
// with a timeout and returns its output; it never uses a shell.
func run(timeout time.Duration, stdin string, argv ...string) result {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	prog := argv[0]
	if prog == "docker" {
		prog = engine
	}
	cmd := exec.CommandContext(ctx, prog, argv[1:]...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	err := cmd.Run()
	if ctx.Err() != nil {
		err = fmt.Errorf("timed out after %v: %w", timeout, err)
	}
	return result{out.String(), errb.String(), err}
}

// must runs argv and fails the test on an error.
func must(t *testing.T, timeout time.Duration, stdin string, argv ...string) string {
	t.Helper()
	r := run(timeout, stdin, argv...)
	if r.err != nil {
		t.Fatalf("%s: %v\nstdout: %s\nstderr: %s", strings.Join(argv, " "), r.err, r.stdout, r.stderr)
	}
	return r.stdout
}

// cleanupRm removes an engine object at the end of the test, also after
// a failure: kind is "container", "volume", "network" or "image".
func cleanupRm(t *testing.T, kind, obj string) {
	t.Cleanup(func() {
		var argv []string
		switch kind {
		case "container":
			// -v: also the anonymous volumes of the image's VOLUMEs
			// (/restore when a test mounts nothing there).
			argv = []string{"docker", "rm", "-f", "-v", "-t", "5", obj}
		case "volume":
			argv = []string{"docker", "volume", "rm", "-f", obj}
		case "network":
			argv = []string{"docker", "network", "rm", "-f", obj}
		case "image":
			argv = []string{"docker", "rmi", obj}
		}
		if r := run(2*time.Minute, "", argv...); r.err != nil && !strings.Contains(r.stderr, "no such") && !strings.Contains(r.stderr, "not known") {
			t.Logf("cleanup %s %s: %v %s", kind, obj, r.err, r.stderr)
		}
	})
}

// ---- the guide's commands ----

// guideLines returns every line inside the fenced sh blocks of a
// Markdown file, trimmed.
func guideLines(path string) (map[string]bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	lines := map[string]bool{}
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		switch {
		case !in && (l == "```sh" || l == "```shell" || l == "```bash"):
			in = true
		case in && strings.HasPrefix(l, "```"):
			in = false
		case in && l != "":
			lines[l] = true
		}
	}
	return lines, sc.Err()
}

// guide is one document whose fenced commands the tests run.
type guide struct {
	path  string
	lines map[string]bool
}

// loadGuide reads a guide: docs/user-guide.md, or the file named by
// BWF_USER_GUIDE (an explicit harness option for running against a draft;
// the default is the repository's guide). For the self-hosting guide,
// env is "" and the repository's file is used.
func loadGuide(t *testing.T, rel, env string) *guide {
	t.Helper()
	p := filepath.Join(repoRoot, rel)
	if env != "" && os.Getenv(env) != "" {
		p = os.Getenv(env)
		t.Logf("using %s=%s instead of %s", env, p, rel)
	}
	lines, err := guideLines(p)
	if err != nil {
		t.Fatalf("reading the guide: %v", err)
	}
	return &guide{path: p, lines: lines}
}

// cmd returns a guide command, failing the test (naming the line) when
// the guide no longer contains it verbatim.
func (g *guide) cmd(t *testing.T, line string) string {
	t.Helper()
	if !g.lines[line] {
		t.Fatalf("%s no longer contains the command the test runs:\n  %s", g.path, line)
	}
	return line
}

// split splits a command line into arguments the way a POSIX shell would
// for the simple lines the guide uses: spaces separate, and single or
// double quotes group (backslash escapes inside double quotes). No
// expansion of any kind.
func split(line string) ([]string, error) {
	var args []string
	var cur strings.Builder
	have := false
	var quote rune
	runes := []rune(line)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case quote == '"':
			switch {
			case r == '"':
				quote = 0
			case r == '\\' && i+1 < len(runes) && strings.ContainsRune(`"\$`+"`", runes[i+1]):
				i++
				cur.WriteRune(runes[i])
			default:
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, have = r, true
		case r == ' ' || r == '\t':
			if have {
				args = append(args, cur.String())
				cur.Reset()
				have = false
			}
		case strings.ContainsRune("|&;<>()$`*?[#~", r):
			return nil, fmt.Errorf("the line uses shell syntax (%q) the test does not run: %s", r, line)
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unclosed quote: " + line)
	}
	if have {
		args = append(args, cur.String())
	}
	return args, nil
}
