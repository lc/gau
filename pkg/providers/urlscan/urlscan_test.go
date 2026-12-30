package urlscan

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lc/gau/v2/pkg/providers"
	"github.com/valyala/fasthttp"
)

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return New(&providers.Config{
		Timeout:           5,
		IncludeSubdomains: true,
		Client:            &fasthttp.Client{},
		URLScan:           providers.URLScan{Host: server.URL + "/"},
	})
}

func fetchAll(t *testing.T, c *Client, domain string) []string {
	t.Helper()
	results := make(chan string, 100)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Fetch(ctx, domain, results); err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	close(results)
	var got []string
	for result := range results {
		got = append(got, result)
	}
	return got
}

// With subdomains included, a result for notexample.com is not a subdomain
// of example.com and must not be returned.
func TestFetchOnlyReturnsDomainAndSubdomains(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[
			{"page":{"domain":"example.com","url":"https://example.com/"},"sort":[1]},
			{"page":{"domain":"www.example.com","url":"https://www.example.com/"},"sort":[2]},
			{"page":{"domain":"notexample.com","url":"https://notexample.com/"},"sort":[3]},
			{"page":{"domain":"example.com.evil.com","url":"https://example.com.evil.com/"},"sort":[4]}
		],"has_more":false}`)
	})

	got := fetchAll(t, c, "example.com")
	want := []string{"https://example.com/", "https://www.example.com/"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// An empty page cannot give a search_after value for the next page, so
// Fetch must stop even when has_more is true.
func TestFetchStopsOnEmptyPage(t *testing.T) {
	var requests atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, `{"results":[],"has_more":true}`)
	})

	got := fetchAll(t, c, "example.com")
	if len(got) != 0 {
		t.Fatalf("got %v, want no results", got)
	}
	if requests.Load() != 1 {
		t.Fatalf("made %d requests, want 1", requests.Load())
	}
}
