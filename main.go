// Command karakeep-scrub removes tracking parameters from the URLs stored in a
// Karakeep bookmark library.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/RayBB/karakeep-scrub/internal/clean"
	"github.com/RayBB/karakeep-scrub/internal/journal"
	"github.com/RayBB/karakeep-scrub/internal/karakeep"
)

const version = "0.1.0"

const usage = `karakeep-scrub — strip tracking parameters from your Karakeep bookmarks

Usage:
  karakeep-scrub scan    list bookmarks whose URLs carry tracking params (read-only)
  karakeep-scrub clean   strip them: interactive by default, --yes for hands-off
  karakeep-scrub undo    revert the most recent clean, using its journal
  karakeep-scrub version

Connection flags (every command):
  --url URL          Karakeep instance, e.g. https://karakeep.example.com  [$KARAKEEP_URL]
  --token TOKEN      API token from Settings -> API Keys             [$KARAKEEP_TOKEN]
  --config PATH      config file (default: <config dir>/karakeep-scrub/config.json)

Cleaning flags:
  --rules PATH|URL   ClearURLS rules file (data.minify.json) to layer on the built-ins
  --dry-run          show what would change and touch nothing
  --yes, -y          apply every change without prompting
  --json             machine-readable output; on clean/undo it reports the plan
                     unless --yes is also given, because writes need --yes

Exit status is 0 even when nothing needed cleaning; 1 on error.
`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "karakeep-scrub: "+err.Error())
		os.Exit(1)
	}
}

func run(args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return errors.New("no command given")
	}
	switch args[0] {
	case "scan":
		return runScan(args[1:], out, errOut)
	case "clean":
		return runClean(args[1:], out, errOut)
	case "params":
		return runParams(args[1:], out, errOut)
	case "undo":
		return runUndo(args[1:], out, errOut)
	case "version", "--version", "-v":
		fmt.Fprintln(out, "karakeep-scrub "+version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	default:
		fmt.Fprint(errOut, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// connFlags are the flags needed to reach an instance.
type connFlags struct {
	url, token, config string
}

// parse stops the command when it should not continue: on a parse error, or
// when -h/-help was requested (which flag reports as an error).
func parse(fs *flag.FlagSet, args []string) (stop bool, err error) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return true, nil
		}
		return true, err
	}
	return false, nil
}

func addConnFlags(fs *flag.FlagSet, c *connFlags) {
	fs.StringVar(&c.url, "url", "", "Karakeep instance URL")
	fs.StringVar(&c.token, "token", "", "Karakeep API token")
	fs.StringVar(&c.config, "config", "", "config file path")
}

type settings struct {
	URL    string   `json:"url"`
	Token  string   `json:"token"`
	Remove []string `json:"remove,omitempty"`
	Keep   []string `json:"keep,omitempty"`
}

// resolve applies the documented precedence: flag, then environment, then the
// config file. URL and token are resolved independently so a token in the
// environment can be combined with a URL from the config file.
func (c connFlags) resolve() (settings, error) {
	s := settings{URL: c.url, Token: c.token}
	if s.URL == "" {
		s.URL = os.Getenv("KARAKEEP_URL")
	}
	if s.Token == "" {
		s.Token = os.Getenv("KARAKEEP_TOKEN")
	}

	path := c.config
	if path == "" {
		path = defaultConfigPath()
	}
	if s.URL == "" || s.Token == "" {
		if cfg, err := readConfig(path); err == nil {
			if s.URL == "" {
				s.URL = cfg.URL
			}
			if s.Token == "" {
				s.Token = cfg.Token
			}
		}
	}
	if s.URL == "" || s.Token == "" {
		return s, fmt.Errorf("missing URL or token: pass --url/--token, set KARAKEEP_URL/KARAKEEP_TOKEN, or write %s", path)
	}
	return s, nil
}

// resolveStateDir picks where journals go: explicit flag, then environment, then
// the platform default. Docker users need the first two so the journal can live
// on a mounted volume instead of the container's throwaway filesystem.
func resolveStateDir(flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if env := os.Getenv("KARAKEEP_SCRUB_STATE"); env != "" {
		return env, nil
	}
	return journal.Dir()
}

