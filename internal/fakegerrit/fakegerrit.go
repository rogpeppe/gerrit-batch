// Package fakegerrit implements an in-memory Gerrit server providing
// the subset of the REST API that gerrit-batch uses. It exists to test
// gerrit-batch and models only as much of Gerrit's behaviour as those
// tests need.
//
// The JSON responses are built from literal field names rather than
// from the types in the gerrit package, so that a mistake in either
// package's idea of the wire format shows up as a test failure instead
// of cancelling out.
package fakegerrit

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// magicPrefix is prepended by Gerrit to all its JSON responses.
const magicPrefix = ")]}'\n"

// Server is a fake Gerrit server listening on a local address.
type Server struct {
	srv *httptest.Server
	mux *http.ServeMux

	// mu guards the fields below it.
	mu sync.Mutex
	// state holds the changes, in the JSON form that tests write.
	state State
	// accounts holds the known accounts' email addresses; an account's
	// id is its index plus firstAccountID.
	accounts []string
	// requests records the path of every request received, so that
	// tests can check which endpoints were used.
	requests []string
}

// firstAccountID is the account id of the first account created. Real
// Gerrit account ids are small integers too.
const firstAccountID = 1000

// New starts a fake Gerrit server holding no changes.
// [Server.Close] must be called to shut it down.
func New() *Server {
	s := &Server{
		mux: http.NewServeMux(),
	}
	s.state.Project = "proj"
	s.state.Branch = "main"
	s.state.Self = "self@example.org"

	s.mux.HandleFunc("GET /accounts/self", s.handleSelf)
	s.mux.HandleFunc("GET /changes/", s.handleQuery)
	s.mux.HandleFunc("GET /changes/{id}", s.handleGetChange)
	s.mux.HandleFunc("GET /changes/{id}/revisions/{rev}/related", s.handleRelated)
	s.mux.HandleFunc("POST /changes/{id}/revisions/{rev}/review", s.handleReview)
	s.mux.HandleFunc("POST /changes/{id}/submit", s.handleSubmit)
	s.mux.HandleFunc("POST /changes/{id}/private", s.handlePrivate)
	s.mux.HandleFunc("DELETE /changes/{id}/private", s.handlePrivate)
	s.mux.HandleFunc("POST /changes/{id}/wip", s.handleWIP)
	s.mux.HandleFunc("POST /changes/{id}/ready", s.handleWIP)
	s.mux.HandleFunc("PUT /changes/{id}/topic", s.handleTopic)
	s.mux.HandleFunc("DELETE /changes/{id}/topic", s.handleTopic)
	s.mux.HandleFunc("POST /changes/{id}/hashtags", s.handleHashtags)
	s.mux.HandleFunc("POST /changes/{id}/reviewers", s.handleAddReviewer)
	s.mux.HandleFunc("DELETE /changes/{id}/reviewers/{account}", s.handleDeleteReviewer)
	s.mux.HandleFunc("POST /changes/{id}/abandon", s.handleAbandon)
	s.mux.HandleFunc("POST /changes/{id}/restore", s.handleRestore)

	s.srv = httptest.NewServer(http.HandlerFunc(s.serveHTTP))
	return s
}

// URL returns the base URL of the server.
func (s *Server) URL() string {
	return s.srv.URL
}

// Close shuts the server down.
func (s *Server) Close() {
	s.srv.Close()
}

// State holds everything a fake Gerrit server knows. It is the JSON
// form that tests use to set the server up and to inspect it
// afterwards.
type State struct {
	// Project and Branch name the project and branch that every
	// change belongs to. They default to "proj" and "main".
	Project string `json:"project,omitempty"`
	Branch  string `json:"branch,omitempty"`

	// Self is the email address of the account that requests are
	// treated as coming from. It defaults to "self@example.org".
	Self string `json:"self,omitempty"`

	Changes []*Change `json:"changes"`
}

