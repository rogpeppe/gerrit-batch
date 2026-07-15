package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type matchCmd struct {
	*globals
	jsonOut bool
}

func (c *matchCmd) usage() string { return "match [flags] <query>" }

func (c *matchCmd) short() string { return "keep the changes matching a Gerrit query" }

func (c *matchCmd) long() string {
	return `
Match reads changes from standard input and prints those matching the
given Gerrit search query, leaving the rest out.

	gerrit-batch chain | gerrit-batch match -is:private | gerrit-batch submit

See https://gerrit-review.googlesource.com/Documentation/user-search.html
for the query syntax.
`
}

func (c *matchCmd) setFlags(fs *flag.FlagSet) {
	c.globals.setFlags(fs)
	fs.BoolVar(&c.jsonOut, "json", false, "print one JSON object per change instead of a text line")
}

// acceptsFlagLikeArgs allows a query to be negated, as in
// "match -is:private", without it being taken for a flag.
func (c *matchCmd) acceptsFlagLikeArgs() {}

func (c *matchCmd) run(ctx context.Context, args []string) error {
	return runFilter(ctx, c.globals, args, c.jsonOut, false)
}

type whileCmd struct {
	*globals
	jsonOut bool
}

func (c *whileCmd) usage() string { return "while [flags] <query>" }

func (c *whileCmd) short() string { return "keep changes up to the first that fails a Gerrit query" }

func (c *whileCmd) long() string {
	return `
While reads changes from standard input and prints them until it meets
one that does not match the given Gerrit search query, which it and
every change above it are left out.

Because a chain is submitted from the bottom up, this is how to act on a
chain only as far as it is good:

	gerrit-batch chain | gerrit-batch while label:Verified=+1 | gerrit-batch submit

See https://gerrit-review.googlesource.com/Documentation/user-search.html
for the query syntax.
`
}

func (c *whileCmd) setFlags(fs *flag.FlagSet) {
	c.globals.setFlags(fs)
	fs.BoolVar(&c.jsonOut, "json", false, "print one JSON object per change instead of a text line")
}

// acceptsFlagLikeArgs allows a query to be negated, as in
// "while -is:private", without it being taken for a flag.
func (c *whileCmd) acceptsFlagLikeArgs() {}

func (c *whileCmd) run(ctx context.Context, args []string) error {
	return runFilter(ctx, c.globals, args, c.jsonOut, true)
}

// runFilter reads changes from standard input and prints those matching
// the query. If prefix is true it stops at the first change that does
// not match.
func runFilter(ctx context.Context, g *globals, args []string, jsonOut, prefix bool) error {
	if len(args) != 1 {
		return fmt.Errorf("need exactly one query argument")
	}
	refs, err := readChangeRefs(os.Stdin)
	if err != nil {
		return err
	}
	nums, err := g.resolveChanges(ctx, refs)
	if err != nil {
		return err
	}
	if len(nums) == 0 {
		return nil
	}
	// Asking for the matching changes and their details together keeps
	// this to a single request.
	matched, err := g.queryChanges(ctx, nums, args[0])
	if err != nil {
		return err
	}
	var out []*gerrit.ChangeInfo
	for _, n := range nums {
		ch, ok := matched[n]
		if !ok {
			if prefix {
				break
			}
			continue
		}
		out = append(out, ch)
	}
	return writeChanges(os.Stdout, out, jsonOut, g.serverURL())
}
