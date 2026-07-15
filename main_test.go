package main

import (
	"flag"
	"testing"

	"github.com/go-quicktest/qt"
	"github.com/rogpeppe/go-internal/testscript"

	"github.com/rogpeppe/gerrit-batch/internal/fakegerrit"
	"github.com/rogpeppe/gerrit-batch/internal/gerrit"
)

func TestMain(m *testing.M) {
	testscript.Main(m, map[string]func(){
		"gerrit-batch": main,
	})
}

// serverKey identifies the fake Gerrit server in a script's values.
type serverKey struct{}

func TestScripts(t *testing.T) {
	testscript.Run(t, testscript.Params{
		Dir:                 "testdata/script",
		RequireExplicitExec: true,
		Setup: func(env *testscript.Env) error {
			srv := fakegerrit.New()
			env.Defer(srv.Close)
			env.Values[serverKey{}] = srv
			env.Setenv("GERRIT_BATCH_SERVER", srv.URL())
			// GERRIT_URL keeps the address to hand for scripts that
			// clear GERRIT_BATCH_SERVER to test the other ways of
			// finding the server.
			env.Setenv("GERRIT_URL", srv.URL())
			// Point HOME into the work directory so that a script can
			// set up a .netrc, and keep git away from the system
			// configuration, so that the credentials and git settings
			// of whoever runs the tests cannot reach them. Without
			// this, a real credential helper configured on the machine
			// would be consulted by the auth tests.
			env.Setenv("HOME", env.WorkDir)
			env.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			return nil
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"gerrit": cmdGerrit,
		},
	})
}

// cmdGerrit implements the gerrit testscript command, which drives the
// fake Gerrit server backing the script:
//
//	gerrit load <file>	replace the server's changes with those in a JSON file
//	gerrit dump		write the server's changes to stdout as JSON
//	gerrit requests		write the path of each request received since the
//				last "gerrit requests" to stdout
func cmdGerrit(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		ts.Fatalf("gerrit does not support negation")
	}
	srv := ts.Value(serverKey{}).(*fakegerrit.Server)
	if len(args) == 0 {
		ts.Fatalf("usage: gerrit load <file> | gerrit dump | gerrit requests")
	}
	switch args[0] {
	case "load":
		if len(args) != 2 {
			ts.Fatalf("usage: gerrit load <file>")
		}
		ts.Check(srv.Load([]byte(ts.ReadFile(args[1]))))
	case "dump":
		if len(args) != 1 {
			ts.Fatalf("usage: gerrit dump")
		}
		data, err := srv.Dump()
		ts.Check(err)
		ts.Stdout().Write(data)
	case "requests":
		if len(args) != 1 {
			ts.Fatalf("usage: gerrit requests")
		}
		for _, p := range srv.TakeRequests() {
			ts.Stdout().Write([]byte(p + "\n"))
		}
	default:
		ts.Fatalf("unknown gerrit subcommand %q", args[0])
	}
}

func TestChangeNumberFromURL(t *testing.T) {
	tests := []struct {
		testName string
		url      string
		want     int
		wantOK   bool
	}{{
		testName: "canonical",
		url:      "https://review.example.org/c/proj/+/551234",
		want:     551234,
		wantOK:   true,
	}, {
		testName: "with patchset",
		url:      "https://review.example.org/c/proj/+/551234/3",
		want:     551234,
		wantOK:   true,
	}, {
		testName: "nested project",
		url:      "https://review.example.org/c/a/b/c/+/551234",
		want:     551234,
		wantOK:   true,
	}, {
		testName: "short form",
		url:      "https://review.example.org/c/551234",
		want:     551234,
		wantOK:   true,
	}, {
		testName: "bare number",
		url:      "https://review.example.org/551234",
		want:     551234,
		wantOK:   true,
	}, {
		testName: "with fragment",
		url:      "https://review.example.org/c/proj/+/551234/1//COMMIT_MSG#5",
		want:     551234,
		wantOK:   true,
	}, {
		testName: "git ref is not a URL",
		url:      "HEAD~2",
	}, {
		testName: "branch name is not a URL",
		url:      "feature/loader",
	}, {
		testName: "change id is not a URL",
		url:      "I8473b95934b5732ac55d26311a706c9c2bde9940",
	}, {
		testName: "no number in URL",
		url:      "https://review.example.org/dashboard/self",
	}, {
		testName: "wrong scheme",
		url:      "ssh://review.example.org/c/proj/+/551234",
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			n, ok := changeNumberFromURL(test.url)
			qt.Assert(t, qt.Equals(ok, test.wantOK))
			qt.Assert(t, qt.Equals(n, test.want))
		})
	}
}

