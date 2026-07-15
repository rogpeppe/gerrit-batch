# gerrit-batch — design

`gerrit-batch` is a command-line tool for applying an operation to a set
of related Gerrit changes ("CLs"), most commonly a chain of changes
stacked on top of one another.

Motivating examples:

- +2 all the CLs in this chain
- make all the CLs in the chain after this CL private
- add some user as a reviewer on all these CLs
- submit all these CLs
- submit all the CLs in the chain up until the first one that has failed CI

## Goals

- **Simple**: a small number of commands, each doing one thing.
- **Composable**: selecting *which* changes to operate on is separate
  from *what* to do to them, and the two are connected with an ordinary
  Unix pipe. Standard tools (`grep`, `head`, `tac`, `jq`) slot in
  naturally.
- **Predictable ordering**: operations apply from the bottom of the
  chain (oldest ancestor) to the top (newest), unless explicitly
  reversed.
- **Safe**: dry-run support everywhere; stop on first error by default;
  re-running a partially-completed batch is safe.

## Overall shape

The tool is a single binary with subcommands in two categories:

**Selectors** produce a list of changes on stdout, one per line:

	gerrit-batch chain [change]      # the chain containing a change
	gerrit-batch match query         # filter stdin by a Gerrit query
	gerrit-batch while query         # longest prefix of stdin matching a query

**Actions** consume a list of changes (from stdin or arguments) and
apply an operation to each in order:

	gerrit-batch review [labels...]
	gerrit-batch submit
	gerrit-batch set attr[=value]...
	gerrit-batch reviewer [-cc] [-remove] users...
	gerrit-batch abandon | restore

A typical invocation is a pipeline:

	gerrit-batch chain | gerrit-batch review Code-Review=+2

For convenience, when an action is given no changes (no arguments and
stdin is a terminal), it operates on the whole chain containing the
current git checkout's HEAD, oldest first. So inside a checkout, the
common cases collapse to a single command:

	gerrit-batch review +2
	gerrit-batch submit

## The line format

Selectors emit one change per line: the change number, then a tab, then
human-oriented context — the change's position in the chain, its state,
the votes on it and its subject:

	551234	1/3 N   [CR+2 V+1] cue/load: support loading from a fs.FS
	551235	2/3 NP  [CR+2 V+1] cue/load: use the new loader interface
	551236	3/3 N   [CR+2 V-1] cmd/cue: wire up the loader

The state is `N` for new, `M` for merged or `A` for abandoned, followed
by `P` if the change is private and `W` if it is a work in progress.
Each label shows its most negative vote if it has one and otherwise its
most positive, so a veto is never hidden behind an approval; labels with
no votes are left out. The columns are padded so that the subjects,
which are what the eye scans for, line up.

Actions parse only the first whitespace-separated field of each line
and ignore the rest, so selector output is simultaneously
human-readable and machine-consumable, and `grep`/`head`/`tac` work on
it directly. Blank lines and lines starting with `#` are ignored.

A `-json` flag on selectors emits one JSON object per line (the Gerrit
ChangeInfo, lightly trimmed) for use with `jq`.

## Referring to changes

Anywhere a change can be named, the following forms are accepted:

- a change number: `551234`
- a Change-Id: `I8473b95934b5732ac55d26311a706c9c2bde9940`
- a Gerrit URL: `https://review.example.org/c/proj/+/551234`
- a git commit-ish in the current checkout (resolved via its
  `Change-Id` footer): `HEAD`, `HEAD~2`, a branch name, a SHA

If no change is named where one is expected, `HEAD` is assumed.

## Selectors

### `gerrit-batch chain [flags] [change]`

Prints the chain of changes containing *change* (default `HEAD`), in
git ancestry order, **oldest first**. The chain is computed from
Gerrit's "related changes" for the change's current revision, which
follows the parent relationship between the changes' commits.

By default only open changes are listed; merged ancestors and abandoned
changes are omitted (`-all` includes them, marked by status).

Flags:

- `-from change` — start at *change* (inclusive), dropping everything below it
- `-after change` — start just above *change* (exclusive)
- `-to change` — end at *change* (inclusive), dropping everything above it
- `-before change` — end just below *change* (exclusive)
- `-r` — reverse: newest first
- `-all` — include merged and abandoned changes
- `-json` — JSON output

