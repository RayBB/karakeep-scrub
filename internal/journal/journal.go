// Package journal records what a cleaning run changed, so it can be undone.
package journal

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Entry is one URL rewrite.
type Entry struct {
	ID        string    `json:"id"`
	OldURL    string    `json:"old_url"`
	NewURL    string    `json:"new_url"`
	Title     string    `json:"title,omitempty"`
	AppliedAt time.Time `json:"applied_at"`
}

// Journal is a single run's worth of rewrites.
type Journal struct {
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	BaseURL   string    `json:"base_url"`
	Entries   []Entry   `json:"entries"`
}

// New starts an empty journal for one instance.
func New(baseURL string) *Journal {
	return &Journal{Version: 1, CreatedAt: time.Now().UTC(), BaseURL: baseURL}
}

// Add records a rewrite.
func (j *Journal) Add(id, oldURL, newURL, title string) {
	j.Entries = append(j.Entries, Entry{
		ID:        id,
		OldURL:    oldURL,
		NewURL:    newURL,
		Title:     title,
		AppliedAt: time.Now().UTC(),
	})
}

// Len reports how many rewrites were recorded.
func (j *Journal) Len() int { return len(j.Entries) }

// Write saves the journal in dir and returns the file path.
func (j *Journal) Write(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("journal: create %s: %w", dir, err)
	}
	name := j.CreatedAt.UTC().Format("20060102T150405Z") + "-clean.json"
	path := filepath.Join(dir, name)
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return "", fmt.Errorf("journal: encode: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("journal: write %s: %w", path, err)
	}
	return path, nil
}

// Load reads a journal file.
func Load(path string) (*Journal, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("journal: read %s: %w", path, err)
	}
	var j Journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("journal: parse %s: %w", path, err)
	}
	return &j, nil
}

// Dir returns the directory journals are written to: $XDG_STATE_HOME, or
// ~/.local/state, plus "karakeep-scrub".
func Dir() (string, error) {
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return filepath.Join(base, "karakeep-scrub"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("journal: locate home directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", "karakeep-scrub"), nil
}

// Latest returns the most recent journal path in dir.
func Latest(dir string) (string, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*-clean.json"))
	if err != nil || len(matches) == 0 {
		return "", fmt.Errorf("journal: no cleaning runs found in %s", dir)
	}
	sort.Strings(matches) // names start with a UTC timestamp, so lexical order is chronological
	return matches[len(matches)-1], nil
}
