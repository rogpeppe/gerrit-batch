// Package gerrit implements a client for the subset of the Gerrit REST
// API needed by gerrit-batch.
//
// See https://gerrit-review.googlesource.com/Documentation/rest-api.html.
package gerrit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// magicPrefix is prepended by Gerrit to all its JSON responses to
// prevent cross-site script inclusion attacks.
const magicPrefix = ")]}'\n"

// Client provides access to a Gerrit server's REST API.
type Client struct {
	// URL is the base URL of the Gerrit server, for example
	// "https://go-review.googlesource.com". It must not end in a slash.
	URL string

	// Auth holds the credentials to authenticate requests with.
	// If it is nil, requests are made anonymously.
	Auth Auth

	// HTTPClient is used to issue HTTP requests.
	// If it is nil, http.DefaultClient is used.
	HTTPClient *http.Client

	// Log, if not nil, is called with a description of each request
	// as it is made.
	Log func(format string, args ...any)
}

// GetChange returns information about a single change. The options are
// Gerrit query options such as [DetailedLabels].
func (c *Client) GetChange(ctx context.Context, id string, opts ...string) (*ChangeInfo, error) {
	var ch ChangeInfo
	if err := c.do(ctx, "GET", "/changes/"+esc(id), queryOptions(opts), nil, &ch); err != nil {
		return nil, err
	}
	return &ch, nil
}

// QueryChanges returns the changes matching the given Gerrit search
// query. The options are Gerrit query options such as [DetailedLabels].
//
// See https://gerrit-review.googlesource.com/Documentation/user-search.html.
func (c *Client) QueryChanges(ctx context.Context, query string, opts ...string) ([]*ChangeInfo, error) {
	v := queryOptions(opts)
	v.Set("q", query)
	var changes []*ChangeInfo
	if err := c.do(ctx, "GET", "/changes/", v, nil, &changes); err != nil {
		return nil, err
	}
	return changes, nil
}

// RelatedChanges returns the changes whose commits are related to the
// given revision of the given change, newest first. The revision may be
// "current" to select the change's current revision.
func (c *Client) RelatedChanges(ctx context.Context, id, revision string) ([]RelatedChange, error) {
	var r struct {
		Changes []RelatedChange `json:"changes"`
	}
	if err := c.do(ctx, "GET", "/changes/"+esc(id)+"/revisions/"+esc(revision)+"/related", nil, nil, &r); err != nil {
		return nil, err
	}
	return r.Changes, nil
}

// Self returns the account of the authenticated user.
func (c *Client) Self(ctx context.Context) (*AccountInfo, error) {
	var a AccountInfo
	if err := c.do(ctx, "GET", "/accounts/self", nil, nil, &a); err != nil {
		return nil, err
	}
	return &a, nil
}

// SetReview posts labels, a message and reviewers to the given
// revision of a change.
func (c *Client) SetReview(ctx context.Context, id, revision string, in *ReviewInput) error {
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/revisions/"+esc(revision)+"/review", nil, in, nil)
}

// Submit submits a change.
func (c *Client) Submit(ctx context.Context, id string) error {
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/submit", nil, struct{}{}, nil)
}

// SetPrivate marks a change private or public.
func (c *Client) SetPrivate(ctx context.Context, id string, private bool) error {
	method := "POST"
	if !private {
		method = "DELETE"
	}
	return c.do(ctx, method, "/changes/"+esc(id)+"/private", nil, struct{}{}, nil)
}

// SetWorkInProgress marks a change as a work in progress or as ready
// for review.
func (c *Client) SetWorkInProgress(ctx context.Context, id string, wip bool) error {
	op := "ready"
	if wip {
		op = "wip"
	}
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/"+op, nil, struct{}{}, nil)
}

// SetTopic sets a change's topic. An empty topic removes it.
func (c *Client) SetTopic(ctx context.Context, id, topic string) error {
	if topic == "" {
		return c.do(ctx, "DELETE", "/changes/"+esc(id)+"/topic", nil, nil, nil)
	}
	return c.do(ctx, "PUT", "/changes/"+esc(id)+"/topic", nil, map[string]string{"topic": topic}, nil)
}

// SetHashtags adds and removes hashtags on a change.
func (c *Client) SetHashtags(ctx context.Context, id string, add, remove []string) error {
	in := struct {
		Add    []string `json:"add,omitempty"`
		Remove []string `json:"remove,omitempty"`
	}{add, remove}
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/hashtags", nil, in, nil)
}

