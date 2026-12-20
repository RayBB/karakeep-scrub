package journal

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	j := New("https://k.test")
	j.Add("a", "https://x.test/?utm_source=1", "https://x.test/", "Title A")
	j.Add("b", "https://y.test/?fbclid=2", "https://y.test/", "")

	path, err := j.Write(dir)
	if err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("journal written to %s, want inside %s", path, dir)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("permissions = %o, want 600", perm)
	}

	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got.Len() != 2 || got.BaseURL != "https://k.test" {
		t.Fatalf("loaded %d entries, base %q", got.Len(), got.BaseURL)
	}
	if got.Entries[0].OldURL != "https://x.test/?utm_source=1" || got.Entries[1].ID != "b" {
		t.Errorf("unexpected entries: %+v", got.Entries)
	}
}

func TestWriteCreatesDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "state")
	if _, err := New("x").Write(dir); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("state dir not created: %v", err)
	}
}

func TestLatest(t *testing.T) {
	dir := t.TempDir()
	old := New("https://k.test")
	old.CreatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	old.Add("a", "1", "2", "")
	if _, err := old.Write(dir); err != nil {
		t.Fatal(err)
	}

	newer := New("https://k.test")
	newer.CreatedAt = time.Date(2026, 12, 19, 3, 4, 5, 0, time.UTC)
	newer.Add("b", "3", "4", "")
	want, err := newer.Write(dir)
	if err != nil {
		t.Fatal(err)
	}

	got, err := Latest(dir)
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if got != want {
		t.Errorf("Latest() = %q, want %q", got, want)
	}

	if _, err := Latest(t.TempDir()); err == nil {
		t.Error("Latest() on an empty dir should fail")
	}
}

func TestDirHonoursXDG(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/tmp/xdg-state-test")
	got, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("/tmp/xdg-state-test", "karakeep-scrub"); got != want {
		t.Errorf("Dir() = %q, want %q", got, want)
	}
}