// overrides merges the config file's remove/keep lists with flag values, so a
// durable preference and a one-off experiment can be combined.
func (c connFlags) overrides(removeFlag, keepFlag string) (remove, keep []string) {
	if cfg, err := readConfig(configPath(c.config)); err == nil {
		remove = append(remove, cfg.Remove...)
		keep = append(keep, cfg.Keep...)
	}
	remove = append(remove, splitList(removeFlag)...)
	keep = append(keep, splitList(keepFlag)...)
	return remove, keep
}

// configPath resolves the config file location once, so callers do not each
// duplicate the default.
func configPath(explicit string) string {
	if explicit != "" {
		return explicit
	}
	return defaultConfigPath()
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// splitScoped reads a "host:name" entry. A bare name applies everywhere.
func splitScoped(entry string) (host, name string, scoped bool) {
	if i := strings.Index(entry, ":"); i > 0 {
		return entry[:i], entry[i+1:], true
	}
	return "", entry, false
}

// applyOverrides turns user-supplied remove/keep entries into rules. Keep wins
// over every other rule at Apply time, including a ClearURLS provider.
func applyOverrides(rules *clean.Rules, remove, keep []string) {
	for _, entry := range keep {
		if host, name, scoped := splitScoped(entry); scoped {
			rules.AddKeepHost(host, name)
		} else {
			rules.AddKeep(name)
		}
	}
	for _, entry := range remove {
		if host, name, scoped := splitScoped(entry); scoped {
			rules.AddHostParams(host, name)
		} else {
			rules.AddParam(name)
		}
	}
}

func defaultConfigPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "karakeep-scrub", "config.json")
}

func readConfig(path string) (settings, error) {
	var s settings
	if path == "" {
		return s, errors.New("no config path")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(data, &s)
	return s, err
}

func newClient(s settings) (*karakeep.Client, error) {
	return karakeep.New(s.URL, s.Token)
}

// loadRules builds the ruleset: built-ins first, then optionally a ClearURLS
// rules document layered on top.
// clearURLSRulesURL is the community ruleset, cached when fetched through the
// "clearurls" alias. A variable so tests can point it at a local server.
var clearURLSRulesURL = "https://raw.githubusercontent.com/ClearURLs/Rules/master/data.min.json"

// rulesOptions says which rules to load and where a fetched ruleset is cached.
type rulesOptions struct {
	source   string   // a path, an https URL, or "clearurls" for the upstream ruleset
	builtin  bool     // include the built-in rules
	stateDir string   // cache location for the "clearurls" alias
	refresh  bool     // ignore a fresh cache and re-fetch
	remove   []string // user-supplied parameters to remove ("name" or "host:name")
	keep     []string // user-supplied parameters to protect
}

func loadRules(opt rulesOptions, errOut io.Writer) (*clean.Rules, error) {
	var rules *clean.Rules
	if opt.builtin {
		rules = clean.Default()
	} else {
		rules = clean.Empty()
	}
	applyOverrides(rules, opt.remove, opt.keep)
	if opt.source == "" {
		return rules, nil
	}
	data, err := resolveRulesBytes(opt.source, opt.stateDir, opt.refresh, errOut)
	if err != nil {
		return nil, fmt.Errorf("read rules: %w", err)
	}
	providers, skipped, err := clean.LoadClearURLS(data)
	if err != nil {
		return nil, err
	}
	if len(skipped) > 0 {
		fmt.Fprintf(errOut, "warning: skipped %d unusable rules: %s\n",
			len(skipped), strings.Join(skipped, ", "))
	}
	rules.AddProviders(providers...)
	return rules, nil
}

// resolveRulesBytes fetches or reads a rules document. The "clearurls" alias is
// the only source that touches the network implicitly, so it is cached in the
// state directory and reused when fresh, which keeps repeat runs offline.
func resolveRulesBytes(source, stateDir string, refresh bool, errOut io.Writer) ([]byte, error) {
	if source != "clearurls" {
		return readRulesSource(source)
	}
	dir, err := resolveStateDir(stateDir)
	if err != nil {
		return nil, err
	}
	cachePath := filepath.Join(dir, "cache", "clearurls-data.min.json")

	if !refresh {
		if data, err := readIfFresh(cachePath, clearURLSCacheTTL); err == nil {
			return data, nil
		}
	}
	data, err := readRulesSource(clearURLSRulesURL)
	if err != nil {
		if cached, cacheErr := os.ReadFile(cachePath); cacheErr == nil {
			fmt.Fprintf(errOut, "warning: could not refresh the ClearURLS rules (%v); using the cached copy\n", err)
			return cached, nil
		}
		return nil, err
	}
	if err := writeCache(cachePath, data); err != nil {
		fmt.Fprintf(errOut, "warning: could not cache the ClearURLS rules: %v\n", err)
	}
	return data, nil
}

// clearURLSCacheTTL keeps the community ruleset current without fetching on
// every run.
const clearURLSCacheTTL = 7 * 24 * time.Hour

func readIfFresh(path string, ttl time.Duration) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if time.Since(info.ModTime()) > ttl {
		return nil, fmt.Errorf("%s is stale", path)
	}
	return os.ReadFile(path)
}

