package main

import (
	"context"
	"flag"
	"slices"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type abandonCmd struct {
	action
	message string
	yes     bool
}

func (c *abandonCmd) usage() string { return "abandon [flags] [change...]" }

func (c *abandonCmd) short() string { return "abandon changes" }

func (c *abandonCmd) long() string {
	return `
Abandon abandons each change.

Unlike the other actions, abandon works from the top of the chain down,
whatever order the changes arrive in, because abandoning a change while
others still sit on top of it leaves them stranded. Which changes are
abandoned still depends only on the input.

Changes that are already abandoned are skipped.

	gerrit-batch chain -after HEAD | gerrit-batch abandon -m 'going a different way'

If no changes are named, they are read from standard input, or, when
standard input is a terminal, taken from the chain containing HEAD.
Abandoning more than one change asks for confirmation first unless -y is
given.
`
}

func (c *abandonCmd) setFlags(fs *flag.FlagSet) {
	c.action.setFlags(fs)
	fs.StringVar(&c.message, "m", "", "post `message` on each change")
	fs.BoolVar(&c.yes, "y", false, "do not ask for confirmation")
}

func (c *abandonCmd) run(ctx context.Context, args []string) error {
	changes, err := c.inputChanges(ctx, args)
	if err != nil {
		return err
	}
	if err := c.confirm(changes, "abandon", c.yes); err != nil {
		return err
	}
	// Children before parents.
	changes = slices.Clone(changes)
	slices.Reverse(changes)
	return c.apply(ctx, changes, func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error) {
		if ch.Status == "ABANDONED" {
			return skip("already abandoned"), nil
		}
		return plan{
			desc: "abandon",
			do: func(ctx context.Context) error {
				client, err := c.gerrit()
				if err != nil {
					return err
				}
				return client.Abandon(ctx, changeID(ch), c.message)
			},
		}, nil
	})
}

type restoreCmd struct {
	action
	message string
}

func (c *restoreCmd) usage() string { return "restore [flags] [change...]" }

func (c *restoreCmd) short() string { return "restore abandoned changes" }

func (c *restoreCmd) long() string {
	return `
Restore restores each abandoned change, in the order given, which for a
chain means oldest first. Unlike abandon, it has no reason to override
that order: a restored change whose parent is still abandoned is merely
waiting for it, not stranded.

Changes that are not abandoned are skipped.

If no changes are named, they are read from standard input, or, when
standard input is a terminal, taken from the chain containing HEAD.
Note that the chain of an abandoned change is best found with
"gerrit-batch chain -all", since chain leaves abandoned changes out by
default.
`
}

func (c *restoreCmd) setFlags(fs *flag.FlagSet) {
	c.action.setFlags(fs)
	fs.StringVar(&c.message, "m", "", "post `message` on each change")
}

func (c *restoreCmd) run(ctx context.Context, args []string) error {
	changes, err := c.inputChanges(ctx, args)
	if err != nil {
		return err
	}
	return c.apply(ctx, changes, func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error) {
		if ch.Status != "ABANDONED" {
			return skip("not abandoned"), nil
		}
		return plan{
			desc: "restore",
			do: func(ctx context.Context) error {
				client, err := c.gerrit()
				if err != nil {
					return err
				}
				return client.Restore(ctx, changeID(ch), c.message)
			},
		}, nil
	})
}
