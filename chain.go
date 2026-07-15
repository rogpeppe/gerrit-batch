package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

type chainCmd struct {
	*globals
	from    string
	after   string
	to      string
	before  string
	reverse bool
	all     bool
	jsonOut bool
}

func (c *chainCmd) usage() string { return "chain [flags] [change]" }

func (c *chainCmd) short() string { return "print the chain of changes containing a change" }

func (c *chainCmd) long() string {
	return `
Chain prints the chain of changes containing the given change (HEAD by
default), oldest first, one per line. The chain is derived from the
parent relationship between the changes' commits, as Gerrit reports it.

A change may be named by its number, its Change-Id, its URL, or a git
commit-ish in the current checkout whose commit message has a Change-Id
footer.

Only open changes are printed unless -all is given; merged ancestors and
abandoned changes are left out.

Each line holds the change number, then a tab, then human-readable
context: the change's position in the chain, its state (N new, M merged,
A abandoned, with P for private and W for work in progress), the votes
on it and its subject. Actions read only the first field, so the output
can be filtered with tools such as grep and head:

	gerrit-batch chain | grep cmd/cue | gerrit-batch review +2
`
}

func (c *chainCmd) setFlags(fs *flag.FlagSet) {
	c.globals.setFlags(fs)
	fs.StringVar(&c.from, "from", "", "start at `change`, inclusive")
	fs.StringVar(&c.after, "after", "", "start just above `change`, exclusive")
	fs.StringVar(&c.to, "to", "", "end at `change`, inclusive")
	fs.StringVar(&c.before, "before", "", "end just below `change`, exclusive")
	fs.BoolVar(&c.reverse, "r", false, "reverse the order, printing the newest change first")
	fs.BoolVar(&c.all, "all", false, "include merged and abandoned changes")
	fs.BoolVar(&c.jsonOut, "json", false, "print one JSON object per change instead of a text line")
}

func (c *chainCmd) run(ctx context.Context, args []string) error {
	if len(args) > 1 {
		return fmt.Errorf("too many arguments: chain takes at most one change")
	}
	ref := "HEAD"
	if len(args) == 1 {
		ref = args[0]
	}
	changes, err := c.chain(ctx, ref)
	if err != nil {
		return err
	}
	return writeChanges(os.Stdout, changes, c.jsonOut, c.serverURL())
}

// headChain returns the open changes in the chain containing the
// current checkout's HEAD, oldest first. It is what the actions fall
// back to when they are given no changes.
func headChain(ctx context.Context, g *globals) ([]*gerrit.ChangeInfo, error) {
	c := &chainCmd{globals: g}
	return c.chain(ctx, "HEAD")
}

// chain returns the changes of the chain containing the change named by
// ref, after applying the slicing and filtering flags.
func (c *chainCmd) chain(ctx context.Context, ref string) ([]*gerrit.ChangeInfo, error) {
	if c.from != "" && c.after != "" {
		return nil, fmt.Errorf("cannot use both -from and -after")
	}
	if c.to != "" && c.before != "" {
		return nil, fmt.Errorf("cannot use both -to and -before")
	}
	anchor, err := c.resolveChange(ctx, ref)
	if err != nil {
		return nil, err
	}
	bounds, err := c.resolveBounds(ctx)
	if err != nil {
		return nil, err
	}
	// When the chain forks above the anchor, an upper bound says which
	// branch is wanted.
	chain, err := c.fullChain(ctx, anchor, bounds.top())
	if err != nil {
		return nil, err
	}
	if chain, err = bounds.slice(chain); err != nil {
		return nil, err
	}
	if !c.all {
		chain = slices.DeleteFunc(chain, func(ch *gerrit.ChangeInfo) bool {
			return ch.Status != "NEW"
		})
	}
	if c.reverse {
		slices.Reverse(chain)
	}
	return chain, nil
}

// bounds holds the changes named by the slicing flags, resolved to
// change numbers. A zero value means the flag was not given.
type bounds struct {
	from   int
	after  int
	to     int
	before int
}

