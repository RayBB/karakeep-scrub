# karakeep-scrub

Strips tracking parameters (`utm_*`, `fbclid`, `mc_cid`, per-site cruft like
Substack's `publication_id`) from the bookmarks in your
[Karakeep](https://karakeep.app) library.

This tool rewrites rows in your bookmark library, which is exactly the kind of
thing you should be suspicious of. So before anything else, here is what it does
and does not do.

## Safety, up front

- **Nothing changes until you say so.** `scan` is read-only. `clean` shows every
  proposed rewrite and asks `y / n / a(ll) / q(uit)` per bookmark. Only
  `clean --yes` runs unattended, and `clean --dry-run` is an alias for `scan`.
- **Every change is journalled before you need it.** Runs write a JSON record to
  `~/.local/state/karakeep-scrub/` (mode `600`), and `karakeep-scrub undo`
  replays the most recent one. The journal path is printed at the end of every
  run.
- **Bookmarks that are already clean are never touched.** No blanket rewrites,
  no "normalise everything" pass, and a second run is a no-op.
- **Changes go through the Karakeep API**, not its database. Karakeep re-crawls
  the new URL itself, so titles, descriptions and the search index stay
  consistent. Editing the SQLite file by hand would not.
- **Unparseable URLs are counted and skipped**, never dropped.
- **Your token is only ever sent to the instance you configure.** No telemetry,
  no phoning home, and the ClearURLS import reads one file or URL you name.

## Install

```sh
go install github.com/RayBB/karakeep-scrub@latest
```

Or from a checkout: `go build -o karakeep-scrub .`

Requires Go 1.24+. No dependencies beyond the standard library.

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
karakeep-scrub scan              # read-only: what would change, and why
karakeep-scrub clean             # interactive: y / n / a(ll) / q(uit)
karakeep-scrub clean --yes       # hands-off, e.g. from cron
karakeep-scrub undo              # reverse the most recent run
```

Useful flags:

| flag | effect |
|---|---|
| `--json` | machine-readable output; also makes `clean` non-interactive |
| `--dry-run` | show what would change, touch nothing (same as `scan`) |
| `--rules SRC` | layer ClearURLS rules on the built-ins: a path, an https URL, or `clearurls` |
| `--no-builtin` | use only the rules file (see below for why you'd want this) |
| `--refresh-rules` | re-fetch the ClearURLS rules instead of using the cache |
| `--state-dir DIR` | where the journal lives, or `$KARAKEEP_SCRUB_STATE` |

### Auditing without network access

```sh
curl -s -H "Authorization: Bearer $KARAKEEP_TOKEN" \
  "$KARAKEEP_URL/api/v1/bookmarks?limit=100" > dump.json
karakeep-scrub scan --from-json dump.json
```

### Running in a container

`--state-dir` exists for containers. Without it the journal lands in the
container's throwaway filesystem, so `undo` has nothing to replay after the
container exits. Mount a volume and point the flag at it.

## What it removes

The built-in ruleset is deliberately conservative, in two tiers:

- **Global**: unambiguous tracking names — `utm_*` (by prefix), `fbclid`,
  `gclid`, `gbraid`, `wbraid`, `msclkid`, `mc_cid`, `mc_eid`, `_hsenc`,
  `mkt_tok`, `igshid`, `ref`, and friends.
- **Host-scoped**: names that are only tracking on particular sites, so they are
  never removed elsewhere. `publication_id`, `post_id`, `r`, `isFreemail` and
  `triedRedirect` on `*.substack.com`; `source` on `*.medium.com`; `si` and `pp`
  on YouTube; `post_id` on Patreon.

That scoping is the point: `?source=` on some random site may be load-bearing,
so it stays unless the host says otherwise.

## ClearURLS rules

Layer the community [ClearURLS rules](https://github.com/ClearURLs/Rules) on top
of the built-ins with one flag:

```sh
karakeep-scrub scan --rules clearurls           # fetch once, cached for 7 days
karakeep-scrub clean --rules clearurls --yes
karakeep-scrub scan --rules clearurls --refresh-rules   # force a re-fetch
```

`--rules` also takes a path or any `https://` URL, for a pinned copy or an
offline machine. The fetched document is cached under the state directory, so
repeat runs need no network, and a failed refresh falls back to the cached copy
with a warning rather than failing the run.

The ruleset is not vendored into this repo: it is LGPL-3 data maintained
upstream, and a stale embedded copy would quietly mislead.

### Does ClearURLS actually cover this stuff?

Measured, not assumed — the 22 URLs from a real library that needed cleaning:

| ruleset | caught | residue |
|---|---|---|
| built-in | 22 of 22 | none |
| ClearURLS alone (`--no-builtin`) | 18 of 22 | 4 links with only `?ref=` were not flagged at all; Substack `publication_id` / `post_id` / `r` / `isFreemail` / `triedRedirect` and Patreon `post_id` were left behind on 4 more |
| both (the default with `--rules`) | 22 of 22, plus sites the built-ins don't know | — |

ClearURLS has no Substack provider and no generic `ref` rule, which is why its
own results beat the built-ins on breadth but lose on these particular links. It
still earns its place: on the same library it also caught `CMP=` on the
Guardian and `smid=` on the New York Times, neither of which the built-ins know
about. Use both.

`--no-builtin` exists so you can see the community ruleset's own behaviour,
which is how the table above was produced.

Only a subset of ClearURLS
semantics is implemented: `urlPattern`, `rules`, `rawRules`, `exceptions` and
`completeProvider`. Referral-marketing and redirection rules are ignored on
purpose — silently rewriting a bookmark to a *different* URL is not a decision
this tool should make for you. Providers that fail to compile are reported and
skipped rather than disabling the whole file.

Two subtleties:

- ClearURLS `rules` are regexes over parameter **names**, matched in full, so a
  rule of `kw` means the parameter named `kw`. Matching them unanchored against
  `name=value` pairs looks right and then eats YouTube's `v=` whenever a video
  id happens to contain `kw`. There is a regression test for exactly that.
- The upstream file is `data.min.json`, wrapped in `{"providers": {...}}`, and
  entries may lack a `urlPattern`. An empty pattern would compile and match
  every URL, so those are skipped with a warning.

## Limitations

- Links only; text and asset bookmarks are ignored.
- No per-user rules file yet — the built-ins plus ClearURLS is what you get.
- Karakeep itself is the right place for this. When it grows save-time cleaning
  ([#633](https://github.com/karakeep-app/karakeep/issues/633)), this tool
  becomes redundant.

## Development

```sh
go test ./...     # hermetic: client, rules and CLI suites use httptest
go vet ./...
```
