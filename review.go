package main

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type reviewCmd struct {
	action
	message string
}

func (c *reviewCmd) usage() string { return "review [flags] [label...] [change...]" }

func (c *reviewCmd) short() string { return "vote on changes" }

func (c *reviewCmd) long() string {
	return `
Review votes on each change and, with -m, posts a message on it.

A vote is written as Label=value, as in Code-Review=+2. A bare vote such
as +2, +1, 0, -1 or -2 is shorthand for Code-Review:

	gerrit-batch review +2
	gerrit-batch review Code-Review=+1 Trust=+1 -m 'looks good to me'

Any argument that is not a vote names a change to operate on. A bare
vote must carry its sign, so that a change number is never taken for a
vote: in "review +2 551234", the +2 is a vote and the 551234 a change.

If no changes are named, they are read from standard input, or, when
standard input is a terminal, taken from the chain containing HEAD.

A change on which you have already cast the wanted vote is skipped, so a
batch that stopped part way through can be run again safely.
`
}

func (c *reviewCmd) setFlags(fs *flag.FlagSet) {
	c.action.setFlags(fs)
	fs.StringVar(&c.message, "m", "", "post `message` on each change")
}

// acceptsFlagLikeArgs marks review as the one command whose positional
// arguments may look like flags, namely the -1 and -2 vote shorthands.
func (c *reviewCmd) acceptsFlagLikeArgs() {}

func (c *reviewCmd) run(ctx context.Context, args []string) error {
	votes, rest, err := parseVotes(args)
	if err != nil {
		return err
	}
	if len(votes) == 0 && c.message == "" {
		return fmt.Errorf("nothing to do: give a vote such as +2 or a message with -m")
	}
	changes, err := c.inputChanges(ctx, rest)
	if err != nil {
		return err
	}
	var self *gerrit.AccountInfo
	if len(votes) > 0 {
		// Knowing who we are is what makes an already-cast vote
		// distinguishable from someone else's.
		if self, err = c.self(ctx); err != nil {
			return err
		}
	}
	return c.apply(ctx, changes, func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error) {
		todo := make(map[string]int)
		for name, v := range votes {
			if myVote(ch, name, self) != v {
				todo[name] = v
			}
		}
		if len(todo) == 0 && c.message == "" {
			return skip("already %s", describeVotes(votes)), nil
		}
		var desc []string
		if len(todo) > 0 {
			desc = append(desc, "set "+describeVotes(todo))
		}
		if c.message != "" {
			desc = append(desc, "post a message")
		}
		in := &gerrit.ReviewInput{Message: c.message, Labels: todo}
		return plan{
			desc: strings.Join(desc, " and "),
			do: func(ctx context.Context) error {
				client, err := c.gerrit()
				if err != nil {
					return err
				}
				return client.SetReview(ctx, changeID(ch), "current", in)
			},
		}, nil
	})
}

// votePat matches the value of a vote, as in "Code-Review=+2", where
// the sign is optional because the label name has already made it clear
// that a vote is meant.
var votePat = regexp.MustCompile(`^[+-]?[0-9]+$`)

// bareVotePat matches a vote written on its own, as in "+2". The sign
// is required, so that a change number is never mistaken for a vote;
// "0" needs none, since there is no change numbered 0.
var bareVotePat = regexp.MustCompile(`^([+-][0-9]+|0)$`)

// labelNamePat matches a Gerrit label name.
var labelNamePat = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// parseVotes picks the votes out of args, returning the other arguments
// unchanged for the caller to interpret as changes. A vote is either
// Label=value or a bare value, which means Code-Review.
func parseVotes(args []string) (map[string]int, []string, error) {
	votes := make(map[string]int)
	var rest []string
	for _, a := range args {
		name, value, hasValue := strings.Cut(a, "=")
		switch {
		case hasValue && labelNamePat.MatchString(name):
			v, err := parseVote(value)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid vote %q: %v", a, err)
			}
			votes[name] = v
		case !hasValue && bareVotePat.MatchString(a):
			v, err := parseVote(a)
			if err != nil {
				return nil, nil, fmt.Errorf("invalid vote %q: %v", a, err)
			}
			votes["Code-Review"] = v
		case strings.HasPrefix(a, "-"):
			// Review is the one command that lets a positional
			// argument look like a flag, so it must report a mistyped
			// one itself rather than take it for a change.
			return nil, nil, fmt.Errorf("unknown flag or invalid vote %q", a)
		default:
			rest = append(rest, a)
		}
	}
	return votes, rest, nil
}

func parseVote(s string) (int, error) {
	if !votePat.MatchString(s) {
		return 0, fmt.Errorf("a vote must be a number such as +2 or -1")
	}
	return strconv.Atoi(strings.TrimPrefix(s, "+"))
}

// myVote returns the value of self's vote on the given label of ch, or
// 0 if they have not voted, which is also what a vote of 0 means.
func myVote(ch *gerrit.ChangeInfo, label string, self *gerrit.AccountInfo) int {
	for _, a := range ch.Labels[label].All {
		if a.AccountID == self.AccountID {
			return a.Value
		}
	}
	return 0
}

// describeVotes renders votes for the actions' output, as in
// "Code-Review+2 Verified+1".
func describeVotes(votes map[string]int) string {
	names := slices.Sorted(maps.Keys(votes))
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = fmt.Sprintf("%s%+d", name, votes[name])
	}
	return strings.Join(parts, " ")
}