func TestGerritServerForRemote(t *testing.T) {
	tests := []struct {
		testName string
		remote   string
		want     string
		wantErr  string
	}{{
		testName: "googlesource",
		remote:   "https://go.googlesource.com/tools",
		want:     "https://go-review.googlesource.com",
	}, {
		testName: "googlesource review host is left alone",
		remote:   "https://go-review.googlesource.com/tools",
		want:     "https://go-review.googlesource.com",
	}, {
		testName: "plain https",
		remote:   "https://review.example.org/proj",
		want:     "https://review.example.org",
	}, {
		testName: "port is kept",
		remote:   "http://localhost:8080/proj",
		want:     "http://localhost:8080",
	}, {
		testName: "ssh is not supported",
		remote:   "ssh://review.example.org:29418/proj",
		wantErr:  `cannot infer the Gerrit server from the origin remote "ssh://review.example.org:29418/proj": set \$GERRIT_BATCH_SERVER or use the -g flag`,
	}, {
		testName: "scp syntax is not supported",
		remote:   "git@github.com:rogpeppe/gerrit-batch",
		wantErr:  `cannot infer the Gerrit server from the origin remote "git@github.com:rogpeppe/gerrit-batch": .*`,
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			got, err := gerritServerForRemote(test.remote)
			if test.wantErr != "" {
				qt.Assert(t, qt.ErrorMatches(err, test.wantErr))
				return
			}
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(got, test.want))
		})
	}
}

func TestNormalizeServerURL(t *testing.T) {
	tests := []struct {
		testName string
		url      string
		want     string
		wantErr  string
	}{{
		testName: "bare host gets https",
		url:      "review.example.org",
		want:     "https://review.example.org",
	}, {
		testName: "trailing slash is removed",
		url:      "https://review.example.org/",
		want:     "https://review.example.org",
	}, {
		testName: "path prefix is kept",
		url:      "https://example.org/gerrit/",
		want:     "https://example.org/gerrit",
	}, {
		testName: "query and fragment are dropped",
		url:      "https://review.example.org/?q=x#y",
		want:     "https://review.example.org",
	}, {
		testName: "no host",
		url:      "https:///path",
		wantErr:  `invalid Gerrit server URL "https:///path": no host`,
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			got, err := normalizeServerURL(test.url)
			if test.wantErr != "" {
				qt.Assert(t, qt.ErrorMatches(err, test.wantErr))
				return
			}
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(got, test.want))
		})
	}
}

func TestParseVotes(t *testing.T) {
	tests := []struct {
		testName  string
		args      []string
		wantVotes map[string]int
		wantRest  []string
		wantErr   string
	}{{
		testName:  "bare vote means Code-Review",
		args:      []string{"+2"},
		wantVotes: map[string]int{"Code-Review": 2},
	}, {
		testName:  "negative bare vote",
		args:      []string{"-1"},
		wantVotes: map[string]int{"Code-Review": -1},
	}, {
		testName:  "zero",
		args:      []string{"0"},
		wantVotes: map[string]int{"Code-Review": 0},
	}, {
		testName:  "named labels",
		args:      []string{"Code-Review=+1", "Trust=+1"},
		wantVotes: map[string]int{"Code-Review": 1, "Trust": 1},
	}, {
		testName:  "changes are left for the caller",
		args:      []string{"+2", "551234", "I8473b95934b5732ac55d26311a706c9c2bde9940"},
		wantVotes: map[string]int{"Code-Review": 2},
		wantRest:  []string{"551234", "I8473b95934b5732ac55d26311a706c9c2bde9940"},
	}, {
		testName:  "a URL is not a vote",
		args:      []string{"https://review.example.org/c/proj/+/551234"},
		wantVotes: map[string]int{},
		wantRest:  []string{"https://review.example.org/c/proj/+/551234"},
	}, {
		testName:  "an unsigned number is a change, not a vote",
		args:      []string{"551234"},
		wantVotes: map[string]int{},
		wantRest:  []string{"551234"},
	}, {
		testName:  "a signed label value may be unsigned",
		args:      []string{"Code-Review=2"},
		wantVotes: map[string]int{"Code-Review": 2},
	}, {
		testName: "invalid vote value",
		args:     []string{"Code-Review=high"},
		wantErr:  `invalid vote "Code-Review=high": a vote must be a number such as \+2 or -1`,
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			votes, rest, err := parseVotes(test.args)
			if test.wantErr != "" {
				qt.Assert(t, qt.ErrorMatches(err, test.wantErr))
				return
			}
			qt.Assert(t, qt.IsNil(err))
			if test.wantVotes == nil {
				test.wantVotes = map[string]int{}
			}
			qt.Assert(t, qt.DeepEquals(votes, test.wantVotes))
			qt.Assert(t, qt.DeepEquals(rest, test.wantRest))
		})
	}
}