If the chain is not linear (a change has more than one open descendant),
`chain` follows only the ancestry path through the named change and its
linear descendants; if the branch point is above the named change it is
an error unless `-r`/`-to` make the selection unambiguous. (First
version: report an error listing the branches; fancier handling can
come later.)

### `gerrit-batch match query`

Copies stdin to stdout, keeping only changes that match the given
[Gerrit search query](https://gerrit-review.googlesource.com/Documentation/user-search.html),
e.g. `label:Code-Review<2` or `-is:private`. Implemented as a single
Gerrit query of the form `(change:N1 OR change:N2 OR ...) AND (query)`.

### `gerrit-batch while query`

Like `match`, but stops at the first change that does *not* match,
emitting only the matching prefix. This is the "up until the first
failure" primitive:

	gerrit-batch chain | gerrit-batch while label:Verified=+1 | gerrit-batch submit

## Actions

All actions:

- read changes from stdin, or from trailing arguments if any are given,
  or default to `chain HEAD` when stdin is a terminal;
- apply the operation to each change **in input order** (i.e. oldest
  first when fed from `chain`), sequentially;
- print one line per change as they go, reporting what was done;
- stop at the first error, reporting which changes were and were not
  processed (`-k` continues past errors, exiting non-zero at the end);
- skip, with a note, changes already in the requested state (already
  merged, label already set, reviewer already present, ...), so
  re-running an interrupted batch is safe;
- support `-n` (dry run): print what would be done without doing it.

### `gerrit-batch review [flags] [label...]`

Sets review labels and/or posts a message on each change.

Labels are given as `Name=value` (`Code-Review=+2`); the shorthands
`+2 +1 0 -1 -2` mean `Code-Review` with that value.

	gerrit-batch review +2
	gerrit-batch review Code-Review=+1 Trust=+1 -m 'looks good'

Flags: `-m message`.

### `gerrit-batch submit`

Submits each change, oldest first. Already-merged changes are skipped;
the first change that cannot be submitted (missing approvals, merge
conflict) stops the batch.

### `gerrit-batch set attr[=value]...`

Sets change attributes. A bare `attr` means `attr=true`.

Attributes (first version):

- `private` / `private=false`
- `wip` / `wip=false` (work-in-progress ⇄ ready for review)
- `topic=name` (`topic=` clears it)
- `hashtag=name` (`hashtag=-name` removes)

Examples:

	gerrit-batch chain -after HEAD | gerrit-batch set private
	gerrit-batch chain | gerrit-batch set topic=fs-loader

### `gerrit-batch reviewer [flags] user...`

Adds each named user as a reviewer on each change. Users may be given
as email addresses, usernames, or anything else Gerrit's reviewer
resolution accepts.

Flags: `-cc` (add as CC instead), `-remove`.

	gerrit-batch chain | gerrit-batch reviewer alice@example.org

Unlike the other actions, **every positional argument is a user**, since
a username cannot be told apart from a change reference. The changes
therefore come from stdin or from the HEAD-chain default only.

### `gerrit-batch abandon` / `gerrit-batch restore`

Abandon or restore each change. `-m message` posts a message on each.
`abandon` applies newest-first internally (children before parents)
regardless of input order, since abandoning a parent before its child
is usually wrong; input order still determines *which* changes are
affected. `restore` has no such need — a restored change whose parent is
still abandoned is merely waiting for it, not stranded — so it follows
the input order like every other action.

`abandon` asks for confirmation when it would touch more than one
change, unless `-y` is given.

## The motivating examples, revisited

	# +2 all the CLs in this chain
	gerrit-batch review +2

	# make all the CLs in the chain after this CL private
	gerrit-batch chain -after HEAD | gerrit-batch set private

	# add a user as a reviewer on all these CLs
	gerrit-batch reviewer alice@example.org

	# submit all these CLs
	gerrit-batch submit

	# submit all the CLs in the chain up to the first one that failed CI
	gerrit-batch chain | gerrit-batch while label:Verified=+1 | gerrit-batch submit

And because it's just lines on pipes:

	# +2 only the cmd/cue changes in the chain
	gerrit-batch chain | grep cmd/cue | gerrit-batch review +2

	# submit at most the first three
	gerrit-batch chain | head -3 | gerrit-batch submit

## Global flags

Accepted by every subcommand:

- `-n` — dry run: print the operations that would be performed
- `-k` — keep going past per-change errors (actions only)
- `-g url` — Gerrit server base URL
- `-v` — verbose: log REST requests

## Configuration and authentication

**Server discovery**, in order of precedence:

1. `-g` flag
2. `$GERRIT_BATCH_SERVER`
3. inferred from the `origin` remote of the enclosing git checkout
   (as `git-codereview` does), including handling of
   `commondir`/worktrees

**Authentication** uses Gerrit's standard HTTP password mechanism, which
is ordinary HTTP basic auth (and, on googlesource.com, a cookie).
Credentials are found in, in order:

1. `~/.netrc`
2. the cookie file named by `git config http.cookiefile` (`.gitcookies`)
3. `git credential fill`

The first two are keyed by host and so match only the server they are
meant for, which is why they can safely come first: git is asked only
when neither knows the server.

The third is the one that matters most in practice, and it was missing
from the first implementation. Most people's HTTP credentials are not in
either file — they are in a **credential helper** (libsecret on Linux,
the macOS keychain, the Windows credential manager, `store`, `cache`),
and `git credential fill` is the only way to reach all of them. Without
it, gerrit-batch fell back to anonymous requests against servers like
`cue.gerrithub.io`, which silently hides private changes rather than
reporting an authentication failure.

Two environment variables are set when shelling out to git:

- `GIT_TERMINAL_PROMPT=0`, so a missing credential fails rather than
  hanging a pipeline on a prompt;
- `GIT_ASKPASS=` (set but empty), because `GIT_TERMINAL_PROMPT=0` alone
  is not enough: git falls back to an askpass program, and `SSH_ASKPASS`
  is set as a matter of course on desktops, so a password dialog would
  otherwise appear out of nowhere. Git skips askpass when `GIT_ASKPASS`
  is set but empty.

gerrit-batch therefore only ever *reads* credentials, never establishes
them: set them up with git as usual and gerrit-batch will find them.

## Implementation notes

- Go module `github.com/rogpeppe/gerrit-batch`; `main` package at the
  root, with the Gerrit client in an internal package
  (`internal/gerrit`).
- Gerrit REST endpoints used:
  - `GET /changes/{id}/revisions/current/related` — chain discovery
  - `GET /changes/?q=...&o=LABELS&o=CURRENT_REVISION` — queries, list output
  - `POST /changes/{id}/revisions/current/review` — review, labels
  - `POST /changes/{id}/submit`
  - `POST /changes/{id}/private`, `DELETE .../private`, `.../wip`,
    `.../ready`, `PUT .../topic`, `POST .../hashtags`
  - `POST /changes/{id}/reviewers`, `DELETE /changes/{id}/reviewers/{user}`
  - `POST /changes/{id}/abandon`, `.../restore`
- The client is hand-rolled in `internal/gerrit` (~400 lines), so the
  tool has no non-test dependencies. The two candidate libraries were
  measured and rejected: `golang.org/x/build/gerrit` has the best
  authentication story of the three but lacks private, restore,
  `SetTopic` and `AddReviewer` — exactly what this tool needs — and its
  request method is unexported, so the gaps cannot be filled without
  forking; `github.com/andygrunwald/go-gerrit` covers every endpoint but
  is 9k lines of mostly-unused surface, and its authentication is manual
  (`SetCookieAuth(name, value)`), so the `.netrc`/`.gitcookies` loading
  would have been hand-written either way.
- The related-changes response lists revisions newest-first and
  includes patchset numbers; `chain` must reverse it and should warn
  when a listed relationship is against a non-current patchset
  (the chain needs rebasing).
- Command dispatch: stdlib `flag` with a simple subcommand switch; no
  CLI framework needed.

## Alternatives considered

**One monolithic command** (`gerrit-batch -after HEAD -while ... submit`)
was rejected: every action would grow every selection flag, and
nothing composes with standard tools. The pipeline shape keeps each
piece trivial and makes the tool extensible from the shell.

**Selector and action in one invocation** (`gerrit-batch chain submit`)
saves a few keystrokes but creates a second grammar for exactly what
pipes already do. The terminal-default (`gerrit-batch submit` ⇒ chain
of HEAD) recovers the brevity for the common case.

**Parallel execution of actions** was deliberately omitted: chain
operations are order-dependent (submit especially), chains are short,
and sequential execution makes failure reporting trivial.

## Resolved questions

These were open when the design was written; the implementation settled
them as follows.

1. **Confirmation for `submit` and `abandon`**: yes, both prompt when
   they would touch more than one change, with `-y` to skip. The prompt
   is asked on `/dev/tty`, since stdin is usually the selector's pipe,
   and is skipped entirely unless stdout is a terminal — so scripts and
   redirected pipelines are never blocked.
2. **Defaulting actions to the HEAD chain**: kept as designed. `-n`
   makes it cheap to check, and the confirmation prompt covers the
   destructive cases.
3. **Local predicates in `while`/`match`**: not in v1. Gerrit's query
   syntax covers every motivating example, and `-json` plus `jq` covers
   the rest without inventing a second filter language.
4. **Non-linear stacks**: error out, listing the branch heads, with
   `-to`/`-before` to choose one. Two refinements emerged while
   testing: an *abandoned* change is a dead end rather than a branch, so
   a fork whose other side is abandoned resolves by itself; and when a
   change has exactly one child it is followed whatever its state, or
   `-all` could not see past a merged or abandoned change in the middle
   of a chain.

## Decisions made during implementation

- **A bare vote must carry its sign.** `+2` is a vote, `551234` is a
  change. Without this rule `review +2 551234` silently reads the change
  number as a Code-Review vote of 551234. `0` needs no sign, since there
  is no change numbered 0. A signed *value* after a label name is still
  optional: `Code-Review=2` is fine.
- **`reviewer` takes only users as positional arguments.** Every other
  action reads unrecognized arguments as change references, but a
  username cannot be told apart from a change reference, so `reviewer`
  takes its changes from stdin or the HEAD-chain default only.
- **Flags and positionals may interleave**, as in
  `review Code-Review=+1 -m 'looks good'`. Arguments that look like
  flags but are not defined are treated as positional for `review`
  (which needs `-1` and `-2`) and for `match`/`while` (whose queries may
  be negated, as in `-is:private`); for every other command they are
  reported as unknown flags rather than quietly taken for changes.
- **`-n` is accepted by every command** as the design says, but it only
  means anything to the actions; the selectors do not change anything to
  begin with.
- **Server discovery gained a `gerrit-batch.server` git setting**,
  between `$GERRIT_BATCH_SERVER` and the origin remote, for checkouts
  whose remote does not imply the review server.
- **The line format** is `<number>\t<i>/<n> <state> [<votes>] <subject>`,
  where state is `N`/`M`/`A` for new, merged and abandoned, followed by
  `P` for private and `W` for work in progress, and votes are shown with
  abbreviated label names (`CR+2 V-1`). Each label shows its most
  negative vote if it has one and otherwise its most positive, so one
  veto is never hidden behind an approval. The position and vote columns
  are padded so the subjects line up; since actions read only the first
  field, this costs nothing.

## Testing

End-to-end tests use `testscript`, driving the real binary against an
in-memory fake Gerrit server (`internal/fakegerrit`), which implements
the REST endpoints above and enough of the search query language to run
the queries in the examples. Each script sets the server's changes up
from a JSON file, runs pipelines, and checks the output and the
resulting server state.

The fake builds its JSON responses from literal field names rather than
by reusing `internal/gerrit`'s types, so that a mistake in either
package's idea of the wire format shows up as a failure instead of
cancelling out.

Two things the fake does not model, deliberately: it does not check
credentials (it only records whether the client used the authenticated
`/a/` paths), and it does not implement Gerrit's submit rules — a test
that wants a submit to fail says so with an `errors` entry on the
change, which keeps the test's intent in the test rather than in the
fake.
