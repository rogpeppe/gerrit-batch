# gerrit-batch

Apply an operation to a whole chain of Gerrit changes.

	go install github.com/rogpeppe/gerrit-batch@latest

Run from inside a git checkout, the common cases are one command:

	gerrit-batch review +2                                  # +2 every CL in this chain
	gerrit-batch submit                                     # submit them all, oldest first
	gerrit-batch reviewer alice@example.org                 # add a reviewer to them all
	gerrit-batch chain -after HEAD | gerrit-batch set private

Selectors print a list of changes and actions apply an operation to each
change in such a list, so the two join with a pipe:

	# Submit the chain, but only as far as CI has passed.
	gerrit-batch chain | gerrit-batch while label:Verified=+1 | gerrit-batch submit

Selector output is one change per line, with the change number first and
human-readable context after, so ordinary tools work in between:

	$ gerrit-batch chain
	551234	1/3 N   [CR+2 V+1] cue/load: support loading from a fs.FS
	551235	2/3 NP  [CR+2 V+1] cue/load: use the new loader interface
	551236	3/3 N   [CR+2 V-1] cmd/cue: wire up the loader

	$ gerrit-batch chain | grep cmd/cue | gerrit-batch review +2
	$ gerrit-batch chain | head -3 | gerrit-batch submit
	$ gerrit-batch chain -json | jq -r 'select(.wip) | .url'

Actions apply from the bottom (oldest) of the chain upwards, skip
changes that are already as you want them — so an interrupted batch is
safe to re-run — and stop at the first error, naming the changes they
did not reach. `-n` shows what would happen without doing it.

## Commands

Selectors:

| | |
|---|---|
| `chain [change]` | the chain containing a change (`HEAD` by default), with `-from`/`-after`/`-to`/`-before` to slice it, `-r` to reverse it and `-all` to include merged and abandoned changes |
| `match <query>` | keep the changes matching a [Gerrit query](https://gerrit-review.googlesource.com/Documentation/user-search.html) |
| `while <query>` | keep changes up to the first that fails the query |

Actions:

| | |
|---|---|
| `review [label...]` | vote, as in `+2` or `Code-Review=+1 Trust=+1`, with `-m` to post a message |
| `submit` | submit each change |
| `set attr[=value]...` | `private`, `wip`, `topic=NAME`, `hashtag=NAME` (or `hashtag=-NAME`) |
| `reviewer <user>...` | add reviewers, with `-cc` and `-remove` |
| `abandon` / `restore` | abandon or restore each change |

Global flags, given after the command name: `-n` (dry run), `-k` (keep
going after errors), `-g url` (the Gerrit server), `-v` (log requests).

Run `gerrit-batch help <command>` for the details of any command.

## Naming changes

A change may be named by its number (`551234`), its Change-Id
(`I8473b95...`), its URL, or a git commit-ish in the current checkout
whose commit message carries a `Change-Id` footer (`HEAD`, `HEAD~2`, a
branch name, a SHA).

## Server and credentials

The Gerrit server is taken from the first of: the `-g` flag,
`$GERRIT_BATCH_SERVER`, the `gerrit-batch.server` git setting, or the
`origin` remote of the enclosing checkout (a `*.googlesource.com` remote
implies its `-review` host).

Credentials come from `~/.netrc`, from the cookie file named by the
`http.cookiefile` git setting, or, failing those, from git itself via
`git credential fill` — which reaches whichever credential helper you
use (libsecret, the macOS keychain, the Windows credential manager,
`store`, `cache`). If you can already `git push` to the server over
HTTPS, there is nothing to set up.

gerrit-batch never prompts for a password: it reads the credentials you
already have and otherwise falls back to anonymous requests. Note that
an anonymous request cannot see **private** changes, and Gerrit reports
them as simply not existing rather than as an authentication failure —
so if a chain you can see in the browser comes back empty, check
`gerrit-batch chain -v` and see whether the requests are going to `/a/`.

## See also

[DESIGN.md](DESIGN.md) for why the tool is shaped this way.
