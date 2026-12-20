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
  --json             machine-readable output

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
	URL   string `json:"url"`
	Token string `json:"token"`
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
func loadRules(source string, errOut io.Writer) (*clean.Rules, error) {
	rules := clean.Default()
	if source == "" {
		return rules, nil
	}
	data, err := readRulesSource(source)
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
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var bookmarks []karakeep.Bookmark
	var paged struct {
		Bookmarks []karakeep.Bookmark `json:"bookmarks"`
	}
	if err := json.Unmarshal(data, &paged); err == nil && paged.Bookmarks != nil {
		bookmarks = paged.Bookmarks
	} else if err := json.Unmarshal(data, &bookmarks); err != nil {
		return nil, fmt.Errorf("parse %s: expected a list of bookmarks: %w", path, err)
	}
	cands, skipped := findCandidates(bookmarks, rules)
	if skipped > 0 {
		fmt.Fprintf(errOut, "warning: skipped %d bookmark(s) with unparseable URLs\n", skipped)
	}
	return cands, nil
}

func runScan(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		conn     connFlags
		rules    string
		asJSON   bool
		fromJSON string
	)
	addConnFlags(fs, &conn)
	fs.StringVar(&rules, "rules", "", "ClearURLS rules file or URL")
	fs.BoolVar(&asJSON, "json", false, "machine-readable output")
	fs.StringVar(&fromJSON, "from-json", "", "read bookmarks from a saved API response instead of the instance")
	if stop, err := parse(fs, args); stop {
		return err
	}
	return doScan(conn, rules, asJSON, fromJSON, out, errOut)
}

// doScan is the read-only path, shared by `scan` and `clean --dry-run`.
func doScan(conn connFlags, rules string, asJSON bool, fromJSON string, out, errOut io.Writer) error {
	ruleSet, err := loadRules(rules, errOut)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	var cands []candidate
	if fromJSON != "" {
		cands, err = scanFile(fromJSON, ruleSet, errOut)
	} else {
		var s settings
		if s, err = conn.resolve(); err != nil {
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

	if asJSON {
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
		dryRun, yes, jsonOut bool
	)
	addConnFlags(fs, &conn)
	fs.StringVar(&rules, "rules", "", "ClearURLS rules file or URL")
	fs.StringVar(&stateDir, "state-dir", "", "directory for the undo journal")
	fs.BoolVar(&dryRun, "dry-run", false, "show what would change, touch nothing")
	fs.BoolVar(&yes, "yes", false, "apply without prompting")
	fs.BoolVar(&yes, "y", false, "shorthand for --yes")
	fs.BoolVar(&jsonOut, "json", false, "machine-readable output")
	if stop, err := parse(fs, args); stop {
		return err
	}

	if dryRun {
		return doScan(conn, rules, jsonOut, "", out, errOut)
	}

	s, err := conn.resolve()
	if err != nil {
		return err
	}
	client, err := newClient(s)
	if err != nil {
		return err
	}
	ruleSet, err := loadRules(rules, errOut)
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

	automatic := yes || jsonOut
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

	if !dryRun && !jsonOut {
		fmt.Fprintf(out, "Reverting %d change(s) from %s (%s)\n\n", run.Len(), journalPath, run.CreatedAt.Format(time.RFC3339))
		for i, e := range run.Entries {
			fmt.Fprintf(out, "%d. %s\n     now: %s\n   back: %s\n", i+1, host(e.NewURL), e.NewURL, e.OldURL)
		}
		if !yes {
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
	}
	if dryRun {
		fmt.Fprintf(out, "%d change(s) would be reverted.\n", run.Len())
		return nil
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
