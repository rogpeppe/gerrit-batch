package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

// plan says what an action will do to a single change. If do is nil
// there is nothing to do, and desc says why not.
type plan struct {
	// desc describes the operation in the imperative, such as
	// "set Code-Review+2", so that it reads correctly both on its own
	// and after "would".
	desc string

	do func(ctx context.Context) error
}

// skip returns a plan that does nothing because the change is already
// in the wanted state.
func skip(format string, args ...any) plan {
	return plan{desc: fmt.Sprintf(format, args...)}
}

// planFunc decides what to do to one change.
type planFunc func(ctx context.Context, ch *gerrit.ChangeInfo) (plan, error)

// apply applies an action to each change in turn, reporting what it
// does as it goes.
//
// The changes are processed in the order given, which for a chain means
// from the bottom up, and, unless -k was given, the first error stops
// the batch: further changes in a chain usually depend on the one that
// failed, so carrying on would compound the damage.
func (a *action) apply(ctx context.Context, changes []*gerrit.ChangeInfo, planFor planFunc) error {
	if len(changes) == 0 {
		return fmt.Errorf("no changes to operate on")
	}
	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()
	var failed int
	for i, ch := range changes {
		p, err := planFor(ctx, ch)
		if err == nil && p.do != nil && !a.dryRun {
			err = p.do(ctx)
		}
		if err != nil {
			failed++
			out.Flush()
			fmt.Fprintf(os.Stderr, "gerrit-batch: %s: %v\n", changeDesc(ch), err)
			if !a.keepGoing {
				reportRemaining(changes[i+1:])
				return fmt.Errorf("stopped at change %d after %d of %d changes", ch.Number, i, len(changes))
			}
			continue
		}
		switch {
		case p.do == nil:
			fmt.Fprintf(out, "%s: skipped: %s\n", changeDesc(ch), p.desc)
		case a.dryRun:
			fmt.Fprintf(out, "%s: would %s\n", changeDesc(ch), p.desc)
		default:
			fmt.Fprintf(out, "%s: %s\n", changeDesc(ch), p.desc)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d changes failed", failed, len(changes))
	}
	return nil
}

// changeDesc identifies a change in the actions' output.
func changeDesc(ch *gerrit.ChangeInfo) string {
	return fmt.Sprintf("%d %s", ch.Number, ch.Subject)
}

// reportRemaining tells the user which changes were left untouched when
// a batch stopped early, so that they can pick up where it left off.
func reportRemaining(rest []*gerrit.ChangeInfo) {
	if len(rest) == 0 {
		return
	}
	nums := make([]string, len(rest))
	for i, ch := range rest {
		nums[i] = strconv.Itoa(ch.Number)
	}
	fmt.Fprintf(os.Stderr, "gerrit-batch: not processed: %s\n", strings.Join(nums, " "))
}

// confirm asks for confirmation before an action that is hard to
// undo. It does nothing unless there is a terminal to ask on, so it
// never blocks a script or a pipeline whose output is redirected.
func (a *action) confirm(changes []*gerrit.ChangeInfo, verb string, yes bool) error {
	if yes || a.dryRun || len(changes) < 2 || !isTerminal(os.Stdout) {
		return nil
	}
	// Standard input is usually the selector's pipe, so ask on the
	// terminal itself.
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	defer tty.Close()
	fmt.Fprintf(tty, "About to %s %d changes:\n", verb, len(changes))
	for _, ch := range changes {
		fmt.Fprintf(tty, "\t%s\n", changeDesc(ch))
	}
	fmt.Fprintf(tty, "Continue? [y/N] ")
	line, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil {
		return fmt.Errorf("cannot read confirmation: %v", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	return fmt.Errorf("cancelled")
}

// changeID returns the identifier to use for a change in a REST
// request.
func changeID(ch *gerrit.ChangeInfo) string {
	return strconv.Itoa(ch.Number)
}