// top returns the change bounding the top of the chain, if any.
func (b bounds) top() int {
	return max(b.to, b.before)
}

func (c *chainCmd) resolveBounds(ctx context.Context) (bounds, error) {
	var b bounds
	for _, f := range []struct {
		name string
		ref  string
		n    *int
	}{
		{"from", c.from, &b.from},
		{"after", c.after, &b.after},
		{"to", c.to, &b.to},
		{"before", c.before, &b.before},
	} {
		if f.ref == "" {
			continue
		}
		n, err := c.resolveChange(ctx, f.ref)
		if err != nil {
			return bounds{}, fmt.Errorf("-%s: %v", f.name, err)
		}
		*f.n = n
	}
	return b, nil
}

// slice restricts a chain to the range named by the flags.
func (b bounds) slice(chain []*gerrit.ChangeInfo) ([]*gerrit.ChangeInfo, error) {
	lo, hi := 0, len(chain)
	for _, f := range []struct {
		name  string
		n     int
		apply func(i int)
	}{
		{"from", b.from, func(i int) { lo = i }},
		{"after", b.after, func(i int) { lo = i + 1 }},
		{"to", b.to, func(i int) { hi = i + 1 }},
		{"before", b.before, func(i int) { hi = i }},
	} {
		if f.n == 0 {
			continue
		}
		i := slices.IndexFunc(chain, func(ch *gerrit.ChangeInfo) bool {
			return ch.Number == f.n
		})
		if i < 0 {
			return nil, fmt.Errorf("-%s: change %d is not in the chain", f.name, f.n)
		}
		f.apply(i)
	}
	if lo >= hi {
		return nil, nil
	}
	return chain[lo:hi], nil
}

// fullChain returns every change in the chain containing the anchor
// change, oldest first. If the chain forks above the anchor, top names
// a change on the wanted branch, or is zero if there is no such hint.
func (c *chainCmd) fullChain(ctx context.Context, anchor, top int) ([]*gerrit.ChangeInfo, error) {
	client, err := c.gerrit()
	if err != nil {
		return nil, err
	}
	related, err := client.RelatedChanges(ctx, strconv.Itoa(anchor), "current")
	if err != nil {
		return nil, c.hintNotFound(err)
	}
	if len(related) == 0 {
		// The change has no relatives, so it is a chain by itself.
		return c.changeDetails(ctx, []int{anchor})
	}
	nums := make([]int, len(related))
	for i, r := range related {
		nums[i] = r.Number
		if r.Revision != r.CurrentRevision && r.CurrentRevision != 0 {
			fmt.Fprintf(os.Stderr, "gerrit-batch: warning: change %d is in the chain at patch set %d but its current patch set is %d; the chain may need rebasing\n",
				r.Number, r.Revision, r.CurrentRevision)
		}
	}
	details, err := c.changeDetails(ctx, nums)
	if err != nil {
		return nil, err
	}
	byNum := make(map[int]*gerrit.ChangeInfo, len(details))
	for _, ch := range details {
		byNum[ch.Number] = ch
	}
	path, err := walkChain(related, byNum, anchor, top)
	if err != nil {
		return nil, err
	}
	chain := make([]*gerrit.ChangeInfo, len(path))
	for i, n := range path {
		chain[i] = byNum[n]
	}
	return chain, nil
}

// walkChain returns the numbers of the changes on the linear path
// through the anchor change, oldest first, given the related changes
// that Gerrit reported.
func walkChain(related []gerrit.RelatedChange, byNum map[int]*gerrit.ChangeInfo, anchor, top int) ([]int, error) {
	g := newRelatedGraph(related)
	start, ok := g.byNumber[anchor]
	if !ok {
		return nil, fmt.Errorf("change %d does not appear among its own related changes", anchor)
	}
	// Walk down to the oldest ancestor. A commit has one parent
	// within the chain, so there is never a choice to make here.
	var path []int
	for r := start; ; {
		path = append(path, r.Number)
		p, ok := g.parent(r)
		if !ok {
			break
		}
		r = p
	}
	slices.Reverse(path)
	// Walk up to the newest descendant, where the chain may fork.
	for r := start; ; {
		next, err := g.child(r, byNum, top)
		if err != nil {
			return nil, err
		}
		if next == nil {
			break
		}
		path = append(path, next.Number)
		r = *next
	}
	return path, nil
}

