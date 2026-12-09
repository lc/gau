package urlscan

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lc/gau/v2/pkg/providers"
	"github.com/valyala/fasthttp"
)

// With IncludeSubdomains, results whose domain merely ends in the target
// string (like notexample.com for example.com) must not be reported: only
// the domain itself or a dot-separated subdomain is in scope.
func TestFetchSkipsLookalikeDomains(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[`+
			`{"page":{"domain":"notexample.com","url":"http://notexample.com/a"},"sort":[1,"a"]},`+
			`{"page":{"domain":"sub.example.com","url":"http://sub.example.com/b"},"sort":[2,"b"]},`+
			`{"page":{"domain":"example.com","url":"http://example.com/c"},"sort":[3,"c"]}`+
			`],"has_more":false}`)
	}))
	defer server.Close()

	old := _BaseURL
	t.Cleanup(func() { _BaseURL = old })

	cfg := &providers.Config{
		Client:            &fasthttp.Client{},
		Timeout:           30,
		IncludeSubdomains: true,
		URLScan:           providers.URLScan{Host: server.URL + "/"},
	}
	c := New(cfg)

	results := make(chan string, 10)
	if err := c.Fetch(context.Background(), "example.com", results); err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	close(results)

	var got []string
	for u := range results {
		got = append(got, u)
	}
	for _, u := range got {
		if u == "http://notexample.com/a" {
			t.Fatalf("lookalike domain notexample.com was reported for example.com: %v", got)
		}
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 in-scope results, got %v", got)
	}
}
