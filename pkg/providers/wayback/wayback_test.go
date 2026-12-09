package wayback

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lc/gau/v2/pkg/providers"
	"github.com/valyala/fasthttp"
)

// The CDX API can return short or empty rows; indexing entry[0] blindly
// panics in the worker goroutine and crashes the whole run. Malformed rows
// must be skipped.
func TestFetchSkipsMalformedRows(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.RawQuery, "page=1") {
			fmt.Fprint(w, `[]`) // second page: no more results
			return
		}
		fmt.Fprint(w, `[["original"],["http://example.com/a"],[],["http://example.com/b"]]`)
	}))
	defer server.Close()

	addr := strings.TrimPrefix(server.URL, "https://")
	client := &fasthttp.Client{
		TLSConfig: &tls.Config{InsecureSkipVerify: true},
		Dial: func(a string) (net.Conn, error) {
			return net.Dial("tcp", addr)
		},
	}
	c := New(&providers.Config{Client: client, Timeout: 30}, providers.Filters{})

	results := make(chan string, 10)
	if err := c.Fetch(context.Background(), "example.com", results); err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	close(results)

	var got []string
	for u := range results {
		got = append(got, u)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 urls, got %v", got)
	}
}
