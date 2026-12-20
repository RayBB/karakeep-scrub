# karakeep-scrub

Removes tracking parameters (`utm_*`, `fbclid`, `mc_cid`, and site-specific ones
such as Substack's `publication_id`) from link bookmarks in a
[Karakeep](https://karakeep.app) instance.

It needs an API token that can write to your bookmark library, so this page starts
with what it does with that access.

## What it does to your library

- `scan` is read-only, and so is `params`. `clean --dry-run` is the same as `scan`.
- `clean` shows each proposed change and asks `y` (yes), `n` (no), `a` (all
  remaining) or `q` (quit). **Nothing is written without `--yes`/`-y`.**
- `--json` changes the output format and nothing else. `clean --json` and
  `undo --json` report the plan; add `--yes` when you actually mean it. With no
  terminal attached and no `--yes`, the tool refuses rather than guessing.
- Only bookmarks whose URL actually changes are written. Nothing else is patched,
  and a second run is a no-op.
- Changes go through Karakeep's API (`PATCH /api/v1/bookmarks/{id}`), not its
  database. Karakeep then re-crawls the bookmark at the new URL, so title,
  description and search index match. The flip side: the page is fetched again,
  and if it has changed or gone offline since you saved it, the stored content can
  change too. Take a Karakeep backup before your first `clean`.
- Each run that changes something writes a journal (mode `0600`) to
  `~/.local/state/karakeep-scrub/`, or to `--state-dir` /
  `$KARAKEEP_SCRUB_STATE`. The path is printed at the end of the run.
  `karakeep-scrub undo` replays the most recent journal; older ones are kept but
  must be named explicitly with `--journal`.
- URLs that cannot be parsed are counted, reported and skipped, never modified.

Network access: the tool talks to the Karakeep instance you configure. Your token
is sent only there. It contacts one other host, and only if you ask for it: the
ClearURLS rules (upstream `data.min.json`, or a URL you pass to `--rules`). There
is no telemetry.

## Install

```sh
go install github.com/RayBB/karakeep-scrub@latest
```

Or from a checkout: `go build -o karakeep-scrub .`

Requires Go 1.24 or later and uses only the standard library. There are no release
binaries and no container images yet.

## Configure

Create an API key in Karakeep under **Settings > API Keys**, then either export:

```sh
export KARAKEEP_URL=https://karakeep.example.com
export KARAKEEP_TOKEN=ak2_...
```

or write `~/.config/karakeep-scrub/config.json`:

```json
{
  "url": "https://karakeep.example.com",
  "token": "ak2_..."
}
```

```sh
chmod 600 ~/.config/karakeep-scrub/config.json
```

Flags override the environment, which overrides the config file. `--token` works,
but it lands in shell history and is visible in `ps`, so prefer the environment
or the config file.

The config file can also hold your own rules, described under
[Deciding what gets removed](#deciding-what-gets-removed).

## Commands

```sh
karakeep-scrub params    # every query parameter in the library, with a verdict
karakeep-scrub scan      # read-only: which bookmarks would change, and why
karakeep-scrub clean     # asks per bookmark: y / n / a / q
karakeep-scrub clean --yes
karakeep-scrub undo      # replay the most recent journal
karakeep-scrub version
```

| flag | effect |
|---|---|
| `--url URL` | Karakeep base URL |
| `--token TOKEN` | API token (see the note above) |
| `--config PATH` | config file to read |
| `--json` | machine-readable output; `clean`/`undo` report the plan unless `--yes` is also set |
| `--dry-run` | `clean`/`undo` only: describe the change, write nothing |
| `--yes`, `-y` | required to write without prompts |
| `--journal FILE` | `undo` only: replay a specific journal |
| `--rules SRC` | ClearURLs rules: a file path, an `https://` URL, or `clearurls` |
| `--no-builtin` | use only the `--rules` rules |
| `--refresh-rules` | re-fetch the cached ClearURLs rules |
| `--remove LIST` | extra parameters to remove, comma separated |
| `--keep LIST` | parameters to leave alone, comma separated |
| `--from-json FILE` | `scan`/`params` only: read a saved API response |
| `--state-dir DIR` | journal and cache directory (or `$KARAKEEP_SCRUB_STATE`) |

## Seeing what is in your library

Before changing anything, look at what the URLs actually carry:

```sh
karakeep-scrub params
```

```
PARAM         BOOKMARKS  HOSTS                                        VERDICT
v             94         m.youtube.com, www.youtube.com, youtube.com  kept
CMP           2          www.theguardian.com                          kept
pp            2          www.youtube.com                              built-in (host rule)
smid          2          www.nytimes.com                              kept
unlocked_article_code 2  www.nytimes.com                              kept
```

The `VERDICT` column says what the active rules would do, and which rule does it:
`kept`, `built-in`, `built-in (host rule)`, or `ClearURLs: <provider>`. That makes
it obvious when something important is a hair's breadth from being stripped. In
the table above, YouTube's `v=` is the video id and is correctly kept, while `pp`
is playback tracking and is not.

This is worth running with `--rules clearurls` too, since the verdicts then show
which parameters the community ruleset would catch.

## Deciding what gets removed

Three ways to adjust, from permanent to one-off.

**1. Protect something.** Anything you `keep` wins over every rule, including
ClearURLs and the built-ins:

```sh
karakeep-scrub scan --keep utm_campaign          # everywhere
karakeep-scrub scan --keep pointc.co:ref         # only on that host
```

**2. Add something.** For parameters the rulesets do not know yet:

```sh
karakeep-scrub clean --remove ref                # referral params, off by default
karakeep-scrub clean --remove 'tcpalm.com:gca-ft'
```

**3. Make it stick.** Put the same entries in the config file, so every run
follows your preference:

```json
{
  "url": "https://karakeep.example.com",
  "token": "ak2_...",
  "keep":    ["utm_campaign"],
  "remove":  ["ref", "tcpalm.com:gca-ds"]
}
```

Entries are `name` or `host:name`; hosts match subdomains. Config entries and flag
values are merged, so a durable preference plus a one-off experiment compose
cleanly.

The workflow that stays readable: `params` to see everything, adjust `keep` /
`remove` until the verdicts look right, `scan` to preview the exact URLs, then
`clean` and answer the prompts.

## What the built-in rules remove

Two tiers, deliberately:

- **Global**: tracking on any site. `utm_*` (by prefix), `fbclid`, `gclid`,
  `gbraid`, `wbraid`, `msclkid`, `twclid`, `yclid`, `igshid`, `mc_cid`, `mc_eid`,
  `_hsenc`, `_hsmi`, `mkt_tok`, `srsltid`, `cmpid`, `spm`, `s_cid`, `vero_id`,
  and a few more.
- **Host-scoped**: tracking only on particular sites, left alone everywhere else.
  - `*.substack.com`: `publication_id`, `post_id`, `r`, `isFreemail`,
    `triedRedirect`
  - `*.medium.com`: `source`
  - YouTube: `si`, `pp`
  - Patreon: `post_id`

`?source=` may be load-bearing on another site, so it is removed only where the
rules name the host. `--keep` is there for the cases where even that is too
aggressive.

One deliberate omission: bare `ref`. ClearURLS does not strip it either, because
on some sites it carries meaning rather than attribution, so it is opt-in:
`--remove ref`, or `--remove "example.com:ref"` for one host.

## ClearURLs rules (optional)

```sh
karakeep-scrub params --rules clearurls                 # fetch once, cached 7 days
karakeep-scrub scan --rules clearurls
karakeep-scrub scan --rules clearurls --refresh-rules   # force a re-fetch
```

The `clearurls` alias fetches the upstream
[ClearURLs rules](https://github.com/ClearURLs/Rules) and caches them under the
state directory. If a refresh fails, the cached copy is used and a warning is
printed. `--rules` also takes a file or any `https://` URL, for a pinned copy or
an offline machine. The rules are not bundled here: they are LGPL-3 data
maintained upstream.

Measured on the 22 URLs from a real library that needed cleaning:

| rules | flagged | result |
|---|---|---|
| built-in (default) | 18 of 22 | those 18 cleaned completely; the four links whose only parameter was `ref=` are not flagged, by the choice above |
| ClearURLs only (`--no-builtin`) | 18 of 22 | same four unflagged, and parameters left behind on four of the eighteen (Substack internals on three, Patreon `post_id` on one) |
| both (`--rules clearurls`) | 18 of 22 | same four unflagged, nothing left on the eighteen, and it also catches `CMP=` on the Guardian and `smid=` on the New York Times, which the built-ins do not know |

With `--remove ref` the missing four are covered too, which is the intended way
to get from 18 to 22.

Coverage is why `--rules` layers instead of replacing. Supported ClearURLs fields:
`urlPattern`, `rules`, `rawRules`, `exceptions` and `completeProvider`.
`referralMarketing` and `redirections` are ignored on purpose, because they would
replace a bookmark with a different URL. Providers that fail to compile, or that
have no `urlPattern`, are skipped with a warning.

Two details of that format matter. `rules` are regular expressions over parameter
names and must match the whole name, so a rule of `kw` means the parameter called
`kw`; matching them against `name=value` pairs would eat YouTube's `v=` whenever a
video id happened to contain `kw`, and a regression test covers exactly that.
`exceptions` apply to the whole URL.

## Limits

- Link bookmarks only; text and asset bookmarks are ignored.
- `undo` replays one journal at a time, and naming an older one is manual.
- Rules are per-run or per-config; there is no rule DSL beyond
  `name` and `host:name`.
- This belongs in Karakeep itself. If save-time cleaning lands
  ([#633](https://github.com/karakeep-app/karakeep/issues/633)), this tool is
  redundant.

## Development

```sh
go test ./...   # hermetic: client, rules and CLI suites use httptest servers
go vet ./...
```

The same checks run on every push in GitHub Actions (`.github/workflows/test.yml`).

## License

MIT. See [LICENSE](LICENSE).

The ClearURLS rules are not part of this repository and keep their own licence
(LGPL-3), which is one reason they are fetched at runtime rather than bundled.