func writeCache(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readRulesSource(src string) ([]byte, error) {
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		client := &http.Client{Timeout: 60 * time.Second}
		resp, err := client.Get(src)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, src)
		}
		return io.ReadAll(resp.Body)
	}
	return os.ReadFile(src)
}

// candidate is a bookmark whose URL has known tracking parameters.
type candidate struct {
	Bookmark karakeep.Bookmark
	Cleaned  string
	Removed  []string
}

func host(u string) string {
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	}
	if i := strings.IndexAny(u, "/?#"); i >= 0 {
		u = u[:i]
	}
	return u
}

// findCandidates applies the rules to every link bookmark.
func findCandidates(bookmarks []karakeep.Bookmark, rules *clean.Rules) ([]candidate, int) {
	var (
		out     []candidate
		skipped int
	)
	for _, b := range bookmarks {
		if !b.IsLink() {
			continue
		}
		cleanedURL, removed, err := rules.Apply(b.Content.URL)
		if err != nil {
			skipped++
			continue
		}
		if len(removed) == 0 {
			continue
		}
		out = append(out, candidate{Bookmark: b, Cleaned: cleanedURL, Removed: removed})
	}
	return out, skipped
}

func printCandidates(w io.Writer, cands []candidate) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "\t#\tHOST\tREMOVES")
	for i, c := range cands {
		fmt.Fprintf(tw, "\t%d\t%s\t%s\n", i+1, host(c.Bookmark.Content.URL), strings.Join(c.Removed, ", "))
		fmt.Fprintf(tw, "\t\t  was: %s\n", c.Bookmark.Content.URL)
		fmt.Fprintf(tw, "\t\t  now: %s\n", c.Cleaned)
	}
	tw.Flush()
}

type jsonCandidate struct {
	ID      string   `json:"id"`
	Host    string   `json:"host"`
	OldURL  string   `json:"old_url"`
	NewURL  string   `json:"new_url"`
	Removed []string `json:"removed"`
}

func toJSON(cands []candidate) []jsonCandidate {
	out := make([]jsonCandidate, 0, len(cands))
	for _, c := range cands {
		out = append(out, jsonCandidate{
			ID:      c.Bookmark.ID,
			Host:    host(c.Bookmark.Content.URL),
			OldURL:  c.Bookmark.Content.URL,
			NewURL:  c.Cleaned,
			Removed: c.Removed,
		})
	}
	return out
}

// discover lists the library and returns the bookmarks that need cleaning.
func discover(ctx context.Context, client *karakeep.Client, rules *clean.Rules, errOut io.Writer) ([]candidate, error) {
	bookmarks, err := client.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	cands, skipped := findCandidates(bookmarks, rules)
	if skipped > 0 {
		fmt.Fprintf(errOut, "warning: skipped %d bookmark(s) with unparseable URLs\n", skipped)
	}
	return cands, nil
}

// scanFile audits a saved Karakeep API response offline. The file may be the
// paged list response ({"bookmarks": [...]}) or a bare JSON array of bookmarks.
func scanFile(path string, rules *clean.Rules, errOut io.Writer) ([]candidate, error) {
	bookmarks, err := readBookmarksFile(path, errOut)
	if err != nil {
		return nil, err
	}
	cands, skipped := findCandidates(bookmarks, rules)
	if skipped > 0 {
		fmt.Fprintf(errOut, "warning: skipped %d bookmark(s) with unparseable URLs\n", skipped)
	}
	return cands, nil
}

