package main

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type setCmd struct {
	action
}

func (c *setCmd) usage() string { return "set [flags] attr[=value]... [change...]" }

func (c *setCmd) short() string { return "set attributes of changes" }

func (c *setCmd) long() string {
	return `
Set changes attributes of each change. The attributes are:

	private[=BOOL]   whether the change is private
	wip[=BOOL]       whether the change is a work in progress
	topic=NAME       the change's topic; topic= clears it
	hashtag=NAME     add a hashtag; hashtag=-NAME removes one

A bare attribute means true, so "set private" makes changes private and
"set private=false" makes them public again.

	gerrit-batch chain -after HEAD | gerrit-batch set private
	gerrit-batch chain | gerrit-batch set topic=fs-loader

Any argument that is not an attribute names a change to operate on. If
no changes are named, they are read from standard input, or, when
standard input is a terminal, taken from the chain containing HEAD.

A change that already has the wanted attributes is skipped.
`
}

func (c *setCmd) run(ctx context.Context, args []string) error {
	attrs, rest, err := parseAttrs(args)
	if err != nil {
		return err
	}
	changes, err := c.inputChanges(ctx, rest)
	if err != nil {
		return err
	}
	return c.apply(ctx, changes, func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error) {
		return attrs.plan(c.globals, ch)
	})
}

// attrs holds the change attributes named on the command line. A nil
// pointer means the attribute was not mentioned and is to be left
// alone.
type attrs struct {
	private *bool
	wip     *bool
	topic   *string
	add     []string
	remove  []string
}

// parseAttrs picks the attributes out of args, returning the other
// arguments unchanged for the caller to interpret as changes.
func parseAttrs(args []string) (*attrs, []string, error) {
	a := new(attrs)
	var rest []string
	for _, arg := range args {
		name, value, hasValue := strings.Cut(arg, "=")
		switch name {
		case "private", "wip":
			v := true
			if hasValue {
				var err error
				if v, err = strconv.ParseBool(value); err != nil {
					return nil, nil, fmt.Errorf("invalid value for %s in %q: want true or false", name, arg)
				}
			}
			if name == "private" {
				a.private = &v
			} else {
				a.wip = &v
			}
		case "topic":
			if !hasValue {
				return nil, nil, fmt.Errorf("topic needs a value: use topic=NAME, or topic= to clear it")
			}
			a.topic = &value
		case "hashtag":
			if !hasValue {
				return nil, nil, fmt.Errorf("hashtag needs a value: use hashtag=NAME, or hashtag=-NAME to remove one")
			}
			if tag, ok := strings.CutPrefix(value, "-"); ok {
				a.remove = append(a.remove, tag)
			} else {
				a.add = append(a.add, value)
			}
		default:
			if hasValue {
				return nil, nil, fmt.Errorf("unknown attribute %q", name)
			}
			rest = append(rest, arg)
		}
	}
	if a.private == nil && a.wip == nil && a.topic == nil && len(a.add) == 0 && len(a.remove) == 0 {
		return nil, nil, fmt.Errorf("no attributes given: try private, wip, topic=NAME or hashtag=NAME")
	}
	return a, rest, nil
}

// plan works out what needs changing on ch to give it the wanted
// attributes.
func (a *attrs) plan(g *globals, ch *gerrit.ChangeInfo) (plan, error) {
	var descs []string
	var ops []func(ctx context.Context, client *gerrit.Client) error
	id := changeID(ch)

	if a.private != nil && *a.private != ch.IsPrivate {
		private := *a.private
		descs = append(descs, map[bool]string{true: "make it private", false: "make it public"}[private])
		ops = append(ops, func(ctx context.Context, client *gerrit.Client) error {
			return client.SetPrivate(ctx, id, private)
		})
	}
	if a.wip != nil && *a.wip != ch.WorkInProgress {
		wip := *a.wip
		descs = append(descs, map[bool]string{true: "mark it a work in progress", false: "mark it ready for review"}[wip])
		ops = append(ops, func(ctx context.Context, client *gerrit.Client) error {
			return client.SetWorkInProgress(ctx, id, wip)
		})
	}
	if a.topic != nil && *a.topic != ch.Topic {
		topic := *a.topic
		if topic == "" {
			descs = append(descs, "clear its topic")
		} else {
			descs = append(descs, fmt.Sprintf("set its topic to %s", topic))
		}
		ops = append(ops, func(ctx context.Context, client *gerrit.Client) error {
			return client.SetTopic(ctx, id, topic)
		})
	}
	var add, remove []string
	for _, tag := range a.add {
		if !slices.Contains(ch.Hashtags, tag) {
			add = append(add, tag)
		}
	}
	for _, tag := range a.remove {
		if slices.Contains(ch.Hashtags, tag) {
			remove = append(remove, tag)
		}
	}
	if len(add) > 0 || len(remove) > 0 {
		for _, tag := range add {
			descs = append(descs, "add hashtag "+tag)
		}
		for _, tag := range remove {
			descs = append(descs, "remove hashtag "+tag)
		}
		ops = append(ops, func(ctx context.Context, client *gerrit.Client) error {
			return client.SetHashtags(ctx, id, add, remove)
		})
	}
	if len(ops) == 0 {
		return skip("already as wanted"), nil
	}
	return plan{
		desc: strings.Join(descs, " and "),
		do: func(ctx context.Context) error {
			client, err := g.gerrit()
			if err != nil {
				return err
			}
			for _, op := range ops {
				if err := op(ctx, client); err != nil {
					return err
				}
			}
			return nil
		},
	}, nil
}
