package main

import (
	"context"
	"flag"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type submitCmd struct {
	action
	yes bool
}

func (c *submitCmd) usage() string { return "submit [flags] [change...]" }

func (c *submitCmd) short() string { return "submit changes" }

func (c *submitCmd) long() string {
	return `
Submit submits each change, oldest first, so that a chain lands in the
order it was written.

Changes that are already merged are skipped, and the first change that
Gerrit refuses to submit stops the batch, since the changes above it
depend on it.

	gerrit-batch submit
	gerrit-batch chain | gerrit-batch while label:Verified=+1 | gerrit-batch submit

If no changes are named, they are read from standard input, or, when
standard input is a terminal, taken from the chain containing HEAD.
Submitting more than one change asks for confirmation first unless -y is
given.
`
}

func (c *submitCmd) setFlags(fs *flag.FlagSet) {
	c.action.setFlags(fs)
	fs.BoolVar(&c.yes, "y", false, "do not ask for confirmation")
}

func (c *submitCmd) run(ctx context.Context, args []string) error {
	changes, err := c.inputChanges(ctx, args)
	if err != nil {
		return err
	}
	if err := c.confirm(changes, "submit", c.yes); err != nil {
		return err
	}
	return c.apply(ctx, changes, func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error) {
		if ch.Status == "MERGED" {
			return skip("already merged"), nil
		}
		return plan{
			desc: "submit",
			do: func(ctx context.Context) error {
				client, err := c.gerrit()
				if err != nil {
					return err
				}
				return client.Submit(ctx, changeID(ch))
			},
		}, nil
	})
}