// Change is one change on a fake Gerrit server.
type Change struct {
	Number  int    `json:"number"`
	Subject string `json:"subject,omitempty"`

	// Commit identifies the change's commit and Parent that of the
	// commit below it; together they give the chain its shape. Commit
	// defaults to "c" followed by the change number, so a chain can be
	// written by naming each change's parent alone.
	Commit string `json:"commit,omitempty"`
	Parent string `json:"parent,omitempty"`

	// Status is "NEW" (the default), "MERGED" or "ABANDONED".
	Status string `json:"status,omitempty"`

	// Labels maps each label name to the votes on it, keyed by the
	// voter's email address.
	Labels map[string]map[string]int `json:"labels,omitempty"`

	Reviewers []string `json:"reviewers,omitempty"`
	CC        []string `json:"cc,omitempty"`

	Private  bool     `json:"private,omitempty"`
	WIP      bool     `json:"wip,omitempty"`
	Topic    string   `json:"topic,omitempty"`
	Hashtags []string `json:"hashtags,omitempty"`

	// Patchset is the change's current patch set number, 1 if unset.
	Patchset int `json:"patchset,omitempty"`

	// ChainPatchset is the patch set of this change that the chain
	// hangs off. When it differs from Patchset the chain is stale.
	// It defaults to Patchset.
	ChainPatchset int `json:"chain_patchset,omitempty"`

	// Messages records the messages posted to the change.
	Messages []string `json:"messages,omitempty"`

	// Errors maps an operation name, such as "submit", to the message
	// that the server fails it with. It lets a test provoke a failure
	// without having to model Gerrit's rules for when one happens.
	Errors map[string]string `json:"errors,omitempty"`
}

func (c *Change) status() string {
	if c.Status == "" {
		return "NEW"
	}
	return c.Status
}

func (c *Change) commit() string {
	if c.Commit == "" {
		return fmt.Sprintf("c%d", c.Number)
	}
	return c.Commit
}

func (c *Change) patchset() int {
	if c.Patchset == 0 {
		return 1
	}
	return c.Patchset
}

func (c *Change) chainPatchset() int {
	if c.ChainPatchset == 0 {
		return c.patchset()
	}
	return c.ChainPatchset
}

func (c *Change) changeID() string {
	return fmt.Sprintf("I%040x", c.Number)
}

// Load replaces the server's state with the given JSON.
func (s *Server) Load(data []byte) error {
	var st State
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&st); err != nil {
		return err
	}
	if st.Project == "" {
		st.Project = "proj"
	}
	if st.Branch == "" {
		st.Branch = "main"
	}
	if st.Self == "" {
		st.Self = "self@example.org"
	}
	seen := make(map[int]bool)
	for _, c := range st.Changes {
		if c.Number <= 0 {
			return fmt.Errorf("change has no number")
		}
		if seen[c.Number] {
			return fmt.Errorf("duplicate change %d", c.Number)
		}
		seen[c.Number] = true
		switch c.status() {
		case "NEW", "MERGED", "ABANDONED":
		default:
			return fmt.Errorf("change %d has unknown status %q", c.Number, c.Status)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = st
	// Register the accounts up front and in a stable order so that
	// account ids do not depend on map iteration order.
	s.accounts = []string{st.Self}
	for _, e := range emailsIn(&st) {
		s.accountID(e)
	}
	return nil
}

// Dump returns the server's state as indented JSON.
func (s *Server) Dump() ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := json.MarshalIndent(&s.state, "", "\t")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// TakeRequests returns the path of every request the server has
// received since it was last called, in order, and forgets them, so
// that each check in a test sees only the requests it provoked.
func (s *Server) TakeRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	reqs := s.requests
	s.requests = nil
	return reqs
}

