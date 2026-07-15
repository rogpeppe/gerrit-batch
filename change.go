package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

// changeOptions are the Gerrit query options needed to fill in
// everything gerrit-batch displays or checks before acting.
var changeOptions = []string{gerrit.DetailedLabels, gerrit.DetailedAccounts, gerrit.CurrentRevision}

// changeIDPat matches a Gerrit Change-Id.
var changeIDPat = regexp.MustCompile(`^I[0-9a-fA-F]{40}$`)

// inputChanges returns the changes an action should operate on: those
// named by args, or, if there are none, those read from standard input.
// When there are no arguments and standard input is a terminal, it
// falls back to the chain of changes containing the current checkout's
// HEAD, which makes the common case a single command.
func (g *globals) inputChanges(ctx context.Context, args []string) ([]*gerrit.ChangeInfo, error) {
	if len(args) == 0 && isTerminal(os.Stdin) {
		return headChain(ctx, g)
	}
	var refs []string
	if len(args) > 0 {
		refs = args
	} else {
		var err error
		if refs, err = readChangeRefs(os.Stdin); err != nil {
			return nil, err
		}
	}
	if len(refs) == 0 {
		return nil, nil
	}
	nums, err := g.resolveChanges(ctx, refs)
	if err != nil {
		return nil, err
	}
	return g.changeDetails(ctx, nums)
}

// resolveChanges resolves each of the given change references to a
// change number.
func (g *globals) resolveChanges(ctx context.Context, refs []string) ([]int, error) {
	nums := make([]int, len(refs))
	for i, ref := range refs {
		n, err := g.resolveChange(ctx, ref)
		if err != nil {
			return nil, err
		}
		nums[i] = n
	}
	return nums, nil
}

// resolveChange resolves a change reference to a change number. The
// reference may be a change number, a Change-Id, a Gerrit change URL,
// or a git commit-ish in the current checkout whose commit message
// carries a Change-Id footer.
func (g *globals) resolveChange(ctx context.Context, ref string) (int, error) {
	if n, err := strconv.Atoi(ref); err == nil {
		if n <= 0 {
			return 0, fmt.Errorf("invalid change number %q", ref)
		}
		return n, nil
	}
	if n, ok := changeNumberFromURL(ref); ok {
		return n, nil
	}
	id := ref
	if !changeIDPat.MatchString(id) {
		var err error
		if id, err = changeIDForRef(ref); err != nil {
			return 0, err
		}
	}
	return g.changeNumberForChangeID(ctx, id)
}

// changeNumberForChangeID returns the number of the change with the
// given Change-Id.
func (g *globals) changeNumberForChangeID(ctx context.Context, id string) (int, error) {
	client, err := g.gerrit()
	if err != nil {
		return 0, err
	}
	changes, err := client.QueryChanges(ctx, "change:"+id)
	if err != nil {
		return 0, err
	}
	switch len(changes) {
	case 0:
		return 0, fmt.Errorf("no change found with Change-Id %s%s", id, g.anonymousHint())
	case 1:
		return changes[0].Number, nil
	}
	// The same Change-Id can appear on several branches, so prefer the
	// only open one if there is exactly one.
	var open []*gerrit.ChangeInfo
	for _, ch := range changes {
		if ch.Status == "NEW" {
			open = append(open, ch)
		}
	}
	if len(open) == 1 {
		return open[0].Number, nil
	}
	nums := make([]string, len(changes))
	for i, ch := range changes {
		nums[i] = fmt.Sprintf("%d (%s)", ch.Number, ch.Branch)
	}
	return 0, fmt.Errorf("Change-Id %s is ambiguous: it matches changes %s", id, strings.Join(nums, ", "))
}

// changeNumberFromURL returns the change number in a Gerrit change URL
// such as https://review.example.org/c/proj/+/551234/3.
func changeNumberFromURL(s string) (int, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return 0, false
	}
	f := strings.Split(strings.Trim(u.Path, "/"), "/")
	// The canonical form is /c/<project>/+/<number>[/<patchset>], so
	// the number follows the "+" element when there is one.
	for i, elem := range f {
		if elem == "+" && i+1 < len(f) {
			n, err := strconv.Atoi(f[i+1])
			return n, err == nil && n > 0
		}
	}
	// The older and shortened forms are /c/<number> and /<number>.
	for _, elem := range f {
		if n, err := strconv.Atoi(elem); err == nil && n > 0 {
			return n, true
		}
	}
	return 0, false
}

// changeDetails looks up the given changes, keeping them in the order
// asked for.
func (g *globals) changeDetails(ctx context.Context, nums []int) ([]*gerrit.ChangeInfo, error) {
	if len(nums) == 0 {
		return nil, nil
	}
	byNum, err := g.queryChanges(ctx, nums, "")
	if err != nil {
		return nil, err
	}
	changes := make([]*gerrit.ChangeInfo, len(nums))
	for i, n := range nums {
		ch, ok := byNum[n]
		if !ok {
			return nil, fmt.Errorf("change %d not found%s", n, g.anonymousHint())
		}
		changes[i] = ch
	}
	return changes, nil
}

// queryChanges looks up the given changes, keeping only those matching
// the given Gerrit query if it is not empty. It makes a single request
// however many changes there are.
func (g *globals) queryChanges(ctx context.Context, nums []int, filter string) (map[int]*gerrit.ChangeInfo, error) {
	client, err := g.gerrit()
	if err != nil {
		return nil, err
	}
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = "change:" + strconv.Itoa(n)
	}
	q := "(" + strings.Join(parts, " OR ") + ")"
	if filter != "" {
		q += " AND (" + filter + ")"
	}
	changes, err := client.QueryChanges(ctx, q, changeOptions...)
	if err != nil {
		return nil, err
	}
	byNum := make(map[int]*gerrit.ChangeInfo, len(changes))
	for _, ch := range changes {
		byNum[ch.Number] = ch
	}
	return byNum, nil
}

// readChangeRefs reads change references from r in the format written
// by the selectors: one change per line, the change reference being the
// first white-space-separated field and the rest of the line being
// human-readable context. Blank lines and comments are ignored.
func readChangeRefs(r io.Reader) ([]string, error) {
	var refs []string
	scan := bufio.NewScanner(r)
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		refs = append(refs, strings.Fields(line)[0])
	}
	if err := scan.Err(); err != nil {
		return nil, fmt.Errorf("cannot read changes from standard input: %v", err)
	}
	return refs, nil
}

// isTerminal reports whether f is attached to a terminal.
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}
