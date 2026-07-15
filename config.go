package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

// clientCache holds the Gerrit client and account of the current user,
// each created on first use.
type clientCache struct {
	once   sync.Once
	client *gerrit.Client
	url    string
	err    error

	selfOnce sync.Once
	self     *gerrit.AccountInfo
	selfErr  error
}

// gerrit returns the client to talk to the Gerrit server with.
func (g *globals) gerrit() (*gerrit.Client, error) {
	g.client.once.Do(func() {
		g.client.client, g.client.err = g.newClient()
		if g.client.client != nil {
			g.client.url = g.client.client.URL
		}
	})
	return g.client.client, g.client.err
}

// serverURL returns the base URL of the Gerrit server being used.
func (g *globals) serverURL() string {
	g.gerrit()
	return g.client.url
}

// self returns the account of the authenticated user.
func (g *globals) self(ctx context.Context) (*gerrit.AccountInfo, error) {
	g.client.selfOnce.Do(func() {
		client, err := g.gerrit()
		if err != nil {
			g.client.selfErr = err
			return
		}
		g.client.self, g.client.selfErr = client.Self(ctx)
		if g.client.selfErr != nil {
			g.client.selfErr = fmt.Errorf("cannot determine the logged-in account (are your credentials set up?): %v", g.client.selfErr)
		}
	})
	return g.client.self, g.client.selfErr
}

// anonymousHint returns an explanation to add to a "no such change"
// error when the request was made anonymously, or the empty string when
// it was authenticated.
//
// Gerrit does not say "you may not see this change": it reports a
// private change to an anonymous caller as simply not existing. Being
// told that a change plainly visible in the browser does not exist is
// baffling, and the cause is almost always that no credentials were
// found, so it is worth saying so.
// hintNotFound adds the anonymous-request explanation to a "not found"
// reported by Gerrit, leaving every other error alone.
func (g *globals) hintNotFound(err error) error {
	var gerr *gerrit.Error
	if !errors.As(err, &gerr) || gerr.StatusCode != http.StatusNotFound {
		return err
	}
	hint := g.anonymousHint()
	if hint == "" {
		return err
	}
	return fmt.Errorf("%v%s", err, hint)
}

func (g *globals) anonymousHint() string {
	client, err := g.gerrit()
	if err != nil || client.Auth != nil {
		return ""
	}
	return fmt.Sprintf("\n\tThe request was made anonymously, because no credentials for %s were found"+
		"\n\tin ~/.netrc, in the git http.cookiefile, or from git credential fill."+
		"\n\tGerrit hides a private change from an anonymous caller by reporting it as absent,"+
		"\n\tso this may be a change you simply cannot see. Check that git has credentials"+
		"\n\tfor the server, and run with -v to see whether requests go to /a/.", client.URL)
}

func (g *globals) newClient() (*gerrit.Client, error) {
	server, err := g.findServer()
	if err != nil {
		return nil, err
	}
	auth, err := findAuth(server)
	if err != nil {
		return nil, err
	}
	c := &gerrit.Client{
		URL:        server,
		Auth:       auth,
		HTTPClient: http.DefaultClient,
	}
	if g.verbose {
		c.Log = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "gerrit-batch: "+format+"\n", args...)
		}
	}
	return c, nil
}

// findServer returns the URL of the Gerrit server to talk to, taking it
// from the -g flag, the GERRIT_BATCH_SERVER environment variable, the
// gerrit-batch.server git configuration setting or the origin remote of
// the enclosing git checkout, in that order.
func (g *globals) findServer() (string, error) {
	if g.server != "" {
		return normalizeServerURL(g.server)
	}
	if s := os.Getenv("GERRIT_BATCH_SERVER"); s != "" {
		return normalizeServerURL(s)
	}
	if s, err := gitConfig("gerrit-batch.server"); err == nil && s != "" {
		return normalizeServerURL(s)
	}
	origin, err := gitConfig("remote.origin.url")
	if err != nil || origin == "" {
		return "", fmt.Errorf("cannot tell which Gerrit server to use: there is no -g flag, no $GERRIT_BATCH_SERVER and no git origin remote here")
	}
	return gerritServerForRemote(origin)
}

// gerritServerForRemote infers the URL of the Gerrit server that
// reviews changes for the git remote at the given URL.
func gerritServerForRemote(remote string) (string, error) {
	u, err := url.Parse(remote)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("cannot infer the Gerrit server from the origin remote %q: set $GERRIT_BATCH_SERVER or use the -g flag", remote)
	}
	host := u.Host
	// Repositories hosted on googlesource.com are reviewed on a
	// parallel host: go.googlesource.com is reviewed on
	// go-review.googlesource.com.
	if h, ok := strings.CutSuffix(host, ".googlesource.com"); ok && !strings.HasSuffix(h, "-review") {
		host = h + "-review.googlesource.com"
	}
	return u.Scheme + "://" + host, nil
}