// AddReviewer adds a reviewer or CC to a change.
func (c *Client) AddReviewer(ctx context.Context, id string, in *ReviewerInput) error {
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/reviewers", nil, in, nil)
}

// DeleteReviewer removes a reviewer from a change. The account may be
// an account id, a username or an email address.
func (c *Client) DeleteReviewer(ctx context.Context, id, account string) error {
	return c.do(ctx, "DELETE", "/changes/"+esc(id)+"/reviewers/"+esc(account), nil, nil, nil)
}

// Abandon abandons a change, posting the given message if it is not empty.
func (c *Client) Abandon(ctx context.Context, id, message string) error {
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/abandon", nil, messageInput{message}, nil)
}

// Restore restores an abandoned change, posting the given message if it
// is not empty.
func (c *Client) Restore(ctx context.Context, id, message string) error {
	return c.do(ctx, "POST", "/changes/"+esc(id)+"/restore", nil, messageInput{message}, nil)
}

// Query options that may be passed to [Client.GetChange] and
// [Client.QueryChanges] to select the information returned.
const (
	DetailedLabels   = "DETAILED_LABELS"
	DetailedAccounts = "DETAILED_ACCOUNTS"
	CurrentRevision  = "CURRENT_REVISION"
)

// ChangeInfo describes a change. It holds only the fields used by
// gerrit-batch, not all those that Gerrit returns.
type ChangeInfo struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Branch   string `json:"branch"`
	ChangeID string `json:"change_id"`
	Subject  string `json:"subject"`

	// Status is one of "NEW", "MERGED" or "ABANDONED".
	Status string `json:"status"`

	// Number is the change number, as it appears in change URLs.
	Number int `json:"_number"`

	Topic          string   `json:"topic"`
	Hashtags       []string `json:"hashtags"`
	IsPrivate      bool     `json:"is_private"`
	WorkInProgress bool     `json:"work_in_progress"`

	Owner *AccountInfo `json:"owner"`

	// CurrentRevision is the commit id of the change's current patch
	// set. It is set only if [CurrentRevision] is requested.
	CurrentRevision string `json:"current_revision"`

	// Revisions maps commit ids to patch sets.
	// It is set only if [CurrentRevision] is requested.
	Revisions map[string]RevisionInfo `json:"revisions"`

	// Labels maps label names to the votes on them.
	// The votes are set only if [DetailedLabels] is requested.
	Labels map[string]LabelInfo `json:"labels"`

	// Reviewers maps "REVIEWER" and "CC" to the accounts in each
	// role. It is set only if [DetailedLabels] is requested.
	Reviewers map[string][]AccountInfo `json:"reviewers"`
}

// RevisionInfo describes a patch set of a change.
type RevisionInfo struct {
	// Number is the patch set number.
	Number int        `json:"_number"`
	Commit CommitInfo `json:"commit"`
}

// LabelInfo describes the votes on one label of a change.
type LabelInfo struct {
	// All holds the individual votes.
	// It is set only if [DetailedLabels] is requested.
	All []ApprovalInfo `json:"all"`

	// Values maps the permitted vote values to their descriptions.
	Values map[string]string `json:"values"`
}

// ApprovalInfo describes one account's vote on a label.
type ApprovalInfo struct {
	AccountInfo
	Value int `json:"value"`
}

