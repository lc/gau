package wayback

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
)

func fetchAll(t *testing.T, ctx context.Context, c *Client, domain string) ([]string, error) {
	t.Helper()
	results := make(chan string, 100)
	err := c.Fetch(ctx, domain, results)
	close(results)
	var got []string
	for u := range results {
		got = append(got, u)
	}
	return got, err
}

func TestWayback_StopsOnEmptyAndHeaderOnly(t *testing.T) {
	tests := []struct {
		name      string
		page1Body string
	}{
		{name: "empty_array", page1Body: `[]`},
		{name: "header_only", page1Body: `[["original"]]`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.URL.Query().Get("page") == "0" {
					_, _ = fmt.Fprint(w, `[["original"],["https://example.com/a"],["https://example.com/b"]]`)
					return
				}
				_, _ = fmt.Fprint(w, tc.page1Body)
			}))
			t.Cleanup(srv.Close)

			c := newWithBaseURL(&providers.Config{Client: srv.Client(), Timeout: 5}, providers.Filters{}, srv.URL)
			got, err := fetchAll(t, context.Background(), c, "example.com")
			if err != nil {
				t.Fatalf("Fetch() unexpected error: %v", err)
			}
			want := []string{"https://example.com/a", "https://example.com/b"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			if requests.Load() != 2 {
				t.Fatalf("requests = %d, want 2 (must stop instead of looping)", requests.Load())
			}
		})
	}
}

func TestWayback_BadRequestPaginationSemantics(t *testing.T) {
	t.Run("page_0_bad_request_returns_error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
		}))
		t.Cleanup(srv.Close)

		c := newWithBaseURL(&providers.Config{Client: srv.Client(), Timeout: 5}, providers.Filters{}, srv.URL)
		_, err := fetchAll(t, context.Background(), c, "example.com")
		if !errors.Is(err, httpclient.ErrBadRequest) {
			t.Fatalf("Fetch() error = %v, want ErrBadRequest", err)
		}
	})

	t.Run("page_gt_0_bad_request_ends_pagination_cleanly", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "0" {
				_, _ = fmt.Fprint(w, `[["original"],["https://example.com/only"]]`)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
		}))
		t.Cleanup(srv.Close)

		c := newWithBaseURL(&providers.Config{Client: srv.Client(), Timeout: 5}, providers.Filters{}, srv.URL)
		got, err := fetchAll(t, context.Background(), c, "example.com")
		if err != nil {
			t.Fatalf("Fetch() unexpected error: %v", err)
		}
		if !reflect.DeepEqual(got, []string{"https://example.com/only"}) {
			t.Fatalf("got %v, want [https://example.com/only]", got)
		}
	})
}

func TestWayback_EmptyRowDoesNotPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "0" {
			_, _ = fmt.Fprint(w, `[["original"],[],["https://example.com/ok"]]`)
			return
		}
		_, _ = fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(srv.Close)

	c := newWithBaseURL(&providers.Config{Client: srv.Client(), Timeout: 5}, providers.Filters{}, srv.URL)
	got, err := fetchAll(t, context.Background(), c, "example.com")
	if err != nil {
		t.Fatalf("Fetch() unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, []string{"https://example.com/ok"}) {
		t.Fatalf("got %v, want [https://example.com/ok]", got)
	}
}

func TestWayback_ContextCancelUnblocksSend(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `[["original"],["https://example.com/1"],["https://example.com/2"]]`)
	}))
	t.Cleanup(srv.Close)

	c := newWithBaseURL(&providers.Config{Client: srv.Client(), Timeout: 5}, providers.Filters{}, srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// Unbuffered channel with no reader forces Fetch to block on send until ctx cancels.
	results := make(chan string)
	err := c.Fetch(ctx, "example.com", results)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Fetch() error = %v, want context.DeadlineExceeded", err)
	}
}
