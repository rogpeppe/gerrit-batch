// Gerrit-batch applies an operation to a set of related Gerrit changes,
// most commonly a chain of changes stacked on top of one another.
//
// Usage:
//
//	gerrit-batch <command> [flags] [arguments]
//
// Selector commands print a list of changes, one per line; action
// commands read such a list and apply an operation to each change in
// turn, so the two are joined with a pipe:
//
//	gerrit-batch chain | gerrit-batch review Code-Review=+2
//
// Actions apply to changes from the bottom (oldest) of the chain to the
// top (newest). Run "gerrit-batch help <command>" for the details of
// each command.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"text/tabwriter"
)

// commands holds the constructor for each subcommand, keyed by name.
var commands = map[string]func() command{
	// Selectors.
	"chain": func() command { return &chainCmd{globals: new(globals)} },
	"match": func() command { return &matchCmd{globals: new(globals)} },
	"while": func() command { return &whileCmd{globals: new(globals)} },

	// Actions.
	"review":   func() command { return &reviewCmd{action: newAction()} },
	"submit":   func() command { return &submitCmd{action: newAction()} },
	"set":      func() command { return &setCmd{action: newAction()} },
	"reviewer": func() command { return &reviewerCmd{action: newAction()} },
	"abandon":  func() command { return &abandonCmd{action: newAction()} },
	"restore":  func() command { return &restoreCmd{action: newAction()} },
}

func main() {
	os.Exit(main1())
}

func main1() int {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		return 2
	}
	name := os.Args[1]
	if name == "help" || name == "-h" || name == "-help" || name == "--help" {
		return help(os.Args[2:])
	}
	newCmd := commands[name]
	if newCmd == nil {
		fmt.Fprintf(os.Stderr, "gerrit-batch: unknown command %q\n", name)
		usage(os.Stderr)
		return 2
	}
	c := newCmd()
	fs := newFlagSet(c)
	args := os.Args[2:]
	if hasHelpFlag(args) {
		printCommandHelp(os.Stdout, c, fs)
		return 0
	}
	flagArgs, rest := splitFlags(fs, args, acceptsFlagLikeArgs(c))
	if err := fs.Parse(flagArgs); err != nil {
		// The flag package has already reported the error.
		return 2
	}

	// Interrupting a batch part way through is expected, so make
	// Ctrl-C cancel any request in flight rather than kill the
	// process, letting the command report what it did.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := c.run(ctx, rest); err != nil {
		fmt.Fprintf(os.Stderr, "gerrit-batch: %v\n", err)
		return 1
	}
	return 0
}

// command is implemented by each subcommand.
type command interface {
	// usage returns the command's usage line, without the program name.
	usage() string

	// short returns a one-line description of the command.
	short() string

	// long returns a full description of the command.
	long() string

	// setFlags registers the command's flags, which must include the
	// global ones.
	setFlags(fs *flag.FlagSet)

	// run runs the command with the given positional arguments.
	run(ctx context.Context, args []string) error
}

// globals holds the flags accepted by every subcommand, along with the
// state shared between them.
//
// It is embedded by pointer so that a command can hand its flags and
// its cached client to a helper without copying them.
type globals struct {
	dryRun  bool
	verbose bool
	server  string

	client clientCache
}

func (g *globals) setFlags(fs *flag.FlagSet) {
	fs.BoolVar(&g.dryRun, "n", false, "print the operations that would be performed, without performing them")
	fs.BoolVar(&g.verbose, "v", false, "log REST requests to standard error")
	fs.StringVar(&g.server, "g", "", "Gerrit server `url` (default from $GERRIT_BATCH_SERVER or the git origin remote)")
}

// action holds the flags accepted by every action subcommand.
type action struct {
	*globals
	keepGoing bool
}

func newAction() action {
	return action{globals: new(globals)}
}

func (a *action) setFlags(fs *flag.FlagSet) {
	a.globals.setFlags(fs)
	fs.BoolVar(&a.keepGoing, "k", false, "keep going after an error instead of stopping at the first one")
}

