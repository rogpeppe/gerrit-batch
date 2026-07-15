package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

// writeChanges writes changes in the format read by the actions: one
// change per line, the change number being the first
// white-space-separated field, followed by human-readable context which
// the actions ignore. For example:
//
//	551234	1/3  N  [CR+2 V+1] cue/load: support loading from a fs.FS
//	551235	2/3  NP [CR+2 V+1] cue/load: use the new loader interface
//	551236	3/3  N  [CR+2 V-1] cmd/cue: wire up the loader
//
// If jsonOut is true it instead writes one JSON object per change.
func writeChanges(w io.Writer, changes []*gerrit.ChangeInfo, jsonOut bool, server string) error {
	bw := bufio.NewWriter(w)
	if jsonOut {
		enc := json.NewEncoder(bw)
		for _, ch := range changes {
			if err := enc.Encode(newJSONChange(ch, server)); err != nil {
				return err
			}
		}
		return bw.Flush()
	}
	// Pad the position and vote columns so that the subjects, which
	// are what the eye scans for, line up.
	pos := make([]string, len(changes))
	votes := make([]string, len(changes))
	posw, votew := 0, 0
	for i, ch := range changes {
		pos[i] = fmt.Sprintf("%d/%d", i+1, len(changes))
		votes[i] = voteSummary(ch)
		posw = max(posw, len(pos[i]))
		votew = max(votew, len(votes[i]))
	}
	for i, ch := range changes {
		fmt.Fprintf(bw, "%d\t%-*s %-3s [%-*s] %s\n", ch.Number, posw, pos[i], stateFlags(ch), votew, votes[i], ch.Subject)
	}
	return bw.Flush()
}

// stateFlags returns a mnemonic for a change's state: N for new, M for
// merged or A for abandoned, followed by P if the change is private and
// W if it is a work in progress.
func stateFlags(ch *gerrit.ChangeInfo) string {
	var s string
	switch ch.Status {
	case "NEW":
		s = "N"
	case "MERGED":
		s = "M"
	case "ABANDONED":
		s = "A"
	default:
		s = "?"
	}
	if ch.IsPrivate {
		s += "P"
	}
	if ch.WorkInProgress {
		s += "W"
	}
	return s
}

// voteSummary summarizes the votes on a change, for example "CR+2 V-1".
func voteSummary(ch *gerrit.ChangeInfo) string {
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(ch.Labels)) {
		v, ok := labelVote(ch.Labels[name])
		if !ok {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s%+d", abbreviateLabel(name), v))
	}
	return strings.Join(parts, " ")
}

// labelVote returns the vote to show for a label: the most negative
// vote if there is one, otherwise the most positive. It reports false
// if nobody has voted, since a label with no votes is not worth the
// space.
//
// This mirrors how Gerrit itself summarizes a label: one veto outweighs
// any number of approvals.
func labelVote(l gerrit.LabelInfo) (int, bool) {
	lo, hi := 0, 0
	for _, a := range l.All {
		lo = min(lo, a.Value)
		hi = max(hi, a.Value)
	}
	switch {
	case lo < 0:
		return lo, true
	case hi > 0:
		return hi, true
	}
	return 0, false
}

// abbreviateLabel abbreviates a label name to the initials of its
// hyphen-separated words, so that "Code-Review" becomes "CR".
func abbreviateLabel(name string) string {
	var b strings.Builder
	for _, word := range strings.Split(name, "-") {
		if word != "" {
			b.WriteByte(word[0])
		}
	}
	return b.String()
}

// jsonChange is the JSON form of a change written by the -json flag. It
// is a trimmed-down [gerrit.ChangeInfo], holding what is useful to
// filter on with tools such as jq.
type jsonChange struct {
	Number   int            `json:"number"`
	ChangeID string         `json:"change_id"`
	Project  string         `json:"project"`
	Branch   string         `json:"branch"`
	Subject  string         `json:"subject"`
	Status   string         `json:"status"`
	URL      string         `json:"url"`
	Owner    string         `json:"owner,omitempty"`
	Topic    string         `json:"topic,omitempty"`
	Hashtags []string       `json:"hashtags,omitempty"`
	Private  bool           `json:"private"`
	WIP      bool           `json:"wip"`
	Labels   map[string]int `json:"labels,omitempty"`
}

func newJSONChange(ch *gerrit.ChangeInfo, server string) *jsonChange {
	c := &jsonChange{
		Number:   ch.Number,
		ChangeID: ch.ChangeID,
		Project:  ch.Project,
		Branch:   ch.Branch,
		Subject:  ch.Subject,
		Status:   ch.Status,
		URL:      changeURL(server, ch),
		Topic:    ch.Topic,
		Hashtags: ch.Hashtags,
		Private:  ch.IsPrivate,
		WIP:      ch.WorkInProgress,
	}
	if ch.Owner != nil {
		c.Owner = ch.Owner.String()
	}
	for name, l := range ch.Labels {
		if v, ok := labelVote(l); ok {
			if c.Labels == nil {
				c.Labels = make(map[string]int)
			}
			c.Labels[name] = v
		}
	}
	return c
}

// changeURL returns the web URL of a change.
func changeURL(server string, ch *gerrit.ChangeInfo) string {
	return fmt.Sprintf("%s/c/%s/+/%d", server, ch.Project, ch.Number)
}
