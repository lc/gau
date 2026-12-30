package urlscan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lc/gau/v2/pkg/providers"
)

func fetchAll(t *testing.T, c *Client, domain string) []string {
	t.Helper()
	results := make(chan string, 500)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Fetch(ctx, domain, results); err != nil {
		t.Fatalf("Fetch() unexpected error: %v", err)
	}
	close(results)
	var got []string
	for u := range results {
		got = append(got, u)
	}
	return got
}

func TestURLScan_ParseSortHandlesJSONNumber(t *testing.T) {
	got := parseSort([]interface{}{json.Number("1736281234567"), "0194429e-1234-7000-8000-abcdef123456"})
	want := "1736281234567,0194429e-1234-7000-8000-abcdef123456"
	if got != want {
		t.Fatalf("parseSort() = %q, want %q", got, want)
	}
}

func TestURLScan_PaginatesPast100WhenHasMoreFalse(t *testing.T) {
	// Serve 250 items across 3 pages (100, 100, 50), ALL with has_more: false
	// (matching real urlscan.io behavior for 101..9999 total hits).
	var seenCursors []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("search_after")
		seenCursors = append(seenCursors, after)

		var start, count int
		switch after {
		case "":
			start, count = 0, 100
		case "1000099,id-99":
			start, count = 100, 100
		case "1000199,id-199":
			start, count = 200, 50
		default:
			t.Errorf("unexpected search_after=%q", after)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		items := make([]map[string]interface{}, 0, count)
		for i := start; i < start+count; i++ {
			items = append(items, map[string]interface{}{
				"page": map[string]string{
					"domain": "example.com",
					"url":    fmt.Sprintf("https://example.com/%d", i),
				},
				"sort": []interface{}{1000000 + i, fmt.Sprintf("id-%d", i)},
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"results":  items,
			"has_more": false,
		})
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:  srv.Client(),
		Timeout: 5,
		URLScan: providers.URLScan{Host: srv.URL},
	})

	got := fetchAll(t, c, "example.com")
	if len(got) != 250 {
		t.Fatalf("got %d URLs, want 250 (cursors: %v)", len(got), seenCursors)
	}
	wantCursors := []string{"", "1000099,id-99", "1000199,id-199"}
	if !reflect.DeepEqual(seenCursors, wantCursors) {
		t.Fatalf("seen cursors = %v, want %v", seenCursors, wantCursors)
	}
}

func TestURLScan_InScopeBlocksLookalikeDomains(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[
			{"page":{"domain":"example.com","url":"https://example.com/"},"sort":[1,"a"]},
			{"page":{"domain":"www.example.com","url":"https://www.example.com/"},"sort":[2,"b"]},
			{"page":{"domain":"notexample.com","url":"https://notexample.com/"},"sort":[3,"c"]},
			{"page":{"domain":"example.com.evil.com","url":"https://example.com.evil.com/"},"sort":[4,"d"]}
		],"has_more":false}`)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:            srv.Client(),
		Timeout:           5,
		IncludeSubdomains: true,
		URLScan:           providers.URLScan{Host: srv.URL},
	})

	got := fetchAll(t, c, "example.com")
	want := []string{"https://example.com/", "https://www.example.com/"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestURLScan_StopsOnEmptyPageAndRepeatedCursor(t *testing.T) {
	t.Run("empty_page_with_has_more_true", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = fmt.Fprint(w, `{"results":[],"has_more":true}`)
		}))
		t.Cleanup(srv.Close)

		c := New(&providers.Config{Client: srv.Client(), Timeout: 5, URLScan: providers.URLScan{Host: srv.URL}})
		got := fetchAll(t, c, "example.com")
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
		if requests.Load() != 1 {
			t.Fatalf("requests = %d, want 1", requests.Load())
		}
	})

	t.Run("repeated_cursor_on_full_page", func(t *testing.T) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			items := make([]map[string]interface{}, pageSize)
			for i := 0; i < pageSize; i++ {
				items[i] = map[string]interface{}{
					"page": map[string]string{"domain": "example.com", "url": "https://example.com/x"},
					"sort": []interface{}{12345, "same-id"},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"results": items, "has_more": true})
		}))
		t.Cleanup(srv.Close)

		c := New(&providers.Config{Client: srv.Client(), Timeout: 5, URLScan: providers.URLScan{Host: srv.URL}})
		_ = fetchAll(t, c, "example.com")
		if requests.Load() != 2 {
			t.Fatalf("requests = %d, want 2 (stop once cursor repeats)", requests.Load())
		}
	})
}

func TestURLScan_ConcurrentClientsIsolatedBaseURL(t *testing.T) {
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[{"page":{"domain":"example.com","url":"https://example.com/from-1"},"sort":[1]}]}`)
	}))
	t.Cleanup(srv1.Close)
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[{"page":{"domain":"example.com","url":"https://example.com/from-2"},"sort":[1]}]}`)
	}))
	t.Cleanup(srv2.Close)

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			c1 := New(&providers.Config{Client: srv1.Client(), Timeout: 5, URLScan: providers.URLScan{Host: srv1.URL}})
			got := fetchAll(t, c1, "example.com")
			if !reflect.DeepEqual(got, []string{"https://example.com/from-1"}) {
				t.Errorf("c1 got %v, want from-1", got)
			}
		}()
		go func() {
			defer wg.Done()
			c2 := New(&providers.Config{Client: srv2.Client(), Timeout: 5, URLScan: providers.URLScan{Host: srv2.URL}})
			got := fetchAll(t, c2, "example.com")
			if !reflect.DeepEqual(got, []string{"https://example.com/from-2"}) {
				t.Errorf("c2 got %v, want from-2", got)
			}
		}()
	}
	wg.Wait()
}
