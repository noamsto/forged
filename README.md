# forged

A local daemon that keeps one shared copy of pull/merge-request state from
code forges and serves it to local tools. Shells, editors, dashboards and
agents all ask the same question ("what is the state of PR 7?") many times a
minute; forged answers from memory, batches and coalesces the upstream
calls, and keeps the data fresh in the background only while someone is reading
it.

| Without it | With it |
| --- | --- |
| Every tool polls the forge on its own | One daemon fetches, everyone reads the same copy |
| Duplicate requests for the same PR or repo | Same-key and same-repo reads are coalesced and batched |
| Rate limits burn on idle polling | Only recently read entries are refreshed; a rate limit pauses the provider |

Only GitHub (`github.com`) is implemented. The model and provider interface are
forge-agnostic.

## Install

Flake package:

```fish
nix build github:noamsto/forged
nix run github:noamsto/forged -- version
```

Home Manager module (`flake.homeManagerModules.default`):

```nix
{
  imports = [ forged.homeManagerModules.default ];
  services.forged = {
    enable = true;
    # package = ...;     # default: this flake's package
    # ghPackage = pkgs.gh; # put on the daemon's PATH
    # extraArgs = [ "--lease-ttl" "20m" ];  # appended to `forged serve`
  };
}
```

The module installs the package and defines the user socket and service units.
For the hooks runner see [Hooks](#hooks).

Manual units: the package ships `share/systemd/user/forged.{socket,service}`
(and `forged-hooks.service`, see [Hooks](#hooks)).
Link them into `~/.config/systemd/user/`, then:

```fish
systemctl --user daemon-reload
systemctl --user enable --now forged.socket
```

The daemon calls the GitHub API using the token from `gh`, so `gh` must be on
its `PATH` and authenticated.

## Socket activation

The socket unit listens on `$XDG_RUNTIME_DIR/forged/forged.sock`
(`SocketMode=0600`, `DirectoryMode=0700`); systemd starts the daemon on the first
connection. Without activation, `forged serve` listens on `--socket`, else
the same default path (an error if `XDG_RUNTIME_DIR` is unset). A stale socket
file that nothing answers on is removed; `--socket` pointing at anything that is
not a socket is refused, and the socket is created `0600`. Clients resolve the
path from `FORGED_SOCKET`, else the default; with neither `FORGED_SOCKET` nor
`XDG_RUNTIME_DIR` set the client refuses to run (`forged pr` then falls back to
`gh`).

The daemon saves a snapshot of its entries every 60s and on shutdown
(`SIGINT`/`SIGTERM`) to `$XDG_STATE_HOME/forged/snapshot.json` (fallback
`~/.local/state`), and loads it at start. Loaded entries are cold until read, and
their max-age is measured from the original fetch time.

The snapshot format is version 2; a snapshot of another version is discarded at
start, so the first start after an upgrade begins empty. The conversation
(review threads, comments, all reviews) is never part of the snapshot.

## Freshness

| Rule | Value |
| --- | --- |
| Read max-age | 30s by default; `max_age=0` always fetches |
| Negative result (not found, empty branch lookup) | max-age capped at 15s |
| Terminal change (merged or closed) | max-age at least 1h; refreshed every 1h |
| Lease | A read leases an entry for 10m; unleased entries stop being refreshed |
| Hot (open, leased, checks pending while checks are wanted or mergeable unknown, focused, or invalidated within 5m) | Refetched every 25s; all due hot changes share one batched call |
| Warm (other leased entries) | Repo probed every 2m with a conditional request; refetched only if it changed |
| Warm hard refresh | Refetched in full at least every 10m, covering state the probe cannot see |
| Quiet back-off | Per key: while refetches find nothing changed, the warm interval doubles from 2m (4m, 8m) up to the 10m ceiling; a change resets it |
| Dormant by-branch key | A branch lookup whose changes are all merged or closed, or that came back empty 3 times in a row, is not polled. A read after its lease lapsed, a `focus=1` read or `invalidate` re-heats it. A dormant empty answer is fresh for the reader's max-age, not the 15s negative cap |
| Cold (unleased) | Not polled; evicted after 1h without a read |
| Search queries | No probe; refetched every 2m while leased, subject to the quiet back-off |
| Ref checks, runs list, run, job | Read max-age only (30s by default; `max_age=0` fetches now); no stale-while-revalidate and no terminal widening, since a rerun reopens a completed run. Not found is capped at 15s. Refetched every 25s only while a `watch` matches the entry (a completed or absent run every 2m); an unwatched entry costs nothing and is evicted after 1h without a read. Jobs are never polled |
| Rate limit | Any 429, or a 403 with `X-RateLimit-Remaining: 0`, a numeric `Retry-After` or a secondary-limit or abuse message, pauses the provider until `Retry-After`, else `X-RateLimit-Reset` (only when remaining is 0), else 1m; reads return the error, polling stops. `forged status` shows the end time as `stats.PausedUntil`; `stats.LastRateLimit` names the call kind (`Method`), limit kind (`primary`/`secondary`) and `Resource` of the latest limit; `stats.Budget` is the GraphQL budget from GitHub's response headers, the bucket GraphQL enforces (`gh api rate_limit` can report another window); runs and jobs use REST calls from the `core` bucket, reported as `stats.RESTBudget`, and the pause is provider-wide, so a REST limit also stops GraphQL reads; `stats.ListCalls` counts list fetches by trigger (`read`, `refresh`, `poll`, `invalidate`; a fetch shared by several callers counts once, under the caller that started it). Commit lists add about 101 connection requests per PR (`commits(100)` each carrying `authors(100)`), which GitHub bills as about 1 point per PR and about 5 per chunked request of 5 PRs, metered in `stats.Calls` as `Commits` |
| Failed poll | Exponential backoff, up to 10m |

Caveats and controls:

- A closed PR that is reopened is picked up when the repo's open list is next
  fetched or probed, or by `invalidate`.
- `invalidate` on a change refetches it now and keeps it hot for 5m. `invalidate`
  on a repo refetches the repo's open list and marks the repo's cached changes
  stale, so the next read or tick refetches them instead of all being refetched
  eagerly.
- `focus=1` on a read keeps a change hot for the lease.
- The conversation of a change is fetched only when a read asks for it, one
  provider call for all changes missing a fresh one, and cached per change. It is
  refetched when the change's `updatedAt` or head differs from when it was
  fetched, on `invalidate` of the change, of its repo, or of a by-branch list the
  daemon already holds the change in, or when it is older than the read's max-age
  (`max_age=0` always refetches). It is not polled.
- The commits of a change are fetched only when a read asks for them, in
  provider requests of at most 5 PRs, and cached per change stamped by its
  `updatedAt` and head SHA. They are refetched when that stamp moves, on
  `invalidate` of the change, of its repo, or of a by-branch list the daemon
  already holds the change in, or when they are older than the read's max-age
  (`max_age=0` always refetches). They are never written to the snapshot and
  never polled.
- `serve` flags set the lease and the hot and warm intervals; other durations are
  fixed defaults.

## Daemon HTTP API

JSON over the unix socket. `repo` is `host/owner/name`, for example
`github.com/o/r`.

| Route | Parameters | Returns |
| --- | --- | --- |
| `GET /v1/changes` | `repo`; optional `head` (branch), `author`, `state`, `limit`, `include` | Open changes of the repo, or the changes of that branch, filtered |
| `GET /v1/change` | `repo`, `number` (1 to 2147483647); optional `include` | One change |
| `GET /v1/search` | `forge`, `q`; optional `limit` (default 30, 1..100), `include=checks` | Changes matching a forge search query |
| `POST /v1/invalidate` | JSON body `{"key": <forge.Key>}`; the key is validated (kind, repo, number range, branch, query, limit) | `{}` after the refetch |
| `GET /v1/status` | none | `{"version", "stats"}` |
| `GET /v1/watch` | `repo`; optional `number` (omit for the whole repo), `ref`, `run` (`number`, `ref` and `run` are mutually exclusive), `types` (comma-separated event types), `since` (sequence number) | Newline-delimited JSON stream of change events (no state snapshot); response header `X-Forged-Target: pr`, `ref` or `run` names the target the daemon applied |
| `GET /v1/ref-checks` | `repo`, `ref` (branch, tag, full 40-character SHA or `HEAD`; kept exactly as given, so `refs/heads/main` and `main` are separate cache entries) | `{"ref", "sha", "checks": {...}, "fetchedAt"}`; `sha` is the resolved commit |
| `GET /v1/runs` | `repo`; optional `branch` (absent: the whole repo; present but normalising to empty, `branch=` or `branch=refs/heads/`, is 400), `limit` (1..100, trims the answer) | `{"runs": [...], "truncated", "fetchedAt"}`, newest first; `truncated` means GitHub holds more than the 100 runs fetched, whatever `limit` is |
| `GET /v1/run` | `repo`, `id` | `{"run": {...}, "fetchedAt"}` |
| `GET /v1/job` | `repo`, `id` | `{"job": {...}, "fetchedAt"}` with runner and steps |

The read routes (`changes`, `change`, `search`, `ref-checks`, `runs`, `run`, `job`) also take `max_age` (a Go duration
such as `1m`, or integer seconds). `focus=1` applies only to the PR routes and
is ignored by `ref-checks`, `runs`, `run` and `job`. The PR routes answer
`{"changes": [...], "fetchedAt": "...", "negative": false}`.

`ref-checks` carries the same `checks` object as a change (rollup, `truncated`,
runs with `id`, `runId`, `jobId`). An annotated tag is peeled one level to its
commit; a tag of a tag, a tree or a blob is 404. `POST /v1/invalidate` also takes
the keys `{"kind": "ref-checks", "repo", "ref"}`, `{"kind": "runs", "repo",
"branch"}` (empty branch: the whole repo), `{"kind": "run" | "job", "repo",
"id"}`. A provider without Actions support answers 501 on these routes.

`GET /v1/changes` parameters:

- `author` is a login (matched case-insensitively) or `@me`, which the daemon
  resolves to the login of its own token through the GraphQL viewer (once per
  provider; 501 if the provider cannot). The answer then carries `"author"`, the
  resolved login, so a client can tell a daemon that applied the filter from an
  older one that ignored it. Without `head` the filter runs on the repo's open
  list, which holds at most 1000 PRs, so an author's older PRs beyond that bound
  are not found. With `head` it runs on that branch's changes (all states, up to
  100).
- `state` is `open`, `closed`, `merged` or `all`; any value other than `open`
  needs `head` (400 otherwise). Without `state`, a `head` lookup returns every
  state, as before.
- `limit` is 1..100 and applies after `author` and `state`, newest (highest
  number) first.
- `include=conversation` attaches `conversation` (`reviewThreads`, `comments`,
  `reviews` and `threadsTruncated`, `commentsTruncated`, `reviewsTruncated`
  flags) to each change. It is capped at 50 changes per response (400 when the
  selection is larger, so combine it with `limit`). `GET /v1/change` takes it
  too. A provider without conversations answers 501.
- `include=commits` attaches `commits` to each change in gh's shape (`oid`,
  `messageHeadline`, `messageBody`, `committedDate`, `authoredDate`, `authors`
  with `id`, `login`, `name`, `email`), oldest first, silently the first 100
  commits, gh's own cap. It is capped at the same 50 changes per response as
  `conversation` (400 when the selection is larger, so a big
  `pr list ... --json commits` falls back to `gh`). `GET /v1/change` takes it
  too, `/v1/search` rejects it with 400. A provider without commits answers
  501. An older daemon answers 400 and `forged` falls back to `gh`.
- `include=checks` fetches the check rollup. `include` is a comma list of
  `conversation`, `checks` and `commits` (`include=conversation,commits`); any
  other value is 400. `GET /v1/change` and `/v1/changes` take all three,
  `/v1/search` takes `checks` and rejects `conversation` and `commits` with
  400. Lists never select check rollups:
  the daemon fetches them through batched single-change reads capped at 20 per
  call. A change nobody asked checks for carries `"checks": {"omitted": true}`
  with an empty rollup, so `checks.omitted: true` means "not fetched", not
  "no checks". An older daemon answers 400 to `include=checks`.

Changes also carry `createdAt`, `base.sha`, `mergeCommit`, `closingIssues`
(with `closingIssuesTruncated`), reviews with `id`, `authorAssociation` and
`commitOid`, check runs with `id`, `runId`, `runUrl` and `jobId`, and `stack`
(`number`, `size`, `baseRef`, `position`; omitted when the change is not
stacked).

`/v1/watch` answers 400 for an event type that does not apply to the target.
A `ref` target accepts `ref_checks.*` and `run.*`, a `run` target only
`run.completed`, a PR target only the PR types. A SHA or `HEAD` `ref` whose
`types` are all `run.*`, and an empty `ref` (including `refs/heads/`), also get 400.

The API changes only by addition. Clients must ignore unknown response fields
and the server ignores unknown query parameters, so a client talking to an older
daemon gets a successful answer that lacks the new data. Clients that depend on
a parameter check the answer (see Go client) instead of trusting it.

Errors are `{"error": "..."}` with these codes:

| Code | Meaning |
| --- | --- |
| 400 | Bad or missing parameter, invalid body |
| 404 | Change, ref, run or job not found |
| 501 | Operation unsupported by the provider |
| 502 | Upstream or provider failure (including rate-limit pause) |

```
curl --unix-socket $XDG_RUNTIME_DIR/forged/forged.sock 'http://x/v1/change?repo=github.com/o/r&number=1'
```

## CLI

```
forged serve [--socket PATH] [--snapshot PATH] [--lease-ttl D] [--hot-interval D] [--warm-interval D]
forged pr view|list ...        # gh-compatible subset
forged run list|view ...       # gh-compatible subset
forged job view <id> --json F  # forged only
forged checks <ref> --json F   # forged only
forged invalidate <host/owner/repo>[#N|@REF]
forged watch [-R owner/repo] [--pr N | --ref REF | --run ID] [--event t1,t2] [--since SEQ]
forged hooks [--config PATH]   # run local commands on change events
forged status                  # daemon version and stats, JSON
forged version
```

`invalidate github.com/o/r#5` refetches one change; `invalidate github.com/o/r`
invalidates the repo (see Freshness). `invalidate github.com/o/r@main`
refetches the checks of `main` and, unless the ref is `HEAD` or a full 40-hex SHA,
its workflow runs. An older daemon rejects it (`forged: daemon is older than
this client; restart it`).

### `pr` is a drop-in for a subset of `gh pr`

Output is shaped like `gh`'s `--json`. Anything outside the subset is handed to
the real `gh` unchanged (it replaces the process via exec), so you can alias
`gh pr` to it.

| Supported | Notes |
| --- | --- |
| `pr view <number, https://github.com/o/r/pull/N or branch name>` | `--json` with fields is required |
| `pr list` | open PRs by default; `--head`, `--author` (a login or `@me`), `--state open\|closed\|merged\|all`, `--limit` (default 30) |
| `-R/--repo`, `--json`, `--jq/-q` | `-H`, `-A`, `-s`, `-L` are the short forms of `--head`, `--author`, `--state`, `--limit` |
| `--max-age DURATION` | forged only; also `FORGED_MAX_AGE` |

A branch-name target is resolved by the daemon's by-branch list to the most
recently opened PR still open on the branch (the highest number, as `gh`
serves it); closed and merged PRs there are ignored, so a branch reopened as a
new PR is not shadowed by the old one. `gh` serves the newest PR in any state
when none is open, so a branch whose PRs are all closed or merged falls back to
`gh` rather than being answered "not found". Only a target shaped like a branch name
is resolved this way: it starts alphanumeric and continues with letters,
digits, `.`, `/`, `_` and `-`, without `..`, `//`, a trailing `/` or a `.lock`
ending; any other target, including a `_`-prefixed or non-ASCII branch name,
falls back to `gh`. A branch that matches is read with the usual daemon
freshness. With no open PR on the branch forged first re-reads the branch list
with a forced fresh fetch, so that negative is not the cached answer's: it
prints gh's own `no pull requests found for branch "<branch>"` on stderr with
exit 1 and never falls back to `gh`, except when the fresh list is full at 100
PRs, which cannot prove the branch has nothing open, holds only closed or merged
PRs, or answers a different branch; each falls back.

`--json` fields: `number`, `url`, `title`, `state`, `isDraft`, `headRefName`,
`headRefOid`, `baseRefName`, `mergeable`, `mergeStateStatus`, `reviewDecision`,
`statusCheckRollup`, `autoMergeRequest`, `updatedAt`, `author`, `id`, `labels`,
`assignees`, `mergedAt`, `closedAt`, `isCrossRepository`, `body`, `additions`,
`deletions`, `changedFiles`, `createdAt`, `baseRefOid`, `mergeCommit`,
`latestReviews`, `reviews`, `comments`, `closingIssuesReferences`, `commits`.

`commits` is served in gh's shape: `oid`, `messageHeadline`, `messageBody`,
`committedDate`, `authoredDate` and `authors` (`{id, login, name, email}`),
oldest first, silently the first 100 commits, which is gh's own cap. It is
fetched only for reads that ask for it; in `pr list` it works for at most 50
PRs (the daemon answers 400 above that, so the call falls back to `gh`), and
an older daemon answers 400 to the include, so the call falls back there too.

`reviews`, `comments` and `reviewThreads` need the conversation, which the daemon
fetches lazily only for reads that ask for these fields (see Freshness). In
`pr list` they work for at most 50 PRs (the daemon answers 400 above that, so the
call falls back to `gh`).
`statusCheckRollup` and `checkRuns` make the shim send `include=checks`; other
fields never do. When the answer still has `checks.omitted` (or the daemon is too
old and answers 400), the call falls back to `gh`.
`--author @me` is the user of the daemon's token, which can differ from the user
`gh` is logged in as.

Forged-only fields, shaped like gh's connections (top-level JSON arrays). `gh`
rejects them as unknown JSON fields, so they work only through `forged pr`; when
the request reaches the daemon and it cannot serve them, `forged` prints its own
error before the failing `gh` fallback. A request rejected before it reaches the
daemon (`pr list --state merged --json checkRuns` without `--head`) goes straight
to `gh`, which rejects the field without a forged error.

- `reviewThreads`: `[{id, isResolved, isOutdated, path, line, startLine,
  resolvedBy, comments, commentsTruncated}]`. `line` and `startLine` are `null`
  when unset, `resolvedBy` is `{login}` or `null`, `comments` items have the
  shape of `comments`. A truncated thread list is an error, since a bare array
  cannot carry the flag; `commentsTruncated` is per thread.
- `checkRuns`: `[{id, name, workflowName, status, conclusion, detailsUrl,
  workflowRunId, workflowRunUrl, jobId}]`, check runs only (no status contexts);
  `id` is always set, while `workflowRunId` and `jobId` are `0` (and
  `workflowRunUrl` empty) outside GitHub Actions, and `jobId` is `0` unless the
  details URL names the same run. `statusCheckRollup` is unchanged.

Known differences from `gh` in the served fields:

| Field | Difference |
| --- | --- |
| `reviews[]`, `latestReviews[]` | no `includesCreatedEdit`, `reactionGroups` |
| `comments[]` | no `includesCreatedEdit`, `isMinimized`, `minimizedReason`, `reactionGroups`, `viewerDidAuthor` (depends on who is asking) |
| `latestReviews[].id`, `latestReviews[].commit.oid` | real values; `gh`'s recorded output has empty strings |

Falls back to `gh` when:

- the command is not `pr view` or `pr list`, or a flag, field or target is not in
  the table above: `gh search prs`, issue commands, writes, `pr view` with no
  target, and `--author` values containing `/` or `[bot]` (bots are stored as
  bare logins);
- a field is served but the data is not exact: a truncated check rollup,
  `latestReviews`, closing issue list, `comments` or `reviews`, or a missing
  conversation. Forged-only fields error instead of falling back;
- the daemon predates the requested fields. GitHub always sets `createdAt`, so a
  change without it was cached by an older daemon or snapshot; forged then falls
  back (or errors for forged-only fields) instead of serving empty values;
- `--state` other than `open` is used with `list` but without `--head`, `--head`
  is combined with `--limit` above 100, or `--state`, `--head` or `--limit` is
  passed to `view`;
- the repository cannot be resolved to a single `github.com` remote (several
  remotes, or `gh repo set-default`), or the host is a GitHub Enterprise host;
- the daemon is unavailable, answers non-2xx, or the `--jq` expression fails to
  compile or fails at run time. Output is written only after jq succeeds, so a
  fallback never repeats lines.

The fallback drops `--max-age`, which `gh` does not know.

`FORGED_NO_FALLBACK=1` disables the fallback and reports the error instead.

Writes are out of scope: use `gh`. For a cross-repo list of your PRs there is no
`gh search prs` equivalent in the CLI; query `GET /v1/search` or `client.Search`
with `q=is:pr is:open author:@me`.

A token without Issues read access makes GraphQL return an error scoped to
`closingIssuesReferences`. Forged treats it as failing the whole list, by-branch
and search response, and the single PR on batch reads, so every read fails
(and `forged pr` falls back to `gh`) even if the field was not requested.

Divergences from `gh`: output is indented on a TTY but not colored; empty
lists are `[]` rather than `null`; multi-remote repositories are not resolved the
way `gh` does it.

### `run`, `job` and `checks`

Cached reads of GitHub Actions and of the checks on a commit. All three need
`--json` with fields, take `-R/--repo`, `--jq/-q` and `--max-age`, and print
indented JSON on a TTY.

| Command | Notes |
| --- | --- |
| `run list` | gh drop-in. `-b/--branch`, `-L/--limit` (default 20, at most 100), `-w/--workflow`, `-s/--status`, `-e/--event`, `-u/--user` |
| `run view <id>` | gh drop-in. Takes only `-R`, `--json`, `-q`, `--max-age` |
| `job view <id>` | forged only, no `gh` fallback |
| `checks <ref>` | forged only, no `gh` fallback. `<ref>` is a branch, tag, full 40-character SHA or `HEAD` |

`run` fields (gh's names and shape): `attempt`, `conclusion`, `createdAt`,
`databaseId`, `displayTitle`, `event`, `headBranch`, `headSha`, `name`, `number`,
`startedAt`, `status`, `updatedAt`, `url`, `workflowDatabaseId`, `workflowName`
(`name` and `workflowName` are both the workflow's name).

`job` fields: `completedAt`, `conclusion`, `databaseId`, `name`, `startedAt`,
`status`, `steps` (`{completedAt, conclusion, name, number, startedAt, status}`),
`url`, plus forged-only `runnerName`, `runnerGroupName`, `runnerId`, `runId`,
`runAttempt`, `headSha`, `labels`. A job no runner picked up has an empty
`runnerName`.

`checks` fields: `ref` (as asked), `sha` (the resolved commit), `rollup`
(`pass`, `fail`, `pending` or `none`), `truncated`, `statusCheckRollup` (the
shape of `pr view`) and `checkRuns` (the shape of `pr view --json checkRuns`).
Like `pr view`, a truncated list errors on `statusCheckRollup` and `checkRuns`.

`run list` and `run view` fall back to `gh` (`FORGED_NO_FALLBACK=1` errors
instead) for a subcommand other than `list` or `view`, a flag outside the table
(`--log`, `--log-failed`, `--web`, `--exit-status`, `--attempt`, `--verbose`),
no `--json`, a field that is not listed (`jobs`), a non-numeric id, `-L` above
100, an unresolvable repo, an unavailable or stale daemon, and a failing `--jq`.
`run view` also falls back when the run is not found, so `gh` prints its own
error.

The daemon filters only by branch. `-w` (matches the workflow name, file name
or id), `-s` (matches status or conclusion), `-e` and `-u` (the actor's login)
are applied by the client to the 100 newest runs, then trimmed to `-L`. When
GitHub holds more runs than that and fewer than `-L` matched, the answer may be
incomplete, so the call falls back to `gh`. `-b` and a branch `watch --ref` also
match `pull_request` runs from a fork branch of the same name: events carry no
`event` field, so check `forged run view <runId> --json event,workflowName`
(keep the `workflow_dispatch` run of your workflow), and gate on `ref_checks.*`
rather than `run.*`.

Ref checks keep the ref exactly as given, so `refs/heads/main` and `main` are
separate cache entries. Git resolves tags before heads, so a same-named tag
shadows the bare branch name; the qualified `refs/heads/main` is the
unambiguous form for merge gates. Runs and branch matching still strip
`refs/heads/` and `refs/tags/`. An empty ref (including `refs/heads/`) is
rejected (400, exit 2).

## Watching changes

`forged watch` prints one JSON change event per line until interrupted. The
repo comes from `-R`, `GH_REPO` or the git remote; `--pr N` narrows to one PR,
`--ref REF` to the checks and workflow runs of a branch, tag, full 40-character SHA or `HEAD`,
`--run ID` to one workflow run (at most one of the three),
`--event` to a list of types, and `--since SEQ` replays buffered events after
that sequence number first. A type that does not apply to the target exits 2. There is no `gh` fallback. Exit codes: 0 on
interrupt, 1 when the daemon is unavailable or the stream ended, 2 on bad usage.
When the stream ends after events (or with `--since`), stderr prints the
`--since` to reconnect with; if it ended before any event, stderr says
`stream ended before any event` with no resume hint.

Events carry `seq`, `type`, `repo`, `number`, `url`, `old`, `new`, `at` and, for
`review.submitted`, `review`. Actions events have `number` 0 and carry `ref`,
`sha` and, for runs, `runId`.

| Type | Emitted when |
| --- | --- |
| `checks.started` | the check rollup becomes pending |
| `checks.completed` | the rollup is pass or fail and differs from before, or the head changed |
| `review.submitted` | a new non-pending review appears |
| `review_decision.changed` | the review decision changes |
| `state.changed` | open, closed or merged changes (a reopen reports `open`) |
| `draft.changed` | the PR moves between draft and ready |
| `head.changed` | the head commit changes |
| `mergeable.changed` | mergeability changes |
| `ref_checks.started` | the rollup of the watched ref becomes pending (`old` the previous rollup, `new` `pending`) |
| `ref_checks.completed` | the rollup is pass or fail and differs from before, or the commit changed (`old`, `new` are rollups; `ref` as watched, `sha` the resolved commit) |
| `run.created` | a run appears in the branch's run list (`old` empty, `new` its status; `ref` the run's head branch, `sha` its head commit, `runId`) |
| `run.completed` | a run completes (`old` the previous status, `new` its conclusion; `runId`, `ref`, `sha` as for `run.created`) |
| `resync` | stream marker, not a change: the cursor fell out of the buffer |

Rules for consumers:

- Delivery is at-least-once. A consumer that falls too far behind has its stream
  closed; reconnect with the last `seq`.
- Re-read the PR (`--max-age 0`) after every (re)connect and after a `resync`:
  events are produced by diffing polls, so anything missed shows only in a fresh
  read.
- A `checks.completed` can be followed by `checks.started` when slower workflows
  register after a push. Act on the final `--max-age 0` read, not on the first
  `checks.completed`.
- A repo-wide watch (no `--pr`, `--ref`, `--run`) hot-polls every open PR of the repo, one batched
  fetch every 25s. A newly opened PR emits no event, since it has no baseline;
  re-list the repo on reconnect. A repo-wide watch and `forged hooks` never
  receive actions events.

To wait for a default-branch build, watch first, then read, then block:

```fish
forged watch -R owner/name --ref main --event ref_checks.started,ref_checks.completed &
forged checks main -R owner/name --json sha,rollup --max-age 0
```

Stop if `rollup` is `pass` or `fail` and `sha` is the expected commit (`none`
right after a merge means checks have not registered yet; if `rollup` is still
`none` for the expected `sha` after a few minutes, the commit has no checks, so
stop and report that). Otherwise block on `ref_checks.completed`, then read
again with `--max-age 0`. Use
`refs/heads/main` instead of `main` when a same-named tag could exist.

Targets and caveats for `--ref` and `--run`:

- `--ref` polls the ref's checks (when `ref_checks.*` is wanted) and, for a
  branch or tag name, the runs of that branch (when `run.*` is wanted); the first
  poll is a silent baseline, except that it announces completions of runs
  another entry already held unfinished (a real completion that may predate the
  subscription; match `run.completed` on `runId`). A full 40-character SHA or
  `HEAD` is not a branch, so it yields only `ref_checks.*`, and `--event` with
  only `run.*` types is rejected for it. A short SHA counts as a branch name for
  runs, so its `run.*` events never fire; pass the full 40-character SHA.
- `HEAD` is the default branch's tip on GitHub, not the local checkout. `HEAD`
  and `main` are separate cache entries, polled separately.
- The checks of a tag of a tag answer not found.
- `run.created` fires once per run. A rerun of a known run yields only
  `run.completed`. A run that starts and finishes between two polls yields both.
- The order of `run.created` and `run.completed` is not guaranteed across a
  run's entries; do not assume created arrives first.
- To hear `run.created` the branch's run list needs a baseline before the
  dispatch: start `watch --ref`, read `forged run list -b <ref> --max-age 0`,
  then dispatch. A list without `-b` seeds another entry.
- `--run ID` streams `run.completed` events for that run and never exits on
  its own; a rerun attempt yields another. A run completion is announced once
  per (run, attempt) cache-wide, and events emitted before subscribing are not
  delivered, so a read before the watch can leave it waiting forever. Watch
  first: start `forged watch -R owner/name --run ID` in the background, then
  `forged run view ID --json status,conclusion --max-age 0`; if completed, stop
  (the watch may stay silent for a run already done); otherwise stop after the
  first `run.completed`, then read again with `--max-age 0`.
- Entries are polled only while watched, and an entry unwatched for 1h loses
  its baseline, so re-read after every (re)connect, as for PRs.
- Against a daemon that predates these targets, `forged watch` prints
  `forged: daemon is older than this client; restart it` and exits 1 instead of
  streaming the repo's PR events.

## Hooks

`forged hooks` runs local commands when a change event matches a rule, for
chores such as a desktop notification on a failed check or removing the
worktree of a merged PR. It is a separate subscriber process with its own unit
that uses the same `Subscribe` API as `forged watch`. The daemon never runs
commands. Hooks act on the host they run on: each machine runs its own
`forged hooks` against its own daemon and config.

```toml
viewer = "me"   # default: `gh api user --jq .login`

[[rule]]
name = "notify-ci-failed"
repos = ["me/app"]
on = "checks.completed"
conclusion = "fail"
branch = "feat/*"
command = ["notify-send", "CI failed", "--", "{repo}#{number} {title}"]

[[rule]]
name = "cleanup-merged"
repos = ["me/app"]
builtin = "remove-merged-worktree"
checkout = "~/git/me/app"
```

### Config

`--config PATH`, default `$XDG_CONFIG_HOME/forged/hooks.toml`, else
`~/.config/forged/hooks.toml`. Unknown keys are rejected. The runner needs a
running daemon (socket activation starts it). The runner subscribes to the
event types its rules use, and asks the daemon for checks when handling a
`checks.*` event and whenever a command rule runs (it receives the whole change);
builtin-only events stay light.

Top level: `viewer`, the login "my PRs" means. Default: `gh api user --jq .login`,
resolved at start (an error if a rule needs it and it cannot be resolved).
Logins compare case-insensitively.

Each `[[rule]]`:

| Key | Meaning |
| --- | --- |
| `name` | Label for logs |
| `repos` | Required list of `owner/name`. This is also the subscription set: events of other repos are never seen |
| `on` | Event type (see [Watching changes](#watching-changes)). Required for `command` rules, forbidden for builtins |
| `from`, `to` | Match the event's `old` / `new` value, for example `to = "merged"`. Validated at load against the values that event type can carry: for example `checks.started` only has `to = "pending"`, `checks.completed` only `pass` or `fail`, and `review.submitted` has no `from` |
| `conclusion` | `pass` or `fail`; only with `on = "checks.completed"`, matches the event's `new` |
| `author` | PR author login. Default: the viewer. `"*"` = anyone |
| `branch` | Glob on the PR's head branch; `*` matches any run of characters including `/`, `?` one character |
| `command` | Argv array, run without a shell. Exactly one of `command` and `builtin` |
| `builtin` | `remove-merged-worktree` |
| `checkout` | Builtin only: absolute path (a leading `~` is expanded) of a clone of the repo. Never checked at load, only when a rule runs |
| `timeout` | `command` rules only (rejected on builtins). Go duration, default `60s`. The command is killed when it expires |

Events carry no branch or author, so for each event the runner reads the change
through the daemon (a read at most 1h old) and filters on that. If the read
fails the event is logged and dropped.
Rules run one at a time, in order.

### Placeholders

Replaced inside a single `command` element, so `"{repo}#{number}"` is one
argument:

| Token | Value |
| --- | --- |
| `{repo}` | `host/owner/name` |
| `{number}` | PR number |
| `{url}` | PR URL |
| `{type}` | Event type |
| `{old}`, `{new}` | The event's old and new value |
| `{branch}` | Head branch |
| `{base}` | Base branch |
| `{sha}` | Head commit |
| `{title}` | PR title |
| `{author}` | PR author login |

Other brace text (jq programs, `{{.Name}}`) is left alone. An unknown
lowercase `{word}` is a config error, to catch typos. There is no escape syntax.

### Environment and stdin

The command gets `FORGED_EVENT_TYPE`, `FORGED_REPO`, `FORGED_NUMBER`,
`FORGED_URL`, `FORGED_OLD`, `FORGED_NEW`, `FORGED_BRANCH`, `FORGED_BASE`,
`FORGED_SHA`, `FORGED_TITLE` and `FORGED_AUTHOR`. Inherited `FORGED_*`
variables are removed, except `FORGED_SOCKET`, so the command reaches the same
daemon. Stdin is JSON, the event and the change as the daemon serves them (the whole
change: it includes `createdAt`, `base.sha`, `mergeCommit`, `closingIssues` and
check run ids, and `stack` when stacked, and never the conversation):

```json
{"event": {"seq": 1, "type": "state.changed", "repo": {}, "number": 7, "old": "open", "new": "merged"}, "change": {}}
```

The command's output is captured and capped. It is logged at warn when the
command fails; success is logged at debug level only. A failing command is not
retried.

### Safety model

Branch names, titles and authors come from the forge and are attacker
controlled (anyone who can open a PR picks them).

- `command` is an argv array run directly, never through a shell.
- Substitution is one non-recursive pass inside an element, so a value never
  adds arguments and is never expanded again. `command[0]` cannot contain a
  placeholder.
- A value is data, but the program may still treat it as an option. If an
  element starts with a placeholder and expands to something starting with `-`,
  the run is refused, unless a literal `--` element comes earlier. Put `--`
  before placeholders where the program supports it, or prefix the element
  (`--title={title}`).
- Passing a value to `sh -c` or `eval` re-introduces a shell. Read it from
  `"$1"` or the environment, never splice it into the script.
- Rules match only your own PRs by default (`author` = viewer). Use
  `author = "*"` deliberately.

### Built-in: `remove-merged-worktree`

Fixed to `state.changed` to `merged`; `on`, `from`, `to`, `conclusion` and
`command` are not allowed. Needs `checkout`, a clone of the repo, and exactly one
entry in `repos`. It removes the worktree of `checkout` that has the merged
PR's head branch checked out, but only when all of these hold:

- the worktree is not the main one, and is not locked or detached;
- its `HEAD` is the PR's head commit;
- `git status --porcelain --untracked-files=all` is empty.

Otherwise it keeps the worktree and logs why. The removal is a plain
`git worktree remove` without `--force`, so ignored files are deleted along with
the worktree. A PR whose head was updated on the web after your last push keeps
its worktree on purpose (the heads differ), since the local branch may lack
those commits. The branch name is only compared in memory, never given to git.

### Reconcile

Events are edges, so a merge while the runner is down would be missed. Builtin
rules are therefore also level-triggered: at start, after every reconnect
without a cursor, and on a `resync` event, the runner checks each worktree of
`checkout` and removes those whose branch has a merged PR passing the rule's
filters. Only this reconcile pass is retried until it succeeds. Delivery to hooks is
at-most-once: an event whose change read or command fails is logged and
dropped, and `command` rules are edge-only, so expect no catch-up for events
missed while stopped or failed.

### Install

Home Manager (needs `services.forged.enable`):

```nix
services.forged.hooks = {
  enable = true;
  settings = {
    viewer = "me";
    rule = [
      {
        name = "cleanup-merged";
        repos = [ "me/app" ];
        builtin = "remove-merged-worktree";
        checkout = "~/git/me/app";
      }
    ];
  };
  extraPackages = [ pkgs.libnotify ];  # on the runner's PATH, with gh and git
  # gitPackage = pkgs.git;
};
```

The module writes `~/.config/forged/hooks.toml`, defines `forged-hooks.service`
(requires `forged.socket`, restarts on config change) and puts `gh`, `git` and
`extraPackages` on its `PATH`. The unit restarts on failure, but not on exit
status 2 (bad config or usage), which a restart cannot fix. Config is read once
at startup, so restart the service after editing it (Home Manager restarts it on
change).

Manually: link `share/systemd/user/forged-hooks.service` into
`~/.config/systemd/user/`, then:

```fish
systemctl --user daemon-reload
systemctl --user enable --now forged-hooks.service
```

The unit's `PATH` must contain `gh`, `git` and whatever your commands run. After
editing the config, run `systemctl --user restart forged-hooks`.

## Agent skill

[`skills/forged/SKILL.md`](skills/forged/SKILL.md) teaches agents to
read PR state through `forged pr`, to wait with `forged watch`
instead of polling, to read workflow runs, jobs and commit checks, and to point at `forged hooks` for cleanup chores. The flake installs it two ways:

- `nix build .#skill` puts `SKILL.md` at the root of the output.
- `nix build .#forged` includes it at
  `share/forged/skills/forged/SKILL.md`.

## Go client

```go
cl := client.New("") // "" = $FORGED_SOCKET or the default socket
maxAge := time.Minute
repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}

c, err := cl.Change(ctx, repo, 7, client.ReadOptions{MaxAge: &maxAge})
if errors.Is(err, client.ErrUnavailable) {
	// daemon not running: go to the forge directly
}
```

`Change`, `ListOpen`, `ByBranch`, `List`, `Search`, `Invalidate`, `Status` and `Subscribe`
(a channel of `forge.ChangeEvent`; number 0 watches the whole repo) map to the routes
above, as do `RefChecks(ctx, repo, ref, opts)`, `Runs(ctx, repo, client.RunQuery{Branch, Limit}, opts)`,
`Run(ctx, repo, id, opts)` and `Job(ctx, repo, id, opts)`, which return the value and its
fetch time. `SubscribeOptions.Ref` and `RunID` select the new watch targets. `ErrNotFound` means 404; other non-2xx responses are `*APIError`.

`List(ctx, repo, client.ListQuery{Head, Author, State, Limit}, opts)` maps to
`/v1/changes`. `ReadOptions.Checks` sets `include=checks` on `Change`, `List`,
`ListOpen`, `ByBranch` and `Search`; without it a change nobody asked checks for
has `Checks.Omitted` true and an empty rollup (a change someone else wants
checks for still carries them). `ReadOptions.Conversation` sets `include=conversation` on `Change`
and `List` and fills `Change.Conversation` (review threads, comments, all
reviews); other reads ignore it. `ReadOptions.Commits` sets `include=commits`
on `Change` and `List` and fills `Change.Commits` (oldest first, the first
100); `ListOpen`, `ByBranch` and `Search` ignore it, and `Change` fails with
`ErrStaleDaemon` when the answer carries none. `List` re-checks the answer: it applies `State`
and `Limit` itself, and returns `ErrStaleDaemon` when the daemon ignored
`Author` or `Conversation` (an older daemon), as does `Change` for
`Conversation`. A stale daemon never yields a silently unfiltered or empty
result; `forged pr` turns the error into the `gh` fallback.

`RefChecks`, `Runs`, `Run`, `Job` and `Subscribe` with `Ref` or `RunID` return
`ErrStaleDaemon` against a daemon that predates them: a 404 without the daemon's
JSON error body on the read routes, a watch response without `X-Forged-Target`,
and a 400 `unknown event type` for a new event type.

```go
changes, err := cl.List(ctx, repo, client.ListQuery{Author: "@me", Limit: 20},
	client.ReadOptions{Conversation: true})
if errors.Is(err, client.ErrStaleDaemon) {
	// restart the daemon, or go to the forge directly
}
```

## Out of scope

- `Search` (`/v1/search`, `client.Search`) exists only in the daemon and client;
  there is no CLI for it.
- GitHub Enterprise hosts: the provider serves `github.com` only, and the CLI
  falls back to `gh` for other hosts.
- `gh event listen`: the provider reports an events capability flag, but no push
  event source is implemented.
- Forge writes and mutations (hooks run local commands only), PR files,
  failed-job logs (`gh run view --log-failed`), `jobs` in `run view --json`,
  repo-wide run watching, remote daemons, other forges.

## Development

```fish
nix develop                                   # dev shell with Go and tools
nix develop -c go test -race ./...
nix fmt                                       # treefmt
nix build -L .#checks.x86_64-linux.go-gate    # the CI gate
```
