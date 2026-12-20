package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/RayBB/karakeep-scrub/internal/journal"
)

// fakeKarakeep serves a tiny library and records PATCH calls.
type fakeKarakeep struct {
	mu      sync.Mutex
	urls    map[string]string // bookmark id -> current url
	order   []string
	patches int
}

func newFake(bookmarks map[string]string, order []string) *fakeKarakeep {
	return &fakeKarakeep{urls: bookmarks, order: order}
}

func (f *fakeKarakeep) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/bookmarks":
		type content struct {
			Type string `json:"type"`
			URL  string `json:"url"`
		}
		type bm struct {
			ID      string  `json:"id"`
			Content content `json:"content"`
		}
		out := struct {
			Bookmarks []bm `json:"bookmarks"`
		}{}
		for _, id := range f.order {
			out.Bookmarks = append(out.Bookmarks, bm{ID: id, Content: content{Type: "link", URL: f.urls[id]}})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)

	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v1/bookmarks/"):
		var body map[string]string
		json.NewDecoder(r.Body).Decode(&body)
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/bookmarks/")
		if _, ok := f.urls[id]; !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		f.urls[id] = body["url"]
		f.patches++
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"`+id+`","content":{"type":"link","url":"`+body["url"]+`"}}`)

	default:
		http.NotFound(w, r)
	}
}

func startFake(t *testing.T) (*fakeKarakeep, string) {
	t.Helper()
	fake := newFake(
		map[string]string{
			"dirty": "https://supernuclear.substack.com/p/radish-is-sold?utm_source=email&post_id=1",
			"clean": "https://example.com/fine?id=7",
		},
		[]string{"dirty", "clean"},
	)
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return fake, srv.URL
}

func doRun(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err := run(args, &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestScanJSON(t *testing.T) {
	_, url := startFake(t)
	out, _, err := doRun(t, "scan", "--url", url, "--token", "tok", "--json")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}

	var got struct {
		Count      int `json:"count"`
		Candidates []struct {
			ID      string   `json:"id"`
			OldURL  string   `json:"old_url"`
			NewURL  string   `json:"new_url"`
			Removed []string `json:"removed"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("bad json: %v\n%s", err, out)
	}
	if got.Count != 1 || len(got.Candidates) != 1 {
		t.Fatalf("count = %d, candidates = %d", got.Count, len(got.Candidates))
	}
	c := got.Candidates[0]
	if c.ID != "dirty" {
		t.Errorf("id = %q", c.ID)
	}
	if want := "https://supernuclear.substack.com/p/radish-is-sold"; c.NewURL != want {
		t.Errorf("new_url = %q, want %q", c.NewURL, want)
	}
	if len(c.Removed) != 2 {
		t.Errorf("removed = %v", c.Removed)
	}
}

func TestCleanThenUndo(t *testing.T) {
	fake, url := startFake(t)
	stateDir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", stateDir)

	out, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes")
	if err != nil {
		t.Fatalf("clean error = %v\n%s", err, out)
	}
	if fake.patches != 1 {
		t.Fatalf("patches = %d, want 1", fake.patches)
	}
	if want := "https://supernuclear.substack.com/p/radish-is-sold"; fake.urls["dirty"] != want {
		t.Errorf("url after clean = %q, want %q", fake.urls["dirty"], want)
	}
	if !strings.Contains(out, "cleaned 1") {
		t.Errorf("summary missing: %s", out)
	}

	path, err := journal.Latest(filepath.Join(stateDir, "karakeep-scrub"))
	if err != nil {
		t.Fatalf("no journal written: %v", err)
	}
	jr, err := journal.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if jr.Len() != 1 || jr.Entries[0].ID != "dirty" {
		t.Fatalf("journal = %+v", jr.Entries)
	}

	// Undo restores the original URL.
	out, _, err = doRun(t, "undo", "--journal", path, "--url", url, "--token", "tok", "--yes")
	if err != nil {
		t.Fatalf("undo error = %v\n%s", err, out)
	}
	if want := "https://supernuclear.substack.com/p/radish-is-sold?utm_source=email&post_id=1"; fake.urls["dirty"] != want {
		t.Errorf("url after undo = %q, want %q", fake.urls["dirty"], want)
	}
}

