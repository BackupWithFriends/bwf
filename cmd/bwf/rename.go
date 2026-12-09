package main

// bwf friend rename (contracts §33).

import (
	"fmt"
	"strings"
)

// countPositional counts the arguments that are not flags: those not
// starting with "-", and everything after "--".
func countPositional(args []string) int {
	n := 0
	for i, a := range args {
		if a == "--" {
			return n + len(args) - i - 1
		}
		if !strings.HasPrefix(a, "-") {
			n++
		}
	}
	return n
}

// friendRename is bwf friend rename FRIEND NEW [--json].
func (c *cli) friendRename(g globals, args []string) error {
	fs := c.newFlagSet("friend rename", &g)
	asJSON := fs.Bool("json", false, "print JSON")
	pos, err := parseArgs(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usagef("usage: bwf friend rename FRIEND NEW [--json]")
	}
	if err := c.connect(g); err != nil {
		return err
	}
	cx, cancel := ctx()
	defer cancel()
	before, err := c.api.Partner(cx, pos[0])
	if err != nil {
		return err
	}
	p, err := c.api.RenamePartner(cx, pos[0], pos[1])
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(c.out, p)
	}
	if before.Name == p.Name {
		fmt.Fprintf(c.out, "%s already has that name.\n", p.Name)
		return nil
	}
	fmt.Fprintf(c.out, "%s is now called %s here. Its own name for itself and its id (%s) are unchanged; use the new name in your commands.\n",
		before.Name, p.Name, shortID(p.ID))
	return nil
}
