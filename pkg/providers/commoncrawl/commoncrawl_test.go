package commoncrawl

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/lc/gau/v2/pkg/providers"
)

func TestCommonCrawl_UsesHTTPSDiscovery(t *testing.T) {
	if !strings.HasPrefix(defaultIndexURL, "https://") {
		t.Fatalf("defaultIndexURL = %q, want https:// scheme", defaultIndexURL)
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
	client, err := newWithIndexURL(context.Background(), cfg, providers.Filters{}, srv.URL+"/collinfo.json")
	if err != nil {
		t.Fatalf("newWithIndexURL() unexpected error: %v", err)
	}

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
	client, err := newWithIndexURL(context.Background(), cfg, providers.Filters{}, srv.URL+"/collinfo.json")
	if err != nil {
		t.Fatalf("newWithIndexURL() unexpected error: %v", err)
	}

	results := make(chan string, 10)
	err = client.Fetch(context.Background(), "example.com", results)
	if err == nil {
		t.Fatal("Fetch() expected decode error on malformed NDJSON, got nil")
	}
}