// readBookmarksFile loads a saved Karakeep API response: either the paged list
// response ({"bookmarks": [...]}) or a bare array of bookmarks.
func readBookmarksFile(path string, errOut io.Writer) ([]karakeep.Bookmark, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var paged struct {
		Bookmarks []karakeep.Bookmark `json:"bookmarks"`
	}
	if err := json.Unmarshal(data, &paged); err == nil && paged.Bookmarks != nil {
		return paged.Bookmarks, nil
	}
	var bookmarks []karakeep.Bookmark
	if err := json.Unmarshal(data, &bookmarks); err != nil {
		return nil, fmt.Errorf("parse %s: expected a list of bookmarks: %w", path, err)
	}
	return bookmarks, nil
}

func runScan(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		conn       connFlags
		rules      string
		asJSON     bool
		noBuiltin  bool
		refresh    bool
		removeFlag string
		keepFlag   string
		fromJSON   string
		stateDir   string
	)
	addConnFlags(fs, &conn)
	fs.StringVar(&rules, "rules", "", "ClearURLS rules file, URL, or \"clearurls\"")
	fs.StringVar(&stateDir, "state-dir", "", "directory for the journal and rules cache")
	fs.BoolVar(&asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&noBuiltin, "no-builtin", false, "use only the rules file, not the built-in rules")
	fs.BoolVar(&refresh, "refresh-rules", false, "re-fetch the ClearURLS rules instead of using the cache")
	fs.StringVar(&removeFlag, "remove", "", "extra parameters to remove, comma separated; host:name scopes to a host")
	fs.StringVar(&keepFlag, "keep", "", "parameters to leave alone, comma separated; host:name scopes to a host")
	fs.StringVar(&fromJSON, "from-json", "", "read bookmarks from a saved API response instead of the instance")
	if stop, err := parse(fs, args); stop {
		return err
	}
	return doScan(scanOptions{
		conn:       conn,
		rules:      rules,
		asJSON:     asJSON,
		fromJSON:   fromJSON,
		builtin:    !noBuiltin,
		stateDir:   stateDir,
		refresh:    refresh,
		removeFlag: removeFlag,
		keepFlag:   keepFlag,
	}, out, errOut)
}

// doScan is the read-only path, shared by `scan` and `clean --dry-run`.
// scanOptions is everything the read-only path needs.
type scanOptions struct {
	conn       connFlags
	rules      string
	asJSON     bool
	fromJSON   string
	builtin    bool
	stateDir   string
	refresh    bool
	removeFlag string
	keepFlag   string
}

func doScan(opt scanOptions, out, errOut io.Writer) error {
	ruleSet, err := loadRulesFor(opt, errOut)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	var cands []candidate
	if opt.fromJSON != "" {
		cands, err = scanFile(opt.fromJSON, ruleSet, errOut)
	} else {
		var s settings
		if s, err = opt.conn.resolve(); err != nil {
			return err
		}
		var client *karakeep.Client
		if client, err = newClient(s); err != nil {
			return err
		}
		cands, err = discover(ctx, client, ruleSet, errOut)
	}
	if err != nil {
		return err
	}

	if opt.asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"candidates": toJSON(cands), "count": len(cands)})
	}
	if len(cands) == 0 {
		fmt.Fprintln(out, "Nothing to clean: no bookmarks carry known tracking parameters.")
		return nil
	}
	printCandidates(out, cands)
	fmt.Fprintf(out, "\n%d bookmark(s) would change. Run 'karakeep-scrub clean' to apply.\n", len(cands))
	return nil
}