// splitFlags partitions args into the arguments to be parsed by fs and
// the remaining positional arguments.
//
// Unlike [flag.FlagSet.Parse], it allows flags and positional arguments
// to be interleaved, as in "review Code-Review=+1 -m message". A "--"
// argument makes everything after it positional.
//
// If loose is true, an argument that looks like a flag but that fs does
// not define is treated as positional, which is what lets the review
// command take its "-1" and "-2" vote shorthands. Otherwise it is left
// for fs to reject, so that a mistyped flag is reported rather than
// quietly taken for a change reference.
func splitFlags(fs *flag.FlagSet, args []string, loose bool) (flagArgs, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return flagArgs, append(rest, args[i+1:]...)
		}
		name, ok := flagName(a)
		if !ok {
			rest = append(rest, a)
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			if loose {
				rest = append(rest, a)
			} else {
				flagArgs = append(flagArgs, a)
			}
			continue
		}
		flagArgs = append(flagArgs, a)
		if strings.Contains(a, "=") || isBoolFlag(f) {
			continue
		}
		// The flag's value is in the next argument.
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	return flagArgs, rest
}

// acceptsFlagLikeArgs reports whether c takes positional arguments that
// look like flags, which only review does.
func acceptsFlagLikeArgs(c command) bool {
	_, ok := c.(interface{ acceptsFlagLikeArgs() })
	return ok
}

// hasHelpFlag reports whether args asks for help. The flag package
// treats -h as a request for help only when no flag of that name is
// defined, which splitFlags cannot see, so it is recognized here.
func hasHelpFlag(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// flagName returns the name of the flag in the argument a, reporting
// whether a has the syntax of a flag at all.
func flagName(a string) (string, bool) {
	if len(a) < 2 || a[0] != '-' {
		return "", false
	}
	a = a[1:]
	if a[0] == '-' {
		a = a[1:]
	}
	name, _, _ := strings.Cut(a, "=")
	if name == "" {
		return "", false
	}
	return name, true
}

// isBoolFlag reports whether f may be given without a value.
func isBoolFlag(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

func newFlagSet(c command) *flag.FlagSet {
	fs := flag.NewFlagSet("gerrit-batch", flag.ContinueOnError)
	fs.Usage = func() {
		printCommandHelp(os.Stderr, c, fs)
	}
	c.setFlags(fs)
	return fs
}

func help(args []string) int {
	if len(args) == 0 {
		usage(os.Stdout)
		return 0
	}
	newCmd := commands[args[0]]
	if newCmd == nil {
		fmt.Fprintf(os.Stderr, "gerrit-batch: unknown command %q\n", args[0])
		return 2
	}
	c := newCmd()
	printCommandHelp(os.Stdout, c, newFlagSet(c))
	return 0
}

func printCommandHelp(w io.Writer, c command, fs *flag.FlagSet) {
	fmt.Fprintf(w, "usage: gerrit-batch %s\n\n%s\n\nFlags:\n", c.usage(), strings.TrimSpace(c.long()))
	fs.SetOutput(w)
	fs.PrintDefaults()
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: gerrit-batch <command> [flags] [arguments]

Gerrit-batch applies an operation to a set of related Gerrit changes.
Selectors print a list of changes and actions apply an operation to
each change in such a list, so the two are joined with a pipe:

	gerrit-batch chain | gerrit-batch review Code-Review=+2

Actions read their changes from standard input, or from their
arguments, or, when neither is given, from the chain of changes
containing the current git checkout's HEAD. Changes are always
processed from the bottom (oldest) of the chain upwards.

Selectors:

`)
	printCommands(w, []string{"chain", "match", "while"})
	fmt.Fprint(w, "\nActions:\n\n")
	printCommands(w, []string{"review", "submit", "set", "reviewer", "abandon", "restore"})
	fmt.Fprint(w, `
Global flags, accepted after any command name:

    -n        print the operations that would be performed, without performing them
    -k        keep going after an error (actions only)
    -g url    the Gerrit server to talk to
    -v        log REST requests to standard error

Run "gerrit-batch help <command>" for more information about a command.
`)
}

func printCommands(w io.Writer, names []string) {
	sort.Strings(names)
	tw := tabwriter.NewWriter(w, 0, 4, 4, ' ', 0)
	for _, name := range names {
		c := commands[name]()
		fmt.Fprintf(tw, "    %s\t%s\n", name, c.short())
	}
	tw.Flush()
}