// AccountInfo describes a Gerrit account.
type AccountInfo struct {
	AccountID int    `json:"_account_id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	Username  string `json:"username"`
}

// String returns the most human-friendly identifier available for the
// account.
func (a *AccountInfo) String() string {
	switch {
	case a == nil:
		return "unknown"
	case a.Email != "":
		return a.Email
	case a.Username != "":
		return a.Username
	case a.Name != "":
		return a.Name
	}
	return fmt.Sprint(a.AccountID)
}

// RelatedChange describes one change in the result of
// [Client.RelatedChanges]. Gerrit calls it a RelatedChangeAndCommitInfo.
type RelatedChange struct {
	Project  string     `json:"project"`
	ChangeID string     `json:"change_id"`
	Commit   CommitInfo `json:"commit"`
	Status   string     `json:"status"`

	Number int `json:"_change_number"`

	// Revision is the patch set of this change that takes part in the
	// relationship, and CurrentRevision is its latest patch set. When
	// they differ, the relationship is stale: the change has been
	// updated since the chain was built.
	Revision        int `json:"_revision_number"`
	CurrentRevision int `json:"_current_revision_number"`
}

// CommitInfo describes a git commit.
type CommitInfo struct {
	Commit  string       `json:"commit"`
	Parents []CommitInfo `json:"parents"`
	Subject string       `json:"subject"`
}

// ReviewInput holds the votes, message and reviewers to post to a
// change with [Client.SetReview].
type ReviewInput struct {
	Message   string          `json:"message,omitempty"`
	Labels    map[string]int  `json:"labels,omitempty"`
	Reviewers []ReviewerInput `json:"reviewers,omitempty"`
}

// ReviewerInput names a reviewer to add to a change.
type ReviewerInput struct {
	// Reviewer identifies the account: an account id, a username, a
	// full name or an email address.
	Reviewer string `json:"reviewer"`

	// State is "REVIEWER" (the default) or "CC".
	State string `json:"state,omitempty"`
}

// messageInput is the body of the requests that optionally post a
// message, such as abandon and restore.
type messageInput struct {
	Message string `json:"message,omitempty"`
}

// Auth authenticates requests to a Gerrit server. The only
// implementations are [BasicAuth] and [CookieAuth].
type Auth interface {
	authorize(req *http.Request)
}

// BasicAuth authenticates with HTTP basic authentication, as provided
// by Gerrit's HTTP password mechanism and stored in .netrc files.
type BasicAuth struct {
	Username string
	Password string
}

func (a BasicAuth) authorize(req *http.Request) {
	req.SetBasicAuth(a.Username, a.Password)
}

// CookieAuth authenticates with an HTTP cookie, as stored in the file
// named by the git configuration setting http.cookiefile.
type CookieAuth struct {
	Name  string
	Value string
}

func (a CookieAuth) authorize(req *http.Request) {
	req.AddCookie(&http.Cookie{Name: a.Name, Value: a.Value})
}

// Error describes an unsuccessful response from a Gerrit server.
type Error struct {
	Method     string
	URL        string
	StatusCode int

	// Message holds the body of the response, which Gerrit uses to
	// explain the failure.
	Message string
}

func (e *Error) Error() string {
	s := http.StatusText(e.StatusCode)
	if s == "" {
		s = fmt.Sprintf("HTTP status %d", e.StatusCode)
	}
	if e.Message != "" {
		return fmt.Sprintf("%s: %s", s, e.Message)
	}
	return fmt.Sprintf("%s %s: %s", e.Method, e.URL, s)
}

// do issues an HTTP request to the given API path, which must begin
// with a slash. If body is not nil it is marshaled as the JSON request
// body; if result is not nil the JSON response is unmarshaled into it.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, result any) error {
	u := c.URL
	if c.Auth != nil {
		// Authenticated requests live under /a/.
		u += "/a"
	}
	u += path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reqBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("cannot marshal request body: %v", err)
		}
		reqBody = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reqBody)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	}
	req.Header.Set("Accept", "application/json")
	if c.Auth != nil {
		c.Auth.authorize(req)
	}
	if c.Log != nil {
		c.Log("%s %s", method, u)
	}
	httpc := c.HTTPClient
	if httpc == nil {
		httpc = http.DefaultClient
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("cannot read response body from %s: %v", u, err)
	}
	if resp.StatusCode/100 != 2 {
		return &Error{
			Method:     method,
			URL:        u,
			StatusCode: resp.StatusCode,
			Message:    strings.TrimSpace(string(data)),
		}
	}
	if result == nil {
		return nil
	}
	body1, ok := bytes.CutPrefix(data, []byte(magicPrefix))
	if !ok {
		return fmt.Errorf("response from %s does not have the Gerrit magic prefix; is %s really a Gerrit server?", u, c.URL)
	}
	if err := json.Unmarshal(body1, result); err != nil {
		return fmt.Errorf("cannot unmarshal response from %s: %v", u, err)
	}
	return nil
}

// queryOptions returns the URL query holding the given Gerrit query
// options. The result is never nil, so that callers may add to it.
func queryOptions(opts []string) url.Values {
	v := make(url.Values, len(opts))
	for _, o := range opts {
		v.Add("o", o)
	}
	return v
}

// esc escapes a single element of a URL path.
func esc(s string) string {
	return url.PathEscape(s)
}
