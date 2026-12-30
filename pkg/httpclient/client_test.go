package httpclient

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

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
			t.Error("expected non-empty default User-Agent header")
		}
		if got := r.Header.Get("Accept"); got != "*/*" {
			t.Errorf("Accept = %q, want %q", got, "*/*")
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

func TestMakeRequest_CallerHeadersOverrideDefaults(t *testing.T) {
	var gotUA, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAccept = r.Header.Get("Accept")
		_, _ = fmt.Fprint(w, "ok")
	}))
	t.Cleanup(srv.Close)

	_, err := MakeRequest(
		context.Background(),
		srv.Client(),
		srv.URL,
		0,
		5*time.Second,
		Header{Key: "User-Agent", Value: "custom-agent/1.0"},
		Header{Key: "Accept", Value: "application/json"},
	)
	if err != nil {
		t.Fatalf("MakeRequest() unexpected error: %v", err)
	}
	if gotUA != "custom-agent/1.0" {
		t.Errorf("User-Agent = %q, want %q", gotUA, "custom-agent/1.0")
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q, want %q", gotAccept, "application/json")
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
		name         string
		statusCode   int
		retryAfter   string
		failAttempts int32
		minElapsed   time.Duration
	}{
		{name: "408_request_timeout", statusCode: http.StatusRequestTimeout, failAttempts: 2},
		{name: "429_rate_limit", statusCode: http.StatusTooManyRequests, failAttempts: 2},
		{name: "429_rate_limit_with_retry_after", statusCode: http.StatusTooManyRequests, retryAfter: "1", failAttempts: 1, minElapsed: 900 * time.Millisecond},
		{name: "500_internal_error", statusCode: http.StatusInternalServerError, failAttempts: 2},
		{name: "503_service_unavailable", statusCode: http.StatusServiceUnavailable, failAttempts: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if attempts.Add(1) <= tc.failAttempts {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.statusCode)
					return
				}
				_, _ = fmt.Fprint(w, "recovered")
			}))
			t.Cleanup(srv.Close)

			start := time.Now()
			got, err := MakeRequest(context.Background(), srv.Client(), srv.URL, 3, 5*time.Second)
			elapsed := time.Since(start)
			if err != nil {
				t.Fatalf("MakeRequest() unexpected error: %v", err)
			}
			if string(got) != "recovered" {
				t.Fatalf("MakeRequest() = %q, want %q", string(got), "recovered")
			}
			wantAttempts := tc.failAttempts + 1
			if attempts.Load() != wantAttempts {
				t.Fatalf("attempts = %d, want %d", attempts.Load(), wantAttempts)
			}
			if tc.minElapsed > 0 && elapsed < tc.minElapsed {
				t.Fatalf("elapsed = %v, want >= %v (Retry-After must be honored)", elapsed, tc.minElapsed)
			}
		})
	}
}

func TestMakeRequest_RetriesTransientNetworkError(t *testing.T) {
	withFastRetryDelay(t, time.Millisecond)

	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("ResponseWriter does not implement http.Hijacker")
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Errorf("Hijack() error: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		_, _ = fmt.Fprint(w, "recovered-after-eof")
	}))
	t.Cleanup(srv.Close)

	got, err := MakeRequest(context.Background(), srv.Client(), srv.URL, 2, 5*time.Second)
	if err != nil {
		t.Fatalf("MakeRequest() unexpected error: %v", err)
	}
	if string(got) != "recovered-after-eof" {
		t.Fatalf("MakeRequest() = %q, want %q", string(got), "recovered-after-eof")
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestMakeRequest_DoesNotRetryConnectionRefused(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen(): %v", err)
	}
	closedAddr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("ln.Close(): %v", err)
	}

	var attempts atomic.Int32
	tr := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			return tr.RoundTrip(r)
		}),
	}

	start := time.Now()
	_, err = MakeRequest(context.Background(), client, "http://"+closedAddr, 5, 5*time.Second)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("MakeRequest() expected connection refused error, got nil")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("errors.Is(%v, ECONNREFUSED) = false, want true", err)
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1 (must not retry ECONNREFUSED)", attempts.Load())
	}
	if elapsed >= time.Second {
		t.Errorf("elapsed = %v, want < 1s (must fail fast without retry backoff)", elapsed)
	}
}

func TestMakeRequest_DoesNotRetryTLSVerificationError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "ok")
	}))
	t.Cleanup(srv.Close)

	var attempts atomic.Int32
	tr := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(tr.CloseIdleConnections)
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempts.Add(1)
			return tr.RoundTrip(r)
		}),
	}

	start := time.Now()
	_, err := MakeRequest(context.Background(), client, srv.URL, 5, 5*time.Second)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("MakeRequest() expected TLS verification error, got nil")
	}
	var unknownAuthErr x509.UnknownAuthorityError
	if !errors.As(err, &unknownAuthErr) {
		t.Errorf("errors.As(%v, &x509.UnknownAuthorityError) = false, want true", err)
	}
	if attempts.Load() != 1 {
		t.Errorf("attempts = %d, want 1 (must not retry TLS verification failures)", attempts.Load())
	}
	if elapsed >= time.Second {
		t.Errorf("elapsed = %v, want < 1s (must fail fast without retry backoff)", elapsed)
	}
}

func TestIsRetryableNetError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil_error", err: nil, want: false},
		{name: "connection_refused", err: fmt.Errorf("dial tcp: %w", syscall.ECONNREFUSED), want: false},
		{name: "dns_not_found", err: &net.DNSError{Err: "no such host", Name: "dead.invalid", IsNotFound: true}, want: false},
		{name: "x509_unknown_authority", err: x509.UnknownAuthorityError{}, want: false},
		{name: "x509_certificate_invalid", err: x509.CertificateInvalidError{Reason: x509.Expired}, want: false},
		{name: "x509_hostname_error", err: x509.HostnameError{Host: "example.com"}, want: false},
		{name: "tls_record_header_error", err: tls.RecordHeaderError{Msg: "not TLS"}, want: false},
		{name: "wrapped_tls_cert_verification_error", err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}, want: false},
		{name: "transient_eof", err: io.EOF, want: true},
		{name: "transient_unexpected_eof", err: io.ErrUnexpectedEOF, want: true},
		{name: "transient_conn_reset", err: fmt.Errorf("read tcp: %w", syscall.ECONNRESET), want: true},
		{name: "transient_dns_timeout", err: &net.DNSError{Err: "i/o timeout", Name: "example.com", IsTimeout: true, IsNotFound: false}, want: true},
		{name: "per_attempt_deadline_exceeded", err: context.DeadlineExceeded, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetryableNetError(tc.err); got != tc.want {
				t.Errorf("isRetryableNetError(%v) = %v, want %v", tc.err, got, tc.want)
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
