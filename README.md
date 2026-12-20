# karakeep-scrub

Strips tracking parameters (`utm_*`, `fbclid`, `mc_cid`, per-site cruft like
Substack's `publication_id` and Medium's `source=`) from the bookmarks in your
[Karakeep](https://karakeep.app) library.

Karakeep stores whatever URL you hand it, so newsletter and share-button links
arrive full of parameters that do nothing except identify you. This tool lists
them, asks before changing anything, and can undo a run.

Upstream request: [karakeep-app/karakeep#633](https://github.com/karakeep-app/karakeep/issues/633).

## Install

```sh
go install github.com/RayBB/karakeep-scrub@latest
```

Or from a checkout: `go build -o karakeep-scrub .`

## Configure

Create an API key in Karakeep under **Settings → API Keys**, then either:

```sh
export KARAKEEP_URL=https://karakeep.example.com
export KARAKEEP_TOKEN=ak2_...
```

or write `~/.config/karakeep-scrub/config.json` (mode `600` is a good idea):

```json
{ "url": "https://karakeep.example.com", "token": "ak2_..." }
```

Flags win over the environment, which wins over the config file.

## Use

```sh
# read-only: what would change?
karakeep-scrub scan

# interactive: y / n / a(ll) / q(uit) per bookmark
karakeep-scrub clean

# hands-off, e.g. from cron
karakeep-scrub clean --yes

# undo the most recent run
karakeep-scrub undo
```

`scan --json` emits machine-readable output for scripting. `clean --dry-run` is
an alias for `scan`.

To audit without touching the network (or to diff two dumps), point scan at a
saved API response:

```sh
curl -s -H "Authorization: Bearer $KARAKEEP_TOKEN" \
  "$KARAKEEP_URL/api/v1/bookmarks?limit=100" > dump.json
karakeep-scrub scan --from-json dump.json
```

## What it removes

The built-in ruleset is deliberately conservative, in two tiers:

- **Global**: unambiguous tracking names — `utm_*` (by prefix), `fbclid`,
  `gclid`, `gbraid`, `wbraid`, `msclkid`, `mc_cid`, `mc_eid`, `_hsenc`,
  `mkt_tok`, `igshid`, `si` on YouTube, `ref`, and friends.
- **Host-scoped**: names that are only tracking on particular sites, so they
  are never removed elsewhere. `publication_id`, `post_id`, `r`, `isFreemail`
  and `triedRedirect` on `*.substack.com`; `source` on `*.medium.com`; `si` on
  YouTube; `post_id` on Patreon.

That scoping is the point: `?source=` on some random site may be load-bearing,
so it stays unless the host says otherwise.

## ClearURLS rules

You can layer the community [ClearURLs rules](https://github.com/ClearURLs/Rules)
on top, which covers far more sites than the built-ins:

```sh
curl -LO https://raw.githubusercontent.com/ClearURLs/Rules/master/data.min.json
karakeep-scrub scan --rules data.min.json
```

`--rules` accepts a file or an `https://` URL. Only a subset of ClearURLS
semantics is implemented: `urlPattern`, `rules`, `rawRules`, `exceptions` and
`completeProvider`. Referral-marketing and redirection rules are ignored on
purpose — silently rewriting a bookmark to a *different* URL is not a decision
this tool should make for you. Providers that fail to compile are reported and
skipped rather than disabling the whole file.

One subtlety worth knowing: ClearURLS `rules` are regexes over parameter
**names**, matched in full, so a rule of `kw` means the parameter named `kw`.
Matching them unanchored against `name=value` pairs looks right and then eats
YouTube's `v=` whenever a video id happens to contain `kw`. There is a
regression test for exactly that.

## Safety

- Every change goes through `PATCH /api/v1/bookmarks/{id}`, so Karakeep
  re-crawls the new URL and its index stays consistent. Editing the SQLite file
  by hand would not.
- Runs are journalled to `~/.local/state/karakeep-scrub/*.json` (mode `600`),
  and `undo` replays a journal in reverse.
- Untouched bookmarks are never patched, and a second run is a no-op.
- Bookmarks with unparseable URLs are counted and skipped, never dropped.

## Limitations

- Links only; text and asset bookmarks are ignored.
- No per-user rules file yet — the built-ins plus ClearURLS is what you get.
- Karakeep itself is the right place for this. When it grows save-time cleaning,
  this tool becomes redundant.

## Development

```sh
go test ./...
go vet ./...
```

Tests are hermetic: the client and CLI suites run against `httptest` servers, so
nothing touches a real instance.
