package commoncrawl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lc/gau/v2/pkg/providers"
)

func TestCommonCrawl_UsesHTTPSDiscovery(t *testing.T) {
	if !strings.HasPrefix(defaultIndexURL, "https://") {
		t.Fatalf("defaultIndexURL = %q, want https:// scheme", defaultIndexURL)
	}
}

func TestCommonCrawl_LazyDiscoverySingleflightAndCaching(t *testing.T) {
	var discoveryCalls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collinfo.json":
			discoveryCalls.Add(1)
			// Hold the first discovery briefly so concurrent callers contend on waitCh.
			time.Sleep(25 * time.Millisecond)
			_, _ = fmt.Fprintf(w, `[{"cdx-api":%q}]`, srv.URL+"/cdx")
		case "/cdx":
			if r.URL.Query().Get("showNumPages") == "true" {
				_, _ = fmt.Fprint(w, `{"blocks":1,"pageSize":5,"pages":1}`)
				return
			}
			_, _ = fmt.Fprintf(w, "{\"url\":\"https://example.com/hit\"}\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.Config{Client: srv.Client(), Timeout: 5}
	client := newWithIndexURL(cfg, providers.Filters{}, srv.URL+"/collinfo.json")
	if got := discoveryCalls.Load(); got != 0 {
		t.Fatalf("discovery calls after construction = %d, want 0 (must be lazy)", got)
	}

	const workers = 8
	start := make(chan struct{})
	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		domain := fmt.Sprintf("d%d.example.com", i)
		go func() {
			defer wg.Done()
			<-start
			results := make(chan string, 4)
			if err := client.Fetch(context.Background(), domain, results); err != nil {
				errCh <- err
				return
			}
			close(results)
			var count int
			for range results {
				count++
			}
			if count != 1 {
				errCh <- fmt.Errorf("domain %s yielded %d URLs, want 1", domain, count)
			}
		}()
	}

	close(start)
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent Fetch() error: %v", err)
	}
	if got := discoveryCalls.Load(); got != 1 {
		t.Fatalf("discovery calls after %d concurrent Fetch() calls = %d, want 1", workers, got)
	}

	// Subsequent sequential Fetch must reuse the cached apiURL.
	results := make(chan string, 4)
	if err := client.Fetch(context.Background(), "cached.example.com", results); err != nil {
		t.Fatalf("cached Fetch() unexpected error: %v", err)
	}
	if got := discoveryCalls.Load(); got != 1 {
		t.Fatalf("discovery calls after cached Fetch() = %d, want 1", got)
	}
}

func TestCommonCrawl_DiscoveryRespectsContextCancel(t *testing.T) {
	var discoveryCalls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collinfo.json":
			if discoveryCalls.Add(1) == 1 {
				// Simulate an unresponsive index server until the client cancels.
				<-r.Context().Done()
				return
			}
			_, _ = fmt.Fprintf(w, `[{"cdx-api":%q}]`, srv.URL+"/cdx")
		case "/cdx":
			if r.URL.Query().Get("showNumPages") == "true" {
				_, _ = fmt.Fprint(w, `{"pages":1}`)
				return
			}
			_, _ = fmt.Fprint(w, "{\"url\":\"https://example.com/recovered\"}\n")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.Config{Client: srv.Client(), Timeout: 10}
	client := newWithIndexURL(cfg, providers.Filters{}, srv.URL+"/collinfo.json")

	cancelCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := client.Fetch(cancelCtx, "example.com", make(chan string, 1))
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled Fetch() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > time.Second {
		t.Fatalf("canceled Fetch() took %v, expected prompt cancellation", elapsed)
	}

	// A subsequent Fetch with a live context must retry discovery and succeed.
	results := make(chan string, 4)
	liveCtx, liveCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer liveCancel()
	if err := client.Fetch(liveCtx, "example.com", results); err != nil {
		t.Fatalf("subsequent live Fetch() unexpected error: %v", err)
	}
	close(results)

	var got []string
	for u := range results {
		got = append(got, u)
	}
	want := []string{"https://example.com/recovered"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("live Fetch() URLs = %v, want %v", got, want)
	}
	if calls := discoveryCalls.Load(); calls != 2 {
		t.Fatalf("discovery calls = %d, want 2 (1 canceled + 1 recovered)", calls)
	}
}