// relatedGraph is the graph of commit ancestry between related changes.
type relatedGraph struct {
	byCommit map[string]gerrit.RelatedChange
	byNumber map[int]gerrit.RelatedChange
	children map[string][]gerrit.RelatedChange
}

func newRelatedGraph(related []gerrit.RelatedChange) *relatedGraph {
	g := &relatedGraph{
		byCommit: make(map[string]gerrit.RelatedChange, len(related)),
		byNumber: make(map[int]gerrit.RelatedChange, len(related)),
		children: make(map[string][]gerrit.RelatedChange),
	}
	for _, r := range related {
		g.byCommit[r.Commit.Commit] = r
		g.byNumber[r.Number] = r
	}
	for _, r := range related {
		for _, p := range r.Commit.Parents {
			if _, ok := g.byCommit[p.Commit]; ok {
				g.children[p.Commit] = append(g.children[p.Commit], r)
			}
		}
	}
	// Gerrit lists related changes newest first; sorting the children
	// keeps the error messages and any traversal order stable.
	for _, cs := range g.children {
		slices.SortFunc(cs, func(a, b gerrit.RelatedChange) int {
			return a.Number - b.Number
		})
	}
	return g
}

// parent returns the change below r in the chain.
func (g *relatedGraph) parent(r gerrit.RelatedChange) (gerrit.RelatedChange, bool) {
	for _, p := range r.Commit.Parents {
		if pr, ok := g.byCommit[p.Commit]; ok {
			return pr, true
		}
	}
	return gerrit.RelatedChange{}, false
}

// child returns the change above r in the chain, or nil if there is
// none. If more than one change sits on top of r the chain forks; then
// the branch holding the change numbered top is taken, or, if there is
// no such hint, it is an error, because guessing could act on the wrong
// changes.
func (g *relatedGraph) child(r gerrit.RelatedChange, byNum map[int]*gerrit.ChangeInfo, top int) (*gerrit.RelatedChange, error) {
	candidates := g.children[r.Commit.Commit]
	if len(candidates) <= 1 {
		// There is no choice to make, so follow the chain whatever
		// state the change is in: an abandoned one still holds the
		// chain together for -all.
		if len(candidates) == 0 {
			return nil, nil
		}
		return &candidates[0], nil
	}
	// The chain forks, so narrow it down. An abandoned change is a
	// dead end rather than a branch worth considering.
	live := slices.DeleteFunc(slices.Clone(candidates), func(c gerrit.RelatedChange) bool {
		info, ok := byNum[c.Number]
		return ok && info.Status == "ABANDONED"
	})
	if len(live) == 1 {
		return &live[0], nil
	}
	if len(live) == 0 {
		return nil, nil
	}
	if top != 0 {
		var wanted []gerrit.RelatedChange
		for _, c := range live {
			if g.reaches(c, top) {
				wanted = append(wanted, c)
			}
		}
		if len(wanted) == 1 {
			return &wanted[0], nil
		}
	}
	branches := make([]string, len(live))
	for i, c := range live {
		subject := c.Commit.Subject
		if info, ok := byNum[c.Number]; ok {
			subject = info.Subject
		}
		branches[i] = fmt.Sprintf("\t%d\t%s", c.Number, subject)
	}
	return nil, fmt.Errorf("the chain forks above change %d, so it is ambiguous; it continues into each of:\n%s\nuse -to or -before to choose one",
		r.Number, strings.Join(branches, "\n"))
}

// reaches reports whether the change numbered target is r or sits above it.
func (g *relatedGraph) reaches(r gerrit.RelatedChange, target int) bool {
	if r.Number == target {
		return true
	}
	for _, c := range g.children[r.Commit.Commit] {
		if g.reaches(c, target) {
			return true
		}
	}
	return false
}
