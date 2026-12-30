package runner

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lc/gau/v2/pkg/providers"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestInit_KeepsRemainingProvidersWhenCommonCrawlFails(t *testing.T) {
	var transportCalls atomic.Int32
	c := &providers.Config{
		Threads: 2,
		Timeout: 1,
		Client: &http.Client{
			Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				transportCalls.Add(1)
				return nil, errors.New("commoncrawl unavailable")
			}),
		},
	}

	r := new(Runner)
	err := r.Init(c, []string{"wayback", "commoncrawl", "otx", "urlscan"}, providers.Filters{})
	if err != nil {
		t.Fatalf("Init() unexpected error: %v (commoncrawl discovery must be lazy and perform no startup I/O)", err)
	}
	if got := transportCalls.Load(); got != 0 {
		t.Fatalf("Init() made %d HTTP requests, want 0", got)
	}

	var got []string
	for _, p := range r.Providers {
		got = append(got, p.Name())
	}
	want := []string{"wayback", "commoncrawl", "otx", "urlscan"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Providers = %v, want %v", got, want)
	}
}

func TestInit_RejectsUnknownAndDeduplicatesProviders(t *testing.T) {
	c := &providers.Config{Threads: 1, Timeout: 1, Client: http.DefaultClient}
	r := new(Runner)

	err := r.Init(c, []string{"wayback", "WAYBACK", "bogus", "otx"}, providers.Filters{})
	if err == nil || !strings.Contains(err.Error(), `unknown provider "bogus"`) {
		t.Fatalf("Init() error = %v, want unknown provider error", err)
	}

	var got []string
	for _, p := range r.Providers {
		got = append(got, p.Name())
	}
	if want := []string{"wayback", "otx"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Providers = %v, want %v", got, want)
	}
}

type fakeProvider struct {
	name string
	urls []string
}

func (f fakeProvider) Name() string { return f.name }
func (f fakeProvider) Fetch(ctx context.Context, domain string, results chan string) error {
	for _, u := range f.urls {
		select {
		case results <- u:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestStart_ZeroThreadsDoesNotDeadlock(t *testing.T) {
	r := &Runner{threads: 0}
	workChan := make(chan Work)
	results := make(chan string, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	r.Start(ctx, workChan, results)
	workChan <- NewWork("example.com", fakeProvider{name: "fake", urls: []string{"https://example.com/ok"}})
	close(workChan)
	r.Wait()
	close(results)

	got := <-results
	if got != "https://example.com/ok" {
		t.Fatalf("got %q, want %q", got, "https://example.com/ok")
	}
}
