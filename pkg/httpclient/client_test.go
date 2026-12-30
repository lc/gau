package httpclient

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func withFastRetryDelay(t *testing.T, d time.Duration) {
	t.Helper()
	prev := baseRetryDelay
	baseRetryDelay = d
	t.Cleanup(func() { baseRetryDelay = prev })
}

func TestMakeRequest_SuccessAndGzip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Test-Key"); got != "secret" {
			t.Errorf("X-Test-Key = %q, want %q", got, "secret")
		}
		if r.Header.Get("User-Agent") == "" {
			t.Error("expected non-empty User-Agent header")
		}
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(`{"ok":true}`))
		_ = gz.Close()
	}))
	t.Cleanup(srv.Close)

	got, err := MakeRequest(
		context.Background(),
		srv.Client(),
		srv.URL,
		0,
		5*time.Second,
		Header{Key: "X-Test-Key", Value: "secret"},
		Header{Key: "", Value: "ignored"},
	)
	if err != nil {
		t.Fatalf("MakeRequest() unexpected error: %v", err)
	}
	if string(got) != `{"ok":true}` {
		t.Fatalf("MakeRequest() = %q, want %q", string(got), `{"ok":true}`)
	}
}

func TestMakeRequest_FollowsRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		_, _ = fmt.Fprint(w, "redirected-body")
	}))
	t.Cleanup(srv.Close)

	got, err := MakeRequest(context.Background(), srv.Client(), srv.URL+"/old", 0, 5*time.Second)
	if err != nil {
		t.Fatalf("MakeRequest() unexpected error: %v", err)
	}
	if string(got) != "redirected-body" {
		t.Fatalf("MakeRequest() = %q, want %q", string(got), "redirected-body")
	}
}

func TestMakeRequest_RetriesRetryableStatuses(t *testing.T) {
	withFastRetryDelay(t, time.Millisecond)

	tests := []struct {
		name       string
		statusCode int
		retryAfter string
	}{
		{name: "408_request_timeout", statusCode: http.StatusRequestTimeout},
		{name: "429_rate_limit", statusCode: http.StatusTooManyRequests},
		{name: "500_internal_error", statusCode: http.StatusInternalServerError},
		{name: "503_service_unavailable", statusCode: http.StatusServiceUnavailable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) < 3 {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.statusCode)
					return
				}
				_, _ = fmt.Fprint(w, "recovered")
			}))
			t.Cleanup(srv.Close)

			got, err := MakeRequest(context.Background(), srv.Client(), srv.URL, 3, 5*time.Second)
			if err != nil {
				t.Fatalf("MakeRequest() unexpected error: %v", err)
			}
			if string(got) != "recovered" {
				t.Fatalf("MakeRequest() = %q, want %q", string(got), "recovered")
			}
			if attempts.Load() != 3 {
				t.Fatalf("attempts = %d, want 3", attempts.Load())
			}
		})
	}
}

func TestMakeRequest_DoesNotRetryClientErrors(t *testing.T) {
	withFastRetryDelay(t, time.Millisecond)

	tests := []struct {
		name       string
		statusCode int
		wantIs     error
	}{
		{name: "400_bad_request", statusCode: http.StatusBadRequest, wantIs: ErrBadRequest},
		{name: "401_unauthorized", statusCode: http.StatusUnauthorized, wantIs: ErrNon200Response},
		{name: "403_forbidden", statusCode: http.StatusForbidden, wantIs: ErrNon200Response},
		{name: "404_not_found", statusCode: http.StatusNotFound, wantIs: ErrNon200Response},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				w.WriteHeader(tc.statusCode)
			}))
			t.Cleanup(srv.Close)

			_, err := MakeRequest(context.Background(), srv.Client(), srv.URL, 5, 5*time.Second)
			if err == nil {
				t.Fatal("MakeRequest() expected error, got nil")
			}
			if !errors.Is(err, tc.wantIs) {
				t.Errorf("errors.Is(%v, %v) = false, want true", err, tc.wantIs)
			}
			var statusErr *StatusError
			if !errors.As(err, &statusErr) || statusErr.StatusCode != tc.statusCode {
				t.Errorf("StatusError = %#v, want StatusCode=%d", statusErr, tc.statusCode)
			}
			if attempts.Load() != 1 {
				t.Errorf("attempts = %d, want 1 (must not retry non-retryable 4xx)", attempts.Load())
			}
		})
	}
}

func TestMakeRequest_RespectsContextCancelDuringRetry(t *testing.T) {
	withFastRetryDelay(t, 5*time.Second)

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := MakeRequest(ctx, srv.Client(), srv.URL, 5, 5*time.Second)
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("MakeRequest() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > time.Second {
		t.Fatalf("MakeRequest() took %v after context cancellation, want < 1s", elapsed)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}
}

func TestMakeRequest_ConcurrentSafety(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		_, _ = fmt.Fprintf(w, "payload-%s-end", id)
	}))
	t.Cleanup(srv.Close)

	const workers = 32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			want := fmt.Sprintf("payload-%d-end", id)
			for j := 0; j < 5; j++ {
				got, err := MakeRequest(context.Background(), srv.Client(), fmt.Sprintf("%s?id=%d", srv.URL, id), 0, 5*time.Second)
				if err != nil {
					t.Errorf("worker %d: unexpected error: %v", id, err)
					return
				}
				if string(got) != want {
					t.Errorf("worker %d: got %q, want %q", id, string(got), want)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		raw  string
		want time.Duration
	}{
		{name: "empty", raw: "", want: 0},
		{name: "delta_seconds", raw: "5", want: 5 * time.Second},
		{name: "zero_seconds", raw: "0", want: 0},
		{name: "negative_seconds", raw: "-3", want: 0},
		{name: "http_date_future", raw: now.Add(12 * time.Second).Format(http.TimeFormat), want: 12 * time.Second},
		{name: "http_date_past", raw: now.Add(-10 * time.Second).Format(http.TimeFormat), want: 0},
		{name: "invalid", raw: "not-a-date", want: 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseRetryAfter(tc.raw, now); got != tc.want {
				t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