func runClean(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		conn                 connFlags
		rules                string
		stateDir             string
		noBuiltin            bool
		refresh              bool
		removeFlag           string
		keepFlag             string
		dryRun, yes, jsonOut bool
	)
	addConnFlags(fs, &conn)
	fs.StringVar(&rules, "rules", "", "ClearURLS rules file, URL, or \"clearurls\"")
	fs.StringVar(&stateDir, "state-dir", "", "directory for the journal and rules cache")
	fs.BoolVar(&noBuiltin, "no-builtin", false, "use only the rules file, not the built-in rules")
	fs.BoolVar(&refresh, "refresh-rules", false, "re-fetch the ClearURLS rules instead of using the cache")
	fs.StringVar(&removeFlag, "remove", "", "extra parameters to remove, comma separated; host:name scopes to a host")
	fs.StringVar(&keepFlag, "keep", "", "parameters to leave alone, comma separated; host:name scopes to a host")
	fs.BoolVar(&dryRun, "dry-run", false, "show what would change, touch nothing")
	fs.BoolVar(&yes, "yes", false, "apply without prompting")
	fs.BoolVar(&yes, "y", false, "shorthand for --yes")
	fs.BoolVar(&jsonOut, "json", false, "machine-readable output")
	if stop, err := parse(fs, args); stop {
		return err
	}

	// --json is an output format, not a licence to write: without --yes this is
	// a plan, identical to scan --json. --dry-run always plans.
	if dryRun || (jsonOut && !yes) {
		return doScan(scanOptions{
			conn:       conn,
			rules:      rules,
			asJSON:     jsonOut,
			builtin:    !noBuiltin,
			stateDir:   stateDir,
			refresh:    refresh,
			removeFlag: removeFlag,
			keepFlag:   keepFlag,
		}, out, errOut)
	}

	s, err := conn.resolve()
	if err != nil {
		return err
	}
	client, err := newClient(s)
	if err != nil {
		return err
	}
	ruleSet, err := loadRulesFor(scanOptions{
		conn:       conn,
		rules:      rules,
		builtin:    !noBuiltin,
		stateDir:   stateDir,
		refresh:    refresh,
		removeFlag: removeFlag,
		keepFlag:   keepFlag,
	}, errOut)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	cands, err := discover(ctx, client, ruleSet, errOut)
	if err != nil {
		return err
	}
	if len(cands) == 0 {
		if jsonOut {
			return json.NewEncoder(out).Encode(map[string]any{"applied": 0, "failed": 0})
		}
		fmt.Fprintln(out, "Nothing to clean: no bookmarks carry known tracking parameters.")
		return nil
	}
	if !jsonOut {
		printCandidates(out, cands)
		fmt.Fprintln(out)
	}

	if !yes && !isTerminal(os.Stdin) {
		return errors.New("stdin is not a terminal: pass --yes to apply without prompting")
	}
	automatic := yes
	prompt := &prompter{in: bufio.NewReader(os.Stdin), out: errOut}
	run := journal.New(s.URL)

	var applied, failed, skipped int
	for i, c := range cands {
		if !automatic {
			answer, err := prompt.ask(fmt.Sprintf("[%d/%d] %s — clean? [y]es [n]o [a]ll [q]uit: ",
				i+1, len(cands), host(c.Bookmark.Content.URL)))
			if err != nil {
				return err
			}
			switch answer {
			case "n":
				skipped++
				continue
			case "q":
				fmt.Fprintf(out, "stopped at %d of %d\n", i, len(cands))
				goto apply
			case "a":
				automatic = true
			}
		}

		if err := client.PatchURL(ctx, c.Bookmark.ID, c.Cleaned); err != nil {
			failed++
			fmt.Fprintf(errOut, "FAILED %s: %v\n", c.Bookmark.Content.URL, err)
			continue
		}
		applied++
		run.Add(c.Bookmark.ID, c.Bookmark.Content.URL, c.Cleaned, c.Bookmark.DisplayTitle())
		if !jsonOut {
			fmt.Fprintf(out, "ok  %s\n", c.Cleaned)
		}
	}

