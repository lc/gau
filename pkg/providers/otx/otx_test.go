package otx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
)

func fetchAll(t *testing.T, c *Client, domain string) []string {
	t.Helper()
	results := make(chan string, 100)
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

func TestOTX_NoSubsExcludesSubdomains(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"has_next":false,"url_list":[
			{"hostname":"example.com","url":"https://example.com/root"},
			{"hostname":"sub.example.com","url":"https://sub.example.com/leak"},
			{"hostname":"","url":"https://example.com/no-hostname-field"}
		]}`)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:            srv.Client(),
		Timeout:           5,
		IncludeSubdomains: false,
		OTX:               providers.OTX{Host: srv.URL},
	})

	got := fetchAll(t, c, "example.com")
	want := []string{"https://example.com/root", "https://example.com/no-hostname-field"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (subdomains must be excluded without --subs)", got, want)
	}
}

func TestOTX_SubdomainWithSubsExcludesSiblings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"has_next":false,"url_list":[
			{"hostname":"sub.example.com","url":"https://sub.example.com/ok"},
			{"hostname":"a.sub.example.com","url":"https://a.sub.example.com/nested"},
			{"hostname":"other.example.com","url":"https://other.example.com/out-of-scope"},
			{"hostname":"example.com","url":"https://example.com/parent"}
		]}`)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:            srv.Client(),
		Timeout:           5,
		IncludeSubdomains: true,
		OTX:               providers.OTX{Host: srv.URL},
	})

	got := fetchAll(t, c, "sub.example.com")
	want := []string{"https://sub.example.com/ok", "https://a.sub.example.com/nested"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (sibling/parent domains must be excluded)", got, want)
	}
}

func TestOTX_SendsAPIKeyHeader(t *testing.T) {
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("X-OTX-API-KEY")
		_, _ = fmt.Fprint(w, `{"has_next":false,"url_list":[]}`)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:  srv.Client(),
		Timeout: 5,
		OTX:     providers.OTX{Host: srv.URL, APIKey: "otx-secret-key"},
	})
	_ = fetchAll(t, c, "example.com")
	if gotKey != "otx-secret-key" {
		t.Fatalf("X-OTX-API-KEY = %q, want %q", gotKey, "otx-secret-key")
	}
}

func TestOTX_StopsOnEmptyURLListWithHasNextTrue(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = fmt.Fprint(w, `{"has_next":true,"url_list":[]}`)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{Client: srv.Client(), Timeout: 5, OTX: providers.OTX{Host: srv.URL}})
	_ = fetchAll(t, c, "example.com")
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1", requests.Load())
	}
}

func TestOTX_EscapesPathTraversal(t *testing.T) {
	c := New(&providers.Config{OTX: providers.OTX{Host: "https://otx.alienvault.com"}})
	got := c.formatURL("a..b/../../admin", 1)
	if strings.Contains(got, "/../../") {
		t.Fatalf("formatURL() did not escape path traversal: %q", got)
	}
}

func TestOTX_403WithoutAPIKeyIncludesConfigHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:  srv.Client(),
		Timeout: 5,
		OTX:     providers.OTX{Host: srv.URL},
	})

	err := c.Fetch(context.Background(), "example.com", make(chan string, 1))
	if err == nil {
		t.Fatal("Fetch() expected 403 error, got nil")
	}
	if !errors.Is(err, httpclient.ErrNon200Response) {
		t.Fatalf("Fetch() error = %v, want errors.Is(err, httpclient.ErrNon200Response)", err)
	}
	if !strings.Contains(err.Error(), "[otx] apikey") {
		t.Fatalf("Fetch() error = %q, want config hint containing %q", err.Error(), "[otx] apikey")
	}
}

func TestOTX_403WithAPIKeyOmitsMissingKeyHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)

	c := New(&providers.Config{
		Client:  srv.Client(),
		Timeout: 5,
		OTX:     providers.OTX{Host: srv.URL, APIKey: "configured-key"},
	})

	err := c.Fetch(context.Background(), "example.com", make(chan string, 1))
	if err == nil {
		t.Fatal("Fetch() expected 403 error, got nil")
	}
	if !errors.Is(err, httpclient.ErrNon200Response) {
		t.Fatalf("Fetch() error = %v, want errors.Is(err, httpclient.ErrNon200Response)", err)
	}
	if strings.Contains(err.Error(), "[otx] apikey") {
		t.Fatalf("Fetch() error = %q, must not suggest configuring [otx] apikey when key is already set", err.Error())
	}
}
