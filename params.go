package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/RayBB/karakeep-scrub/internal/clean"
	"github.com/RayBB/karakeep-scrub/internal/karakeep"
)

// paramStat aggregates one parameter name across the library.
type paramStat struct {
	Name    string
	Count   int
	Hosts   map[string]bool
	Reasons map[string]bool
}

// runParams prints every query parameter found in the library, with how often it
// appears and whether the current rules would remove it. This is the "look
// before you leap" view: decide what you want gone before cleaning anything.
func runParams(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("params", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var (
		conn               connFlags
		rules              string
		alsoRemove, keep   string
		stateDir, fromJSON string
		noBuiltin, refresh bool
		asJSON             bool
	)
	addConnFlags(fs, &conn)
	fs.StringVar(&rules, "rules", "", `ClearURLS rules file, URL, or "clearurls"`)
	fs.StringVar(&alsoRemove, "also-remove", "", "extra parameters to remove, comma separated; host:name scopes to a host")
	fs.StringVar(&keep, "keep", "", "parameters to leave alone, comma separated; host:name scopes to a host")
	fs.StringVar(&stateDir, "state-dir", "", "directory for the rules cache")
	fs.StringVar(&fromJSON, "from-json", "", "read bookmarks from a saved API response")
	fs.BoolVar(&noBuiltin, "no-builtin", false, "use only the rules file, not the built-in rules")
	fs.BoolVar(&refresh, "refresh-rules", false, "re-fetch the ClearURLS rules instead of using the cache")
	fs.BoolVar(&asJSON, "json", false, "machine-readable output")
	if stop, err := parse(fs, args); stop {
		return err
	}

	opt := scanOptions{
		conn:       conn,
		rules:      rules,
		fromJSON:   fromJSON,
		builtin:    !noBuiltin,
		stateDir:   stateDir,
		refresh:    refresh,
		alsoRemove: alsoRemove,
		keepFlag:   keep,
	}
	ruleSet, err := loadRulesFor(opt, errOut)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	bookmarks, err := loadBookmarks(ctx, opt, errOut)
	if err != nil {
		return err
	}

	stats := map[string]*paramStat{}
	for _, b := range bookmarks {
		if !b.IsLink() {
			continue
		}
		u, err := url.Parse(b.Content.URL)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		for name := range u.Query() {
			st, ok := stats[name]
			if !ok {
				st = &paramStat{Name: name, Hosts: map[string]bool{}, Reasons: map[string]bool{}}
				stats[name] = st
			}
			st.Count++
			st.Hosts[host] = true
			if reason := ruleSet.Reason(b.Content.URL, name); reason != "" {
				st.Reasons[reason] = true
			}
		}
	}

	list := make([]*paramStat, 0, len(stats))
	for _, st := range stats {
		list = append(list, st)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Count != list[j].Count {
			return list[i].Count > list[j].Count
		}
		return list[i].Name < list[j].Name
	})

	if asJSON {
		type row struct {
			Param   string   `json:"param"`
			Count   int      `json:"count"`
			Hosts   []string `json:"hosts"`
			Verdict string   `json:"verdict"`
		}
		rows := make([]row, 0, len(list))
		for _, st := range list {
			rows = append(rows, row{
				Param:   st.Name,
				Count:   st.Count,
				Hosts:   sortedKeys(st.Hosts),
				Verdict: verdictOf(st),
			})
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{"parameters": rows, "count": len(rows)})
	}

	if len(list) == 0 {
		fmt.Fprintln(out, "No link bookmarks with query parameters found.")
		return nil
	}

	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PARAM\tBOOKMARKS\tHOSTS\tVERDICT")
	for _, st := range list {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", st.Name, st.Count, hostSummary(st.Hosts), verdictOf(st))
	}
	tw.Flush()

	fmt.Fprintf(out, "\n%d distinct parameters across %d link bookmarks.\n", len(list), countLinks(bookmarks))
	fmt.Fprintln(out, "Leave a parameter alone with --keep NAME or \"keep\": [\"NAME\"] in the config file.")
	return nil
}

func verdictOf(st *paramStat) string {
	if len(st.Reasons) == 0 {
		return "kept"
	}
	return strings.Join(sortedKeys(st.Reasons), ", ")
}

func hostSummary(hosts map[string]bool) string {
	keys := sortedKeys(hosts)
	const max = 3
	if len(keys) <= max {
		return strings.Join(keys, ", ")
	}
	return fmt.Sprintf("%s +%d more", strings.Join(keys[:max], ", "), len(keys)-max)
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func countLinks(bookmarks []karakeep.Bookmark) int {
	n := 0
	for _, b := range bookmarks {
		if b.IsLink() {
			n++
		}
	}
	return n
}

// loadBookmarks returns the library, from the instance or from a saved export.
func loadBookmarks(ctx context.Context, opt scanOptions, errOut io.Writer) ([]karakeep.Bookmark, error) {
	if opt.fromJSON != "" {
		return readBookmarksFile(opt.fromJSON, errOut)
	}
	s, err := opt.conn.resolve()
	if err != nil {
		return nil, err
	}
	client, err := newClient(s)
	if err != nil {
		return nil, err
	}
	return client.ListAll(ctx)
}

// loadRulesFor builds the ruleset for a command, folding in the config file's
// remove/keep lists and the command-line equivalents.
func loadRulesFor(opt scanOptions, errOut io.Writer) (*clean.Rules, error) {
	remove, keep := opt.conn.overrides(opt.alsoRemove, opt.keepFlag)
	return loadRules(rulesOptions{
		source:   opt.rules,
		builtin:  opt.builtin,
		stateDir: opt.stateDir,
		refresh:  opt.refresh,
		remove:   remove,
		keep:     keep,
	}, errOut)
}