apply:
	if jsonOut {
		return json.NewEncoder(out).Encode(map[string]any{
			"applied": applied, "failed": failed, "skipped": skipped,
		})
	}

	fmt.Fprintf(out, "\ncleaned %d, failed %d, skipped %d\n", applied, failed, skipped)
	if run.Len() > 0 {
		dir, err := resolveStateDir(stateDir)
		if err == nil {
			if path, err := run.Write(dir); err == nil {
				fmt.Fprintf(out, "journal: %s\n", path)
				fmt.Fprintf(out, "undo with: karakeep-scrub undo --journal %s\n", path)
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d bookmark(s) could not be updated", failed)
	}
	return nil
}

func runUndo(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("undo", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		conn                 connFlags
		journalPath          string
		stateDir             string
		dryRun, yes, jsonOut bool
	)
	addConnFlags(fs, &conn)
	fs.StringVar(&journalPath, "journal", "", "journal file (default: the most recent run)")
	fs.StringVar(&stateDir, "state-dir", "", "directory holding the undo journal")
	fs.BoolVar(&dryRun, "dry-run", false, "show what would be reverted")
	fs.BoolVar(&yes, "yes", false, "revert without prompting")
	fs.BoolVar(&yes, "y", false, "shorthand for --yes")
	fs.BoolVar(&jsonOut, "json", false, "machine-readable output")
	if stop, err := parse(fs, args); stop {
		return err
	}

	if journalPath == "" {
		dir, err := resolveStateDir(stateDir)
		if err != nil {
			return err
		}
		journalPath, err = journal.Latest(dir)
		if err != nil {
			return err
		}
	}
	run, err := journal.Load(journalPath)
	if err != nil {
		return err
	}
	if run.Len() == 0 {
		fmt.Fprintf(out, "%s has no entries; nothing to undo.\n", journalPath)
		return nil
	}

	// Same rule as clean: --json and --dry-run describe, they do not write.
	if dryRun || (jsonOut && !yes) {
		if jsonOut {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			plan := make([]map[string]string, 0, run.Len())
			for _, e := range run.Entries {
				plan = append(plan, map[string]string{"id": e.ID, "now": e.NewURL, "back": e.OldURL})
			}
			return enc.Encode(map[string]any{"journal": journalPath, "would_revert": plan, "count": run.Len()})
		}
		fmt.Fprintf(out, "Reverting %d change(s) from %s (%s)\n\n", run.Len(), journalPath, run.CreatedAt.Format(time.RFC3339))
		for i, e := range run.Entries {
			fmt.Fprintf(out, "%d. %s\n     now: %s\n   back: %s\n", i+1, host(e.NewURL), e.NewURL, e.OldURL)
		}
		fmt.Fprintf(out, "%d change(s) would be reverted.\n", run.Len())
		return nil
	}

	if !yes {
		if !isTerminal(os.Stdin) {
			return errors.New("stdin is not a terminal: pass --yes to revert without prompting")
		}
		fmt.Fprintf(out, "Reverting %d change(s) from %s (%s)\n\n", run.Len(), journalPath, run.CreatedAt.Format(time.RFC3339))
		for i, e := range run.Entries {
			fmt.Fprintf(out, "%d. %s\n     now: %s\n   back: %s\n", i+1, host(e.NewURL), e.NewURL, e.OldURL)
		}
		prompt := &prompter{in: bufio.NewReader(os.Stdin), out: errOut}
		answer, err := prompt.ask("revert all of these? [y]es [n]o: ")
		if err != nil {
			return err
		}
		if answer != "y" && answer != "a" {
			fmt.Fprintln(out, "cancelled; nothing changed.")
			return nil
		}
	}

	s, err := conn.resolve()
	if err != nil {
		return err
	}
	client, err := newClient(s)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	var applied, failed int
	for _, e := range run.Entries {
		if err := client.PatchURL(ctx, e.ID, e.OldURL); err != nil {
			failed++
			fmt.Fprintf(errOut, "FAILED %s: %v\n", e.NewURL, err)
			continue
		}
		applied++
		if !jsonOut {
			fmt.Fprintf(out, "restored %s\n", e.OldURL)
		}
	}
	if jsonOut {
		return json.NewEncoder(out).Encode(map[string]any{"reverted": applied, "failed": failed})
	}
	fmt.Fprintf(out, "\nreverted %d, failed %d\n", applied, failed)
	if failed > 0 {
		return fmt.Errorf("%d bookmark(s) could not be reverted", failed)
	}
	return nil
}

type prompter struct {
	in  *bufio.Reader
	out io.Writer
}

// ask reads one answer and normalises it to y/n/a/q. Anything unrecognised is
// treated as "no", which is the safe default.
func (p *prompter) ask(question string) (string, error) {
	fmt.Fprint(p.out, question)
	line, err := p.in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return "y", nil
	case "a", "all":
		return "a", nil
	case "q", "quit":
		return "q", nil
	default:
		return "n", nil
	}
}