// normalizeServerURL puts a user-supplied server URL into the form
// expected by [gerrit.Client]: an absolute URL with no trailing slash.
func normalizeServerURL(s string) (string, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid Gerrit server URL %q: %v", s, err)
	}
	if u.Host == "" {
		return "", fmt.Errorf("invalid Gerrit server URL %q: no host", s)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

// findAuth returns the credentials to use for the given Gerrit server.
// It looks in the two files that hold Gerrit credentials directly --
// the user's .netrc and the cookie file named by the http.cookiefile
// git setting -- and then, failing those, asks git itself, which
// reaches whichever credential helper the user has configured. Between
// them these cover how anyone already using Gerrit over HTTP will have
// their credentials stored.
//
// It returns nil if the server has no credentials, in which case
// requests are made anonymously, which is enough to read public changes.
func findAuth(server string) (gerrit.Auth, error) {
	u, err := url.Parse(server)
	if err != nil {
		return nil, err
	}
	// The files are keyed by host and so match only the server they are
	// meant for, which is why they can safely come first: git is asked
	// only when neither knows the server.
	if a := netrcAuth(u.Hostname()); a != nil {
		return a, nil
	}
	if a := cookieAuth(u.Hostname()); a != nil {
		return a, nil
	}
	if a := gitCredentialAuth(u); a != nil {
		return a, nil
	}
	return nil, nil
}

// gitCredentialAuth asks git for the credentials it would use for the
// server, which is how to reach the credential helpers -- libsecret,
// the macOS keychain, the Windows credential manager, "store", "cache"
// -- that most HTTP credentials actually live in. Gerrit's HTTP
// password is an ordinary HTTP basic credential, so whatever git has
// for the host is what we want.
//
// It returns nil rather than prompting: gerrit-batch is made to be used
// in pipelines, where two processes competing for the terminal would be
// a mess, and where a prompt could hang a script indefinitely.
func gitCredentialAuth(u *url.URL) gerrit.Auth {
	// Git identifies a credential by host and port together, which is
	// what u.Host holds.
	in := fmt.Sprintf("protocol=%s\nhost=%s\n\n", u.Scheme, u.Host)
	out, err := gitWithInput(in, "credential", "fill")
	if err != nil {
		return nil
	}
	var username, password string
	for line := range strings.SplitSeq(out, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "username":
			username = value
		case "password":
			password = value
		}
	}
	if username == "" || password == "" {
		return nil
	}
	return gerrit.BasicAuth{Username: username, Password: password}
}

// netrcAuth returns the basic authentication credentials for host
// recorded in the user's .netrc file, if there are any.
func netrcAuth(host string) gerrit.Auth {
	data, err := os.ReadFile(netrcPath())
	if err != nil {
		return nil
	}
	a, ok := parseNetrc(string(data))[host]
	if !ok {
		return nil
	}
	return a
}

func netrcPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	name := ".netrc"
	if runtimeIsWindows {
		name = "_netrc"
	}
	return filepath.Join(home, name)
}

// parseNetrc parses the contents of a .netrc file, returning the
// credentials for each machine mentioned in it.
func parseNetrc(data string) map[string]gerrit.BasicAuth {
	entries := make(map[string]gerrit.BasicAuth)
	var machine, login, password string
	flush := func() {
		// The first entry for a machine wins, as in curl and git.
		if machine != "" && login != "" {
			if _, ok := entries[machine]; !ok {
				entries[machine] = gerrit.BasicAuth{Username: login, Password: password}
			}
		}
		machine, login, password = "", "", ""
	}
	lines := strings.Split(data, "\n")
	for i := 0; i < len(lines); i++ {
		toks := strings.Fields(lines[i])
		for j := 0; j < len(toks); j++ {
			// A token's value may be on the following line, so the
			// state is carried between lines.
			value := func() string {
				if j+1 < len(toks) {
					j++
					return toks[j]
				}
				return ""
			}
			switch toks[j] {
			case "machine":
				flush()
				machine = value()
			case "default":
				flush()
			case "login":
				login = value()
			case "password":
				password = value()
			case "macdef":
				// The macro's body runs to the next empty line.
				value()
				for i++; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
				}
				j = len(toks)
			}
		}
	}
	flush()
	return entries
}

// cookieAuth returns the cookie for host held in the file named by the
// http.cookiefile git configuration setting, if there is one. This is
// how credentials for googlesource.com servers are usually stored.
func cookieAuth(host string) gerrit.Auth {
	path, err := gitConfig("http.cookiefile")
	if err != nil || path == "" {
		return nil
	}
	if rest, ok := strings.CutPrefix(path, "~"+string(filepath.Separator)); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		path = filepath.Join(home, rest)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(data), "\n") {
		// Netscape cookie file format: domain, whether the domain
		// applies to subdomains, path, secure, expiry, name, value.
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) < 7 || !cookieDomainMatches(host, f[0]) {
			continue
		}
		return gerrit.CookieAuth{Name: f[5], Value: f[6]}
	}
	return nil
}

// cookieDomainMatches reports whether a cookie for the given domain
// should be sent to host.
func cookieDomainMatches(host, domain string) bool {
	if d, ok := strings.CutPrefix(domain, "."); ok {
		return host == d || strings.HasSuffix(host, domain)
	}
	return host == domain
}