func TestChangeIDFromMessage(t *testing.T) {
	tests := []struct {
		testName string
		msg      string
		want     string
	}{{
		testName: "in the footer",
		msg:      "cue/load: fix it\n\nSome body text.\n\nChange-Id: I8473b95934b5732ac55d26311a706c9c2bde9940\n",
		want:     "I8473b95934b5732ac55d26311a706c9c2bde9940",
	}, {
		testName: "among other footers",
		msg:      "subject\n\nbody\n\nChange-Id: Iaaa\nSigned-off-by: Someone <s@example.org>\n",
		want:     "Iaaa",
	}, {
		testName: "a mention in the body is not the footer",
		msg:      "subject\n\nChange-Id: Ibody\n\nnot a footer\n",
		want:     "",
	}, {
		testName: "no Change-Id",
		msg:      "subject\n\nbody\n",
		want:     "",
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			qt.Assert(t, qt.Equals(changeIDFromMessage(test.msg), test.want))
		})
	}
}

func TestParseNetrc(t *testing.T) {
	got := parseNetrc(`
machine review.example.org login alice password secret
machine other.example.org
	login bob
	password hunter2
macdef greeting
	this is a macro body, not credentials
	machine ignored.example.org login nobody password nope

machine third.example.org login carol password pw3
`)
	qt.Assert(t, qt.DeepEquals(got, map[string]gerrit.BasicAuth{
		"review.example.org": {Username: "alice", Password: "secret"},
		"other.example.org":  {Username: "bob", Password: "hunter2"},
		"third.example.org":  {Username: "carol", Password: "pw3"},
	}))
}

func TestSplitFlags(t *testing.T) {
	tests := []struct {
		testName  string
		args      []string
		loose     bool
		wantFlags []string
		wantRest  []string
	}{{
		testName: "a loose command takes a vote shorthand as positional",
		args:     []string{"-1"},
		loose:    true,
		wantRest: []string{"-1"},
	}, {
		testName:  "a strict command leaves an unknown flag for the flag package to reject",
		args:      []string{"-1"},
		wantFlags: []string{"-1"},
	}, {
		testName:  "flags may follow positionals",
		args:      []string{"Code-Review=+1", "-m", "looks good", "-n"},
		wantFlags: []string{"-m", "looks good", "-n"},
		wantRest:  []string{"Code-Review=+1"},
	}, {
		testName:  "flag with attached value",
		args:      []string{"-m=hello", "+2"},
		wantFlags: []string{"-m=hello"},
		wantRest:  []string{"+2"},
	}, {
		testName:  "double dash makes everything positional",
		args:      []string{"-n", "--", "-m", "+2"},
		wantFlags: []string{"-n"},
		wantRest:  []string{"-m", "+2"},
	}, {
		testName:  "bool flag does not eat the next argument",
		args:      []string{"-n", "551234"},
		wantFlags: []string{"-n"},
		wantRest:  []string{"551234"},
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			// The review command's flags exercise both the bool and
			// the string cases.
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			(&reviewCmd{action: newAction()}).setFlags(fs)
			flags, rest := splitFlags(fs, test.args, test.loose)
			qt.Assert(t, qt.DeepEquals(flags, test.wantFlags))
			qt.Assert(t, qt.DeepEquals(rest, test.wantRest))
		})
	}
}