func TestCommonCrawl_DiscoveryFailureCachedAcrossDomains(t *testing.T) {
	var discoveryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/collinfo.json" {
			discoveryCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.Config{Client: srv.Client(), Timeout: 5, MaxRetries: 0}
	client := newWithIndexURL(cfg, providers.Filters{}, srv.URL+"/collinfo.json")

	if err := client.Fetch(context.Background(), "first.example.com", make(chan string, 1)); err == nil {
		t.Fatal("first Fetch() expected discovery error, got nil")
	}
	if err := client.Fetch(context.Background(), "second.example.com", make(chan string, 1)); err == nil {
		t.Fatal("second Fetch() expected cached discovery error, got nil")
	}
	if got := discoveryCalls.Load(); got != 1 {
		t.Fatalf("discovery calls across two domains = %d, want 1", got)
	}
}

func TestCommonCrawl_DiscoveryCapsRetries(t *testing.T) {
	var discoveryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/collinfo.json" {
			discoveryCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.Config{Client: srv.Client(), Timeout: 5, MaxRetries: 15}
	client := newWithIndexURL(cfg, providers.Filters{}, srv.URL+"/collinfo.json")

	if err := client.Fetch(context.Background(), "example.com", make(chan string, 1)); err == nil {
		t.Fatal("Fetch() expected discovery error on HTTP 500, got nil")
	}
	if got := discoveryCalls.Load(); got != 3 {
		t.Fatalf("discovery calls with MaxRetries=15 = %d, want 3 (1 initial + 2 capped retries)", got)
	}
}

func TestCommonCrawl_LargeLineExceeding64KiBNotTruncated(t *testing.T) {
	longURL := "https://example.com/" + strings.Repeat("a", 128*1024)
	trailingURL := "https://example.com/after-large-record"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collinfo.json":
			_, _ = fmt.Fprintf(w, `[{"cdx-api":%q}]`, srv.URL+"/cdx")
		case "/cdx":
			if r.URL.Query().Get("showNumPages") == "true" {
				_, _ = fmt.Fprint(w, `{"blocks":1,"pageSize":5,"pages":1}`)
				return
			}
			_, _ = fmt.Fprintf(w, "{\"url\":%q}\n{\"url\":%q}\n", longURL, trailingURL)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.Config{Client: srv.Client(), Timeout: 5}
	client := newWithIndexURL(cfg, providers.Filters{}, srv.URL+"/collinfo.json")

	results := make(chan string, 10)
	if err := client.Fetch(context.Background(), "example.com", results); err != nil {
		t.Fatalf("Fetch() unexpected error: %v", err)
	}
	close(results)

	var got []string
	for u := range results {
		got = append(got, u)
	}
	want := []string{longURL, trailingURL}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %d URLs (lens %v), want 2 URLs including >64KiB record and trailing record", len(got), []int{len(longURL), len(trailingURL)})
	}
}

func TestCommonCrawl_MalformedJSONReturnsError(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collinfo.json":
			_, _ = fmt.Fprintf(w, `[{"cdx-api":%q}]`, srv.URL+"/cdx")
		case "/cdx":
			if r.URL.Query().Get("showNumPages") == "true" {
				_, _ = fmt.Fprint(w, `{"pages":1}`)
				return
			}
			_, _ = fmt.Fprint(w, "{\"url\":\"https://example.com/ok\"}\n{not-valid-json\n")
		}
	}))
	t.Cleanup(srv.Close)

	cfg := &providers.Config{Client: srv.Client(), Timeout: 5}
	client := newWithIndexURL(cfg, providers.Filters{}, srv.URL+"/collinfo.json")

	results := make(chan string, 10)
	err := client.Fetch(context.Background(), "example.com", results)
	if err == nil {
		t.Fatal("Fetch() expected decode error on malformed NDJSON, got nil")
	}
}
