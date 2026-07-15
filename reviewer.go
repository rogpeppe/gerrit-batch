package main

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type reviewerCmd struct {
	action
	cc     bool
	remove bool
}

func (c *reviewerCmd) usage() string { return "reviewer [flags] <user>..." }

func (c *reviewerCmd) short() string { return "add or remove reviewers on changes" }

func (c *reviewerCmd) long() string {
	return `
Reviewer adds each of the named users as a reviewer on each change. A
user may be named by anything Gerrit accepts: an email address, a
username, a full name or a group.

	gerrit-batch chain | gerrit-batch reviewer alice@example.org
	gerrit-batch reviewer -cc bob@example.org

Unlike the other actions, every argument is a user, because a username
cannot be told apart from a change reference. The changes therefore come
from standard input, or, when standard input is a terminal, from the
chain containing HEAD.

A change that already has the user in the wanted role is skipped.
`
}

func (c *reviewerCmd) setFlags(fs *flag.FlagSet) {
	c.action.setFlags(fs)
	fs.BoolVar(&c.cc, "cc", false, "add the users as CC rather than as reviewers")
	fs.BoolVar(&c.remove, "remove", false, "remove the users instead of adding them")
}

func (c *reviewerCmd) run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("no users given")
	}
	if c.cc && c.remove {
		return fmt.Errorf("cannot use both -cc and -remove")
	}
	users := args
	changes, err := c.inputChanges(ctx, nil)
	if err != nil {
		return err
	}
	state := "REVIEWER"
	if c.cc {
		state = "CC"
	}
	return c.apply(ctx, changes, func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error) {
		var todo []string
		for _, u := range users {
			// Adding is worth doing only if the user is absent, and
			// removing only if they are present.
			if hasReviewer(ch, u, state) == c.remove {
				todo = append(todo, u)
			}
		}
		if len(todo) == 0 {
			if c.remove {
				return skip("none of %s is a reviewer", strings.Join(users, ", ")), nil
			}
			return skip("already has %s", strings.Join(users, ", ")), nil
		}
		verb := "add"
		if c.remove {
			verb = "remove"
		}
		role := "reviewer"
		if c.cc {
			role = "CC"
		}
		return plan{
			desc: fmt.Sprintf("%s %s as %s", verb, strings.Join(todo, ", "), role),
			do: func(ctx context.Context) error {
				client, err := c.gerrit()
				if err != nil {
					return err
				}
				for _, u := range todo {
					if c.remove {
						err = client.DeleteReviewer(ctx, changeID(ch), u)
					} else {
						err = client.AddReviewer(ctx, changeID(ch), &gerrit.ReviewerInput{
							Reviewer: u,
							State:    state,
						})
					}
					if err != nil {
						return err
					}
				}
				return nil
			},
		}, nil
	})
}

// hasReviewer reports whether the given user is already on ch in the
// given role. Gerrit reports accounts by id, name, email and username,
// so any of those may be what the user typed.
func hasReviewer(ch *gerrit.ChangeInfo, user, state string) bool {
	states := []string{state}
	if state == "REVIEWER" {
		// A CC is not a reviewer, but removing a reviewer should
		// remove them whichever role they hold.
		states = []string{"REVIEWER", "CC"}
	}
	for _, s := range states {
		if slices.ContainsFunc(ch.Reviewers[s], func(a gerrit.AccountInfo) bool {
			return accountMatches(a, user)
		}) {
			return true
		}
	}
	return false
}

func accountMatches(a gerrit.AccountInfo, user string) bool {
	return strings.EqualFold(a.Email, user) ||
		strings.EqualFold(a.Username, user) ||
		strings.EqualFold(a.Name, user)
}
