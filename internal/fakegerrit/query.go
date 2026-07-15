package fakegerrit

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// This file implements the subset of the Gerrit search language that
// gerrit-batch's tests use. The grammar is:
//
//	query = or
//	or    = and {("OR" | "or") and}
//	and   = unary {["AND" | "and"] unary}    // juxtaposition means AND
//	unary = ["-" | "NOT" | "not"] unary | "(" query ")" | term
//	term  = name ":" value
//
// Note that a label term is matched against the label's effective
// vote, which is the most negative vote if there is one and otherwise
// the most positive, so that "label:Verified=+1" means "CI passed"
// rather than real Gerrit's "somebody voted +1".

// expr is a parsed query.
type expr interface {
	match(s *Server, c *Change) bool
}

// parseQuery parses a Gerrit search query.
func parseQuery(s string) (expr, error) {
	p := &parser{toks: tokenize(s)}
	e, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t != "" {
		return nil, fmt.Errorf("unexpected %q", t)
	}
	return e, nil
}

// tokenize splits a query into parentheses and words. A double-quoted
// run becomes part of the word it appears in, so that a value may hold
// spaces.
func tokenize(s string) []string {
	var toks []string
	var cur strings.Builder
	started := false
	flush := func() {
		if started {
			toks = append(toks, cur.String())
			cur.Reset()
			started = false
		}
	}
	inQuote := false
	for _, r := range s {
		switch {
		case inQuote:
			if r == '"' {
				inQuote = false
			} else {
				cur.WriteRune(r)
			}
		case r == '"':
			inQuote = true
			started = true
		case r == '(' || r == ')':
			flush()
			toks = append(toks, string(r))
		case unicode.IsSpace(r):
			flush()
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	flush()
	return toks
}

type parser struct {
	toks []string
	pos  int
}

func (p *parser) peek() string {
	if p.pos >= len(p.toks) {
		return ""
	}
	return p.toks[p.pos]
}

func (p *parser) next() string {
	t := p.peek()
	p.pos++
	return t
}

func (p *parser) parseOr() (expr, error) {
	e, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for isKeyword(p.peek(), "OR") {
		p.next()
		r, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		e = orExpr{e, r}
	}
	return e, nil
}

func (p *parser) parseAnd() (expr, error) {
	var terms []expr
	for {
		t := p.peek()
		if t == "" || t == ")" || isKeyword(t, "OR") {
			break
		}
		if isKeyword(t, "AND") {
			p.next()
			continue
		}
		e, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		terms = append(terms, e)
	}
	switch len(terms) {
	case 0:
		return nil, fmt.Errorf("empty expression")
	case 1:
		return terms[0], nil
	}
	return andExpr(terms), nil
}

func (p *parser) parseUnary() (expr, error) {
	t := p.next()
	switch {
	case t == "(":
		e, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.next() != ")" {
			return nil, fmt.Errorf("missing closing parenthesis")
		}
		return e, nil
	case t == "-" || isKeyword(t, "NOT"):
		e, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return notExpr{e}, nil
	}
	if rest, ok := strings.CutPrefix(t, "-"); ok && rest != "" {
		e, err := parseTerm(rest)
		if err != nil {
			return nil, err
		}
		return notExpr{e}, nil
	}
	return parseTerm(t)
}

func isKeyword(tok, kw string) bool {
	return tok == kw || tok == strings.ToLower(kw)
}

// parseTerm parses a single search term such as "is:open".
func parseTerm(s string) (expr, error) {
	name, arg, ok := strings.Cut(s, ":")
	if !ok {
		return nil, fmt.Errorf("unsupported bare search term %q", s)
	}
	switch name {
	case "change":
		return changeExpr(arg), nil
	case "status":
		return parseIsExpr(arg)
	case "is":
		return parseIsExpr(arg)
	case "label":
		return parseLabelExpr(arg)
	case "project":
		return fieldExpr{"project", arg}, nil
	case "branch":
		return fieldExpr{"branch", arg}, nil
	case "topic":
		return fieldExpr{"topic", arg}, nil
	case "hashtag":
		return hashtagExpr(arg), nil
	case "owner":
		return ownerExpr(arg), nil
	case "reviewer":
		return reviewerExpr(arg), nil
	}
	return nil, fmt.Errorf("unsupported search term %q", s)
}

// changeExpr matches a change by number, Change-Id or full id.
type changeExpr string

func (e changeExpr) match(s *Server, c *Change) bool {
	id := string(e)
	return strconv.Itoa(c.Number) == id || strings.EqualFold(c.changeID(), id) || s.fullID(c) == id
}

// isExpr matches a change's state, covering both the is: and status:
// search terms, whose values overlap.
type isExpr string

func parseIsExpr(arg string) (expr, error) {
	e := isExpr(strings.ToLower(arg))
	switch e {
	case "open", "new", "pending", "closed", "merged", "abandoned", "private", "wip":
		return e, nil
	}
	return nil, fmt.Errorf("unsupported value %q for is: or status:", arg)
}

func (e isExpr) match(s *Server, c *Change) bool {
	switch e {
	case "open", "new", "pending":
		return c.status() == "NEW"
	case "closed":
		return c.status() != "NEW"
	case "merged":
		return c.status() == "MERGED"
	case "abandoned":
		return c.status() == "ABANDONED"
	case "private":
		return c.Private
	case "wip":
		return c.WIP
	}
	return false
}

// labelExpr matches a label's effective vote against a value.
type labelExpr struct {
	name string
	// op is one of "=", "<", ">", "<=", ">=", or "" to match any
	// non-zero vote, as in the bare term "label:Code-Review".
	op    string
	value int
}

func parseLabelExpr(s string) (expr, error) {
	// The two-character operators must be tried first, or the "="
	// in ">=" would be taken for the whole operator.
	for _, op := range []string{">=", "<=", "=", ">", "<"} {
		name, value, ok := strings.Cut(s, op)
		if !ok {
			continue
		}
		v, err := strconv.Atoi(strings.TrimPrefix(value, "+"))
		if err != nil {
			return nil, fmt.Errorf("invalid label value %q", value)
		}
		if name == "" {
			return nil, fmt.Errorf("missing label name in %q", s)
		}
		return labelExpr{name: name, op: op, value: v}, nil
	}
	return labelExpr{name: s}, nil
}

func (e labelExpr) match(s *Server, c *Change) bool {
	got := effectiveVote(c.Labels[e.name])
	switch e.op {
	case "":
		return got != 0
	case "=":
		return got == e.value
	case "<":
		return got < e.value
	case ">":
		return got > e.value
	case "<=":
		return got <= e.value
	case ">=":
		return got >= e.value
	}
	return false
}

// effectiveVote returns the vote that stands for a label: the most
// negative if there is one, otherwise the most positive.
func effectiveVote(votes map[string]int) int {
	lo, hi := 0, 0
	for _, v := range votes {
		lo = min(lo, v)
		hi = max(hi, v)
	}
	if lo < 0 {
		return lo
	}
	return hi
}

// fieldExpr matches a plain string field of a change.
type fieldExpr struct {
	name  string
	value string
}

func (e fieldExpr) match(s *Server, c *Change) bool {
	switch e.name {
	case "project":
		return s.state.Project == e.value
	case "branch":
		return s.state.Branch == e.value
	case "topic":
		return c.Topic == e.value
	}
	return false
}

type hashtagExpr string

func (e hashtagExpr) match(s *Server, c *Change) bool {
	return slices.Contains(c.Hashtags, string(e))
}

type ownerExpr string

func (e ownerExpr) match(s *Server, c *Change) bool {
	return s.state.Self == string(e) || string(e) == "self"
}

type reviewerExpr string

func (e reviewerExpr) match(s *Server, c *Change) bool {
	return slices.Contains(c.Reviewers, string(e))
}

type andExpr []expr

func (e andExpr) match(s *Server, c *Change) bool {
	for _, sub := range e {
		if !sub.match(s, c) {
			return false
		}
	}
	return true
}

type orExpr [2]expr

func (e orExpr) match(s *Server, c *Change) bool {
	return e[0].match(s, c) || e[1].match(s, c)
}

type notExpr [1]expr

func (e notExpr) match(s *Server, c *Change) bool {
	return !e[0].match(s, c)
}
