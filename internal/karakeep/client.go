// Package karakeep is a small client for the Karakeep v1 HTTP API, covering the
// two calls a URL cleaner needs: list bookmarks, and update one bookmark's URL.
package karakeep

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client talks to one Karakeep instance.
type Client struct {
	BaseURL string // instance root, e.g. https://karakeep.example.com
	Token   string
	HTTP    *http.Client

	// RetryDelay is the base backoff between retries of 429/5xx responses.
	// Tests set it to zero.
	RetryDelay time.Duration
}

// Bookmark is the subset of the bookmark payload this tool cares about.
type Bookmark struct {
	ID        string  `json:"id"`
	CreatedAt string  `json:"createdAt"`
	Archived  bool    `json:"archived"`
	Title     string  `json:"title"`
	Content   Content `json:"content"`
}

// Content holds the type-specific part of a bookmark.
type Content struct {
	Type  string `json:"type"`
	URL   string `json:"url"`
	Title string `json:"title"`
}

// DisplayTitle prefers the crawled title, which is where link bookmarks keep it;
// the top-level title is usually null for links.
func (b Bookmark) DisplayTitle() string {
	if b.Content.Title != "" {
		return b.Content.Title
	}
	return b.Title
}

// IsLink reports whether the bookmark points at a URL.
func (b Bookmark) IsLink() bool { return b.Content.Type == "link" && b.Content.URL != "" }

// APIError is a non-2xx response from Karakeep.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	body := strings.TrimSpace(e.Body)
	if len(body) > 200 {
		body = body[:200] + "…"
	}
	if body == "" {
		return fmt.Sprintf("karakeep: HTTP %d", e.Status)
	}
	return fmt.Sprintf("karakeep: HTTP %d: %s", e.Status, body)
}

// New returns a client for an instance root URL. A trailing slash or an
// /api/v1 suffix is tolerated.
func New(baseURL, token string) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	base = strings.TrimSuffix(base, "/api/v1")
	if base == "" {
		return nil, fmt.Errorf("karakeep: base URL is required")
	}
	if _, err := url.Parse(base); err != nil {
		return nil, fmt.Errorf("karakeep: bad base URL: %w", err)
	}
	return &Client{
		BaseURL:    base,
		Token:      token,
		HTTP:       &http.Client{Timeout: 60 * time.Second},
		RetryDelay: 2 * time.Second,
	}, nil
}

type listResponse struct {
	Bookmarks  []Bookmark `json:"bookmarks"`
	NextCursor string     `json:"nextCursor"`
}

// ListAll pages through every bookmark in the library.
func (c *Client) ListAll(ctx context.Context) ([]Bookmark, error) {
	var (
		out    []Bookmark
		cursor string
	)
	for {
		page, err := c.listPage(ctx, cursor)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Bookmarks...)
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

func (c *Client) listPage(ctx context.Context, cursor string) (*listResponse, error) {
	endpoint := c.BaseURL + "/api/v1/bookmarks?limit=100"
	if cursor != "" {
		endpoint += "&cursor=" + url.QueryEscape(cursor)
	}
	var page listResponse
	if err := c.do(ctx, http.MethodGet, endpoint, nil, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// PatchURL changes a link bookmark's URL. Karakeep re-crawls the new URL, which
// refreshes title and description, so the metadata stays consistent with the
// cleaned link.
func (c *Client) PatchURL(ctx context.Context, id, newURL string) error {
	if id == "" {
		return fmt.Errorf("karakeep: bookmark id is required")
	}
	endpoint := c.BaseURL + "/api/v1/bookmarks/" + url.PathEscape(id)
	body := map[string]string{"url": newURL}
	return c.do(ctx, http.MethodPatch, endpoint, body, nil)
}

func (c *Client) do(ctx context.Context, method, endpoint string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		buf, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("karakeep: encode request: %w", err)
		}
		body = bytes.NewReader(buf)
	}

	// One retry is enough for transient 429/5xx; the API is idempotent for both
	// calls we make.
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * c.RetryDelay):
			}
			if payload != nil {
				buf, _ := json.Marshal(payload)
				body = bytes.NewReader(buf)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
		if err != nil {
			return fmt.Errorf("karakeep: build request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Accept", "application/json")
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("karakeep: request failed: %w", err)
		}
		raw, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("karakeep: read response: %w", readErr)
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out != nil && len(raw) > 0 {
				if err := json.Unmarshal(raw, out); err != nil {
					return fmt.Errorf("karakeep: decode response: %w", err)
				}
			}
			return nil
		}

		apiErr := &APIError{Status: resp.StatusCode, Body: string(raw)}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = apiErr
			continue
		}
		return apiErr
	}
	return lastErr
}