func TestCleanIsIdempotent(t *testing.T) {
	_, url := startFake(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if _, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes"); err != nil {
		t.Fatalf("first clean error = %v", err)
	}
	out, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes")
	if err != nil {
		t.Fatalf("second clean error = %v", err)
	}
	if !strings.Contains(out, "Nothing to clean") {
		t.Errorf("second run should be a no-op, got: %s", out)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	fake, url := startFake(t)
	out, _, err := doRun(t, "clean", "--dry-run", "--url", url, "--token", "tok")
	if err != nil {
		t.Fatalf("dry run error = %v", err)
	}
	if fake.patches != 0 {
		t.Errorf("dry run patched %d bookmarks", fake.patches)
	}
	if !strings.Contains(out, "would change") {
		t.Errorf("dry run output: %s", out)
	}
}

func TestRulesFromFile(t *testing.T) {
	_, url := startFake(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	doc := `{"Example": {"urlPattern": "example\\.com", "rawRules": ["[?&]id=7"]}}`
	if err := os.WriteFile(rulesPath, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := doRun(t, "scan", "--url", url, "--token", "tok", "--rules", rulesPath, "--json")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}
	var got struct {
		Candidates []struct {
			ID     string `json:"id"`
			NewURL string `json:"new_url"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	// The provider's rawRule removes ?id=7 from the clean bookmark, so it now
	// shows up as a candidate too.
	found := false
	for _, c := range got.Candidates {
		if c.ID == "clean" {
			found = true
			if want := "https://example.com/fine"; c.NewURL != want {
				t.Errorf("new_url = %q, want %q", c.NewURL, want)
			}
		}
	}
	if !found {
		t.Errorf("provider rule did not match: %s", out)
	}
}

func TestUnknownCommand(t *testing.T) {
	if _, _, err := doRun(t, "frobnicate"); err == nil {
		t.Fatal("expected an error for an unknown command")
	}
}

func TestMissingCredentials(t *testing.T) {
	t.Setenv("KARAKEEP_URL", "")
	t.Setenv("KARAKEEP_TOKEN", "")
	t.Setenv("HOME", t.TempDir()) // no config file here
	_, _, err := doRun(t, "scan", "--url", "https://k.test")
	if err == nil || !strings.Contains(err.Error(), "token") {
		t.Fatalf("err = %v, want a missing-token error", err)
	}
}

func TestCredentialsFromEnvironment(t *testing.T) {
	_, url := startFake(t)
	t.Setenv("KARAKEEP_URL", url)
	t.Setenv("KARAKEEP_TOKEN", "tok")
	out, _, err := doRun(t, "scan", "--json")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}
	if !strings.Contains(out, "supernuclear") {
		t.Errorf("unexpected output: %s", out)
	}
}

func TestStateDirFlagControlsJournal(t *testing.T) {
	fake, url := startFake(t)
	// The platform default points somewhere else, so finding the journal in our
	// own directory proves the flag is what decided the location.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stateDir := t.TempDir()

	if _, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes", "--state-dir", stateDir); err != nil {
		t.Fatalf("clean error = %v", err)
	}
	path, err := journal.Latest(stateDir)
	if err != nil {
		t.Fatalf("no journal in --state-dir: %v", err)
	}

	// And undo finds it there without being told the exact filename.
	out, _, err := doRun(t, "undo", "--url", url, "--token", "tok", "--yes", "--state-dir", stateDir)
	if err != nil {
		t.Fatalf("undo error = %v\n%s", err, out)
	}
	if want := "https://supernuclear.substack.com/p/radish-is-sold?utm_source=email&post_id=1"; fake.urls["dirty"] != want {
		t.Errorf("url after undo = %q, want %q", fake.urls["dirty"], want)
	}
	if _, err := journal.Load(path); err != nil {
		t.Errorf("journal unreadable: %v", err)
	}
}

func TestStateDirEnv(t *testing.T) {
	_, url := startFake(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	envDir := t.TempDir()
	t.Setenv("KARAKEEP_SCRUB_STATE", envDir)

	if _, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes"); err != nil {
		t.Fatalf("clean error = %v", err)
	}
	if _, err := journal.Latest(envDir); err != nil {
		t.Fatalf("KARAKEEP_SCRUB_STATE ignored: %v", err)
	}
}

func TestResolveStateDirPrecedence(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/xdg")
	t.Setenv("KARAKEEP_SCRUB_STATE", "/env")

	if got, _ := resolveStateDir("/explicit"); got != "/explicit" {
		t.Errorf("flag did not win: %q", got)
	}
	if got, _ := resolveStateDir(""); got != "/env" {
		t.Errorf("env did not beat the default: %q", got)
	}

	t.Setenv("KARAKEEP_SCRUB_STATE", "")
	if got, _ := resolveStateDir(""); got != filepath.Join("/xdg", "karakeep-scrub") {
		t.Errorf("default = %q", got)
	}
}

func TestNoBuiltinUsesOnlyTheRulesFile(t *testing.T) {
	_, url := startFake(t)
	rulesPath := filepath.Join(t.TempDir(), "rules.json")
	// A rules file that mentions nothing relevant to the fake's dirty URL.
	if err := os.WriteFile(rulesPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := doRun(t, "scan", "--url", url, "--token", "tok",
		"--rules", rulesPath, "--no-builtin", "--json")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}
	var got struct {
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Count != 0 {
		t.Errorf("--no-builtin still applied built-in rules: %d candidates", got.Count)
	}
}

// The "clearurls" alias is the only rules source that touches the network, so
// caching behaviour is worth pinning down: one fetch, then the cache, and a
// cached copy survives a failed refresh.
func TestClearURLAliasCachesAndFallsBack(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `{"providers":{"T":{"urlPattern":"t\\.test","rules":["tag"]}}}`)
	}))
	defer srv.Close()

	old := clearURLSRulesURL
	clearURLSRulesURL = srv.URL
	t.Cleanup(func() { clearURLSRulesURL = old })

	stateDir := t.TempDir()
	var log strings.Builder

	if _, err := resolveRulesBytes("clearurls", stateDir, false, &log); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	if _, err := resolveRulesBytes("clearurls", stateDir, false, &log); err != nil {
		t.Fatalf("second read: %v", err)
	}
	if calls != 1 {
		t.Errorf("expected one fetch then a cached read, got %d fetches", calls)
	}

	if _, err := resolveRulesBytes("clearurls", stateDir, true, &log); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if calls != 2 {
		t.Errorf("refresh should re-fetch, got %d fetches", calls)
	}

	// Now break upstream and ask for a refresh: the cached copy should win.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer broken.Close()
	clearURLSRulesURL = broken.URL

	log.Reset()
	if _, err := resolveRulesBytes("clearurls", stateDir, true, &log); err != nil {
		t.Fatalf("cached fallback failed: %v", err)
	}
	if !strings.Contains(log.String(), "using the cached copy") {
		t.Errorf("expected a warning about the cache, got %q", log.String())
	}
}

func TestClearURLAliasWithoutCacheIsAnError(t *testing.T) {
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer broken.Close()
	old := clearURLSRulesURL
	clearURLSRulesURL = broken.URL
	t.Cleanup(func() { clearURLSRulesURL = old })

	if _, err := resolveRulesBytes("clearurls", t.TempDir(), true, io.Discard); err == nil {
		t.Fatal("expected an error when there is no cache to fall back on")
	}
}

func TestRulesAliasEndToEnd(t *testing.T) {
	rules := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A rule that only this server's document could produce.
		fmt.Fprint(w, `{"providers":{"Site":{"urlPattern":"example\\.com","rules":["id"]}}}`)
	}))
	defer rules.Close()
	old := clearURLSRulesURL
	clearURLSRulesURL = rules.URL
	t.Cleanup(func() { clearURLSRulesURL = old })

	_, url := startFake(t)
	t.Setenv("KARAKEEP_SCRUB_STATE", t.TempDir())

	out, _, err := doRun(t, "scan", "--url", url, "--token", "tok",
		"--rules", "clearurls", "--no-builtin", "--json")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}
	var got struct {
		Candidates []struct {
			ID     string `json:"id"`
			NewURL string `json:"new_url"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Candidates) != 1 || got.Candidates[0].ID != "clean" {
		t.Fatalf("expected only the ?id=7 bookmark to match, got %+v", got.Candidates)
	}
	if want := "https://example.com/fine"; got.Candidates[0].NewURL != want {
		t.Errorf("new_url = %q, want %q", got.Candidates[0].NewURL, want)
	}
}

func paramsJSON(t *testing.T, args ...string) []struct {
	Param   string   `json:"param"`
	Count   int      `json:"count"`
	Verdict string   `json:"verdict"`
	Hosts   []string `json:"hosts"`
} {
	t.Helper()
	out, _, err := doRun(t, args...)
	if err != nil {
		t.Fatalf("run error = %v", err)
	}
	var got struct {
		Parameters []struct {
			Param   string   `json:"param"`
			Count   int      `json:"count"`
			Verdict string   `json:"verdict"`
			Hosts   []string `json:"hosts"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("bad json: %v\n%s", err, out)
	}
	return got.Parameters
}

func TestParamsListsEverythingWithVerdicts(t *testing.T) {
	_, url := startFake(t)
	rows := paramsJSON(t, "params", "--url", url, "--token", "tok", "--json")

	byName := map[string]string{}
	for _, r := range rows {
		byName[r.Param] = r.Verdict
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 parameters, got %d: %+v", len(rows), rows)
	}
	if byName["utm_source"] != "built-in" {
		t.Errorf("utm_source verdict = %q", byName["utm_source"])
	}
	if byName["post_id"] != "built-in (host rule)" {
		t.Errorf("post_id verdict = %q", byName["post_id"])
	}
	if byName["id"] != "kept" {
		t.Errorf("id verdict = %q, want kept", byName["id"])
	}
}

func TestParamsReflectsKeepFlag(t *testing.T) {
	_, url := startFake(t)
	rows := paramsJSON(t, "params", "--url", url, "--token", "tok", "--json", "--keep", "utm_source")
	for _, r := range rows {
		if r.Param == "utm_source" && r.Verdict != "kept" {
			t.Errorf("utm_source verdict = %q after --keep, want kept", r.Verdict)
		}
	}
}

func TestKeepStopsCleaning(t *testing.T) {
	fake, url := startFake(t)
	out, _, err := doRun(t, "scan", "--url", url, "--token", "tok", "--json",
		"--keep", "utm_source,post_id")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}
	var got struct {
		Count int `json:"count"`
	}
	json.Unmarshal([]byte(out), &got)
	if got.Count != 0 {
		t.Errorf("--keep did not protect the bookmark: %d candidates", got.Count)
	}
	if fake.patches != 0 {
		t.Errorf("scan must not patch, patches = %d", fake.patches)
	}
}

func TestAlsoRemoveAddsParameters(t *testing.T) {
	_, url := startFake(t)
	out, _, err := doRun(t, "scan", "--url", url, "--token", "tok", "--json", "--remove", "id")
	if err != nil {
		t.Fatalf("scan error = %v", err)
	}
	var got struct {
		Candidates []struct {
			ID     string `json:"id"`
			NewURL string `json:"new_url"`
		} `json:"candidates"`
	}
	json.Unmarshal([]byte(out), &got)
	found := false
	for _, c := range got.Candidates {
		if c.ID == "clean" {
			found = true
			if want := "https://example.com/fine"; c.NewURL != want {
				t.Errorf("new_url = %q, want %q", c.NewURL, want)
			}
		}
	}
	if !found {
		t.Errorf("--remove id did not flag the clean bookmark: %s", out)
	}
}

func TestConfigOverrides(t *testing.T) {
	_, url := startFake(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"keep": ["utm_source", "post_id"], "remove": ["id"]}`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := paramsJSON(t, "params", "--config", cfgPath, "--url", url, "--token", "tok", "--json")

	byName := map[string]string{}
	for _, r := range rows {
		byName[r.Param] = r.Verdict
	}
	if byName["utm_source"] != "kept" || byName["post_id"] != "kept" {
		t.Errorf("config keep not applied: %v", byName)
	}
	if byName["id"] != "built-in" {
		t.Errorf("config remove not applied: id verdict = %q", byName["id"])
	}
}

// Writes require --yes. --json is an output format, so on its own it must plan
// and not touch anything, and a run with no terminal must refuse rather than
// guess an answer.
func TestCleanJSONWithoutYesOnlyPlans(t *testing.T) {
	fake, url := startFake(t)
	out, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--json")
	if err != nil {
		t.Fatalf("clean --json error = %v", err)
	}
	if fake.patches != 0 {
		t.Errorf("clean --json wrote %d changes without --yes", fake.patches)
	}
	if !strings.Contains(out, "candidates") {
		t.Errorf("expected a plan, got: %s", out)
	}
}

func TestCleanJSONWithYesWrites(t *testing.T) {
	fake, url := startFake(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	out, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes", "--json")
	if err != nil {
		t.Fatalf("clean --yes --json error = %v", err)
	}
	if fake.patches != 1 {
		t.Fatalf("patches = %d, want 1", fake.patches)
	}
	if !strings.Contains(out, "applied") {
		t.Errorf("expected an applied summary, got: %s", out)
	}
}

func TestCleanRefusesWithoutTerminal(t *testing.T) {
	fake, url := startFake(t)
	_, _, err := doRun(t, "clean", "--url", url, "--token", "tok")
	if err == nil {
		t.Fatal("clean should refuse to prompt when stdin is not a terminal")
	}
	if !strings.Contains(err.Error(), "--yes") {
		t.Errorf("error should point at --yes, got: %v", err)
	}
	if fake.patches != 0 {
		t.Errorf("patches = %d, want 0", fake.patches)
	}
}

func TestUndoJSONWithoutYesOnlyPlans(t *testing.T) {
	fake, url := startFake(t)
	stateDir := t.TempDir()
	if _, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes", "--state-dir", stateDir); err != nil {
		t.Fatalf("clean error = %v", err)
	}
	patched := fake.patches

	out, _, err := doRun(t, "undo", "--url", url, "--token", "tok", "--json", "--state-dir", stateDir)
	if err != nil {
		t.Fatalf("undo --json error = %v", err)
	}
	if fake.patches != patched {
		t.Errorf("undo --json reverted without --yes (%d -> %d patches)", patched, fake.patches)
	}
	if !strings.Contains(out, "would_revert") {
		t.Errorf("expected a plan, got: %s", out)
	}
}

func TestUndoRefusesWithoutTerminal(t *testing.T) {
	_, url := startFake(t)
	stateDir := t.TempDir()
	if _, _, err := doRun(t, "clean", "--url", url, "--token", "tok", "--yes", "--state-dir", stateDir); err != nil {
		t.Fatalf("clean error = %v", err)
	}
	if _, _, err := doRun(t, "undo", "--url", url, "--token", "tok", "--state-dir", stateDir); err == nil {
		t.Fatal("undo should refuse to prompt when stdin is not a terminal")
	}
}
