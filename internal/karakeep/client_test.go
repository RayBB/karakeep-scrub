package karakeep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func testClient(t *testing.T, h http.Handler) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "tok")
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	c.RetryDelay = 0
	return c
}

func TestNewNormalisesBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://x.test":          "https://x.test",
		"https://x.test/":         "https://x.test",
		"https://x.test/api/v1":   "https://x.test",
		"https://x.test/api/v1/":  "https://x.test",
		" https://x.test/api/v1 ": "https://x.test",
	}
	for in, want := range cases {
		c, err := New(in, "tok")
		if err != nil {
			t.Fatalf("New(%q) error = %v", in, err)
		}
		if c.BaseURL != want {
			t.Errorf("New(%q).BaseURL = %q, want %q", in, c.BaseURL, want)
		}
	}
	if _, err := New("", "tok"); err == nil {
		t.Error("New(\"\") should fail")
	}
}

func TestListAllPaginates(t *testing.T) {
	var cursors []string
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("Authorization = %q", got)
		}
		if r.URL.Path != "/api/v1/bookmarks" {
			t.Errorf("path = %q", r.URL.Path)
		}
		cursor := r.URL.Query().Get("cursor")
		cursors = append(cursors, cursor)
		w.Header().Set("Content-Type", "application/json")
		if cursor == "" {
			fmt.Fprint(w, `{"bookmarks":[
				{"id":"a","content":{"type":"link","url":"https://a.test","title":"A"}},
				{"id":"b","content":{"type":"text","text":"hi"}}],
				"nextCursor":"c2"}`)
			return
		}
		fmt.Fprint(w, `{"bookmarks":[{"id":"c","content":{"type":"link","url":"https://c.test"}}]}`)
	}))

	got, err := c.ListAll(context.Background())
	if err != nil {
		t.Fatalf("ListAll() error = %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d bookmarks, want 3", len(got))
	}
	if want := []string{"", "c2"}; len(cursors) != 2 || cursors[0] != want[0] || cursors[1] != want[1] {
		t.Errorf("cursors = %v, want %v", cursors, want)
	}
	if !got[0].IsLink() || got[0].DisplayTitle() != "A" {
		t.Errorf("first bookmark = %+v", got[0])
	}
	if got[1].IsLink() {
		t.Error("text bookmark reported as a link")
	}
}

func TestPatchURL(t *testing.T) {
	var (
		method, path string
		body         map[string]string
	)
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"a","content":{"type":"link","url":"https://a.test/clean"}}`)
	}))

	if err := c.PatchURL(context.Background(), "a", "https://a.test/clean"); err != nil {
		t.Fatalf("PatchURL() error = %v", err)
	}
	if method != http.MethodPatch {
		t.Errorf("method = %q, want PATCH", method)
	}
	if path != "/api/v1/bookmarks/a" {
		t.Errorf("path = %q", path)
	}
	if body["url"] != "https://a.test/clean" {
		t.Errorf("body = %v", body)
	}
	if err := c.PatchURL(context.Background(), "", "x"); err == nil {
		t.Error("PatchURL with empty id should fail")
	}
}

func TestAPIErrorNotRetried(t *testing.T) {
	var calls int
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, `{"message":"bad key"}`, http.StatusUnauthorized)
	}))

	_, err := c.ListAll(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want *APIError", err)
	}
	if apiErr.Status != http.StatusUnauthorized {
		t.Errorf("status = %d", apiErr.Status)
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (401 must not be retried)", calls)
	}
}

func TestRetriesServerErrors(t *testing.T) {
	var calls int
	c := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"bookmarks":[]}`)
	}))

	if _, err := c.ListAll(context.Background()); err != nil {
		t.Fatalf("ListAll() error = %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
}