// emailsIn returns every email address mentioned by the state, sorted.
func emailsIn(st *State) []string {
	set := make(map[string]bool)
	for _, c := range st.Changes {
		for _, votes := range c.Labels {
			for e := range votes {
				set[e] = true
			}
		}
		for _, e := range c.Reviewers {
			set[e] = true
		}
		for _, e := range c.CC {
			set[e] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// accountID returns the account id for an email address, registering
// the account if it is new. It must be called with s.mu held.
func (s *Server) accountID(email string) int {
	if i := slices.Index(s.accounts, email); i >= 0 {
		return firstAccountID + i
	}
	s.accounts = append(s.accounts, email)
	return firstAccountID + len(s.accounts) - 1
}

func (s *Server) serveHTTP(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, req.URL.Path)
	s.mu.Unlock()
	// Authenticated requests are made under /a/; the fake does not
	// check credentials, but it does record the path so that tests can
	// tell whether the client authenticated. Only a whole /a/ path
	// element counts, or /accounts/self would lose its first letter.
	if rest, ok := strings.CutPrefix(req.URL.Path, "/a/"); ok {
		req.URL.Path = "/" + rest
	}
	s.mux.ServeHTTP(w, req)
}

func (s *Server) handleSelf(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, s.accountInfo(s.state.Self))
}

func (s *Server) handleQuery(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := req.URL.Query().Get("q")
	e, err := parseQuery(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot parse query %q: %v", q, err)
		return
	}
	opts := optionSet(req)
	changes := []any{}
	for _, c := range s.state.Changes {
		if e.match(s, c) {
			changes = append(changes, s.changeInfo(c, opts))
		}
	}
	writeJSON(w, changes)
}

func (s *Server) handleGetChange(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	writeJSON(w, s.changeInfo(c, optionSet(req)))
}

func (s *Server) handleRelated(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	related := s.relatedTo(c)
	if len(related) == 1 {
		// Gerrit reports no relations at all for a change that stands
		// alone, rather than reporting the change itself.
		related = nil
	}
	changes := []any{}
	for _, r := range related {
		changes = append(changes, map[string]any{
			"project":                  s.state.Project,
			"change_id":                r.changeID(),
			"commit":                   s.commitInfo(r),
			"status":                   r.status(),
			"_change_number":           r.Number,
			"_revision_number":         r.chainPatchset(),
			"_current_revision_number": r.patchset(),
		})
	}
	writeJSON(w, map[string]any{"changes": changes})
}

// relatedTo returns the changes whose commits are connected to c's by
// the parent relationship, newest first, as Gerrit orders them.
func (s *Server) relatedTo(c *Change) []*Change {
	byCommit := make(map[string]*Change, len(s.state.Changes))
	for _, ch := range s.state.Changes {
		byCommit[ch.commit()] = ch
	}
	children := make(map[string][]*Change)
	for _, ch := range s.state.Changes {
		if p := byCommit[ch.Parent]; p != nil {
			children[p.commit()] = append(children[p.commit()], ch)
		}
	}
	// Collect every change reachable from c by following the parent
	// relationship in either direction.
	group := make(map[int]*Change)
	var add func(ch *Change)
	add = func(ch *Change) {
		if ch == nil || group[ch.Number] != nil {
			return
		}
		group[ch.Number] = ch
		add(byCommit[ch.Parent])
		for _, k := range children[ch.commit()] {
			add(k)
		}
	}
	add(c)

	// A change is newer than its parent, so ordering by the number of
	// ancestors puts the newest first. The change number breaks ties
	// between branches, keeping the order stable.
	depth := make(map[int]int, len(group))
	var depthOf func(ch *Change) int
	depthOf = func(ch *Change) int {
		if d, ok := depth[ch.Number]; ok {
			return d
		}
		// Guard against a cycle in a malformed test fixture.
		depth[ch.Number] = 0
		d := 0
		if p := byCommit[ch.Parent]; p != nil {
			d = depthOf(p) + 1
		}
		depth[ch.Number] = d
		return d
	}
	related := slices.Collect(maps.Values(group))
	slices.SortFunc(related, func(a, b *Change) int {
		if d := depthOf(b) - depthOf(a); d != 0 {
			return d
		}
		return a.Number - b.Number
	})
	return related
}

func (s *Server) commitInfo(c *Change) map[string]any {
	parents := []any{}
	if c.Parent != "" {
		parents = append(parents, map[string]any{"commit": c.Parent})
	}
	return map[string]any{
		"commit":  c.commit(),
		"parents": parents,
		"subject": c.Subject,
	}
}

func (s *Server) handleReview(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	var in struct {
		Message string         `json:"message"`
		Labels  map[string]int `json:"labels"`
	}
	if !decode(w, req, &in) {
		return
	}
	if s.failed(w, c, "review") {
		return
	}
	for name, v := range in.Labels {
		if c.Labels == nil {
			c.Labels = make(map[string]map[string]int)
		}
		if c.Labels[name] == nil {
			c.Labels[name] = make(map[string]int)
		}
		c.Labels[name][s.state.Self] = v
	}
	if in.Message != "" {
		c.Messages = append(c.Messages, in.Message)
	}
	writeJSON(w, map[string]any{"labels": in.Labels})
}

func (s *Server) handleSubmit(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	if s.failed(w, c, "submit") {
		return
	}
	if c.status() == "ABANDONED" {
		writeError(w, http.StatusConflict, "change is abandoned")
		return
	}
	// Gerrit submits a change together with everything it depends on.
	byCommit := make(map[string]*Change, len(s.state.Changes))
	for _, ch := range s.state.Changes {
		byCommit[ch.commit()] = ch
	}
	for ch := c; ch != nil; ch = byCommit[ch.Parent] {
		if ch.status() == "NEW" {
			ch.Status = "MERGED"
		}
	}
	writeJSON(w, s.changeInfo(c, nil))
}

func (s *Server) handlePrivate(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	if s.failed(w, c, "private") {
		return
	}
	c.Private = req.Method == "POST"
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleWIP(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	if s.failed(w, c, "wip") {
		return
	}
	c.WIP = strings.HasSuffix(req.URL.Path, "/wip")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleTopic(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	if s.failed(w, c, "topic") {
		return
	}
	if req.Method == "DELETE" {
		c.Topic = ""
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var in struct {
		Topic string `json:"topic"`
	}
	if !decode(w, req, &in) {
		return
	}
	c.Topic = in.Topic
	writeJSON(w, in.Topic)
}

func (s *Server) handleHashtags(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	var in struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	if !decode(w, req, &in) {
		return
	}
	if s.failed(w, c, "hashtags") {
		return
	}
	for _, tag := range in.Add {
		if !slices.Contains(c.Hashtags, tag) {
			c.Hashtags = append(c.Hashtags, tag)
		}
	}
	for _, tag := range in.Remove {
		c.Hashtags = slices.DeleteFunc(c.Hashtags, func(t string) bool {
			return t == tag
		})
	}
	writeJSON(w, c.Hashtags)
}

func (s *Server) handleAddReviewer(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	var in struct {
		Reviewer string `json:"reviewer"`
		State    string `json:"state"`
	}
	if !decode(w, req, &in) {
		return
	}
	if s.failed(w, c, "reviewers") {
		return
	}
	if in.Reviewer == "" {
		writeError(w, http.StatusBadRequest, "no reviewer given")
		return
	}
	// Gerrit moves an account between the two roles rather than
	// holding it in both.
	c.Reviewers = slices.DeleteFunc(c.Reviewers, func(r string) bool { return r == in.Reviewer })
	c.CC = slices.DeleteFunc(c.CC, func(r string) bool { return r == in.Reviewer })
	if in.State == "CC" {
		c.CC = append(c.CC, in.Reviewer)
	} else {
		c.Reviewers = append(c.Reviewers, in.Reviewer)
	}
	s.accountID(in.Reviewer)
	writeJSON(w, map[string]any{"reviewers": []any{s.accountInfo(in.Reviewer)}})
}

func (s *Server) handleDeleteReviewer(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	if s.failed(w, c, "reviewers") {
		return
	}
	account := req.PathValue("account")
	before := len(c.Reviewers) + len(c.CC)
	c.Reviewers = slices.DeleteFunc(c.Reviewers, func(r string) bool { return r == account })
	c.CC = slices.DeleteFunc(c.CC, func(r string) bool { return r == account })
	if before == len(c.Reviewers)+len(c.CC) {
		writeError(w, http.StatusNotFound, "%s is not a reviewer of change %d", account, c.Number)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAbandon(w http.ResponseWriter, req *http.Request) {
	s.setStatus(w, req, "abandon", "ABANDONED", "NEW", "change is %s")
}

func (s *Server) handleRestore(w http.ResponseWriter, req *http.Request) {
	s.setStatus(w, req, "restore", "NEW", "ABANDONED", "change is %s, not abandoned")
}

// setStatus implements the abandon and restore endpoints, which each
// move a change from one status to another and may post a message.
func (s *Server) setStatus(w http.ResponseWriter, req *http.Request, op, to, from, errf string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.lookup(w, req)
	if c == nil {
		return
	}
	var in struct {
		Message string `json:"message"`
	}
	if !decode(w, req, &in) {
		return
	}
	if s.failed(w, c, op) {
		return
	}
	if c.status() != from {
		writeError(w, http.StatusConflict, errf, strings.ToLower(c.status()))
		return
	}
	c.Status = to
	if in.Message != "" {
		c.Messages = append(c.Messages, in.Message)
	}
	writeJSON(w, s.changeInfo(c, nil))
}

// failed reports whether the test has asked for this operation on this
// change to fail, writing the failure response if so.
func (s *Server) failed(w http.ResponseWriter, c *Change, op string) bool {
	msg, ok := c.Errors[op]
	if !ok {
		return false
	}
	writeError(w, http.StatusConflict, "%s", msg)
	return true
}

// lookup returns the change named by the request's {id} path value,
// writing a 404 response if there is no such change. It must be called
// with s.mu held.
func (s *Server) lookup(w http.ResponseWriter, req *http.Request) *Change {
	id := req.PathValue("id")
	for _, c := range s.state.Changes {
		if strconv.Itoa(c.Number) == id || c.changeID() == id || s.fullID(c) == id {
			return c
		}
	}
	writeError(w, http.StatusNotFound, "no such change %q", id)
	return nil
}

func (s *Server) fullID(c *Change) string {
	return fmt.Sprintf("%s~%s~%s", s.state.Project, s.state.Branch, c.changeID())
}

// changeInfo builds the JSON form of a change. It must be called with
// s.mu held.
func (s *Server) changeInfo(c *Change, opts map[string]bool) map[string]any {
	m := map[string]any{
		"id":               s.fullID(c),
		"project":          s.state.Project,
		"branch":           s.state.Branch,
		"change_id":        c.changeID(),
		"subject":          c.Subject,
		"status":           c.status(),
		"topic":            c.Topic,
		"hashtags":         orEmpty(c.Hashtags),
		"is_private":       c.Private,
		"work_in_progress": c.WIP,
		"_number":          c.Number,
		"owner":            s.accountInfo(s.state.Self),
	}
	if opts["DETAILED_LABELS"] {
		m["labels"] = s.labelsInfo(c)
		m["reviewers"] = s.reviewersInfo(c)
	}
	if opts["CURRENT_REVISION"] {
		m["current_revision"] = c.commit()
		m["revisions"] = map[string]any{
			c.commit(): map[string]any{
				"_number": c.patchset(),
				"commit":  s.commitInfo(c),
			},
		}
	}
	return m
}

func (s *Server) labelsInfo(c *Change) map[string]any {
	labels := map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(c.Labels)) {
		all := []any{}
		for _, email := range slices.Sorted(maps.Keys(c.Labels[name])) {
			a := s.accountInfo(email)
			a["value"] = c.Labels[name][email]
			all = append(all, a)
		}
		labels[name] = map[string]any{
			"all":    all,
			"values": map[string]string{"-2": "veto", "-1": "no", " 0": "no score", "+1": "ok", "+2": "approved"},
		}
	}
	return labels
}

func (s *Server) reviewersInfo(c *Change) map[string]any {
	m := map[string]any{}
	if len(c.Reviewers) > 0 {
		m["REVIEWER"] = s.accountInfos(c.Reviewers)
	}
	if len(c.CC) > 0 {
		m["CC"] = s.accountInfos(c.CC)
	}
	return m
}

func (s *Server) accountInfos(emails []string) []any {
	as := []any{}
	for _, e := range emails {
		as = append(as, s.accountInfo(e))
	}
	return as
}

// accountInfo builds the JSON form of an account, deriving the username
// and display name from the email address. It must be called with s.mu
// held.
func (s *Server) accountInfo(email string) map[string]any {
	username, _, _ := strings.Cut(email, "@")
	name := username
	if name != "" {
		name = strings.ToUpper(name[:1]) + name[1:]
	}
	return map[string]any{
		"_account_id": s.accountID(email),
		"email":       email,
		"username":    username,
		"name":        name,
	}
}

// optionSet returns the Gerrit query options given in a request.
func optionSet(req *http.Request) map[string]bool {
	opts := make(map[string]bool)
	for _, o := range req.URL.Query()["o"] {
		opts[o] = true
	}
	return opts
}

func decode(w http.ResponseWriter, req *http.Request, v any) bool {
	if err := json.NewDecoder(req.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "cannot decode request body: %v", err)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "cannot marshal response: %v", err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.Write([]byte(magicPrefix))
	w.Write(data)
}

func writeError(w http.ResponseWriter, code int, format string, args ...any) {
	http.Error(w, fmt.Sprintf(format, args...), code)
}

// orEmpty returns s, or an empty slice if s is nil, so that the JSON
// holds [] rather than null, as Gerrit's does.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
