// Package httpclient performs HTTP GET requests with context cancellation,
// per-attempt timeouts, and retry backoff for archive providers.
package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrNilResponse is returned when the HTTP transport yields a nil response.
	ErrNilResponse = errors.New("unexpected nil response")
	// ErrNon200Response is matched via errors.Is for non-200, non-400 status codes.
	ErrNon200Response = errors.New("API responded with non-200 status code")
	// ErrBadRequest is matched via errors.Is for HTTP 400 responses.
	ErrBadRequest = errors.New("API responded with 400 status code")
)

const (
	// maxRetryDelay bounds backoff and Retry-After waits so a single retry
	// cannot stall a CLI run indefinitely.
	maxRetryDelay = 30 * time.Second
	// maxDrainBytes bounds how much of a non-200 body we discard to reuse
	// keep-alive connections without reading unbounded error payloads.
	maxDrainBytes = 64 << 10
)

// baseRetryDelay is package-private so tests can override retry timing.
var baseRetryDelay = time.Second

// Header represents a single HTTP request header key-value pair.
type Header struct {
	Key   string
	Value string
}

// StatusError records an unexpected non-200 HTTP response and any server-supplied
// Retry-After delay.
type StatusError struct {
	StatusCode int
	RetryAfter time.Duration
}

// Error formats the HTTP status code for logging and caller diagnostics.
func (e *StatusError) Error() string {
	return fmt.Sprintf("API responded with status code %d", e.StatusCode)
}

// Unwrap maps HTTP 400 to ErrBadRequest and all other status codes to
// ErrNon200Response so callers can check sentinel errors with errors.Is.
func (e *StatusError) Unwrap() error {
	if e.StatusCode == http.StatusBadRequest {
		return ErrBadRequest
	}
	return ErrNon200Response
}

// MakeRequest performs an HTTP GET request to rawURL with up to maxRetries
// retries on retryable failures (transient network/timeout errors, 408, 429,
// and 5xx). Non-retryable 4xx responses and permanent network/TLS errors
// (ECONNREFUSED, DNS not-found, and TLS verification/protocol failures) fail
// immediately without retrying. A positive timeout bounds each individual
// attempt; a zero timeout relies on ctx. Caller-supplied headers override the
// default User-Agent and Accept headers.
func MakeRequest(ctx context.Context, c *http.Client, rawURL string, maxRetries uint, timeout time.Duration, headers ...Header) ([]byte, error) {
	if c == nil {
		c = http.DefaultClient
	}

	var lastErr error
	for attempt := uint(0); ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		body, retryAfter, retryable, err := doReq(ctx, c, rawURL, timeout, headers)
		if err == nil {
			return body, nil
		}
		lastErr = err

		if !retryable || attempt >= maxRetries {
			return nil, lastErr
		}

		delay := retryDelay(attempt, retryAfter)
		if err := sleepWithContext(ctx, delay); err != nil {
			return nil, err
		}
	}
}

func doReq(ctx context.Context, c *http.Client, rawURL string, timeout time.Duration, headers []Header) ([]byte, time.Duration, bool, error) {
	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, false, err
	}
	req.Header.Set("User-Agent", getUserAgent())
	req.Header.Set("Accept", "*/*")
	for _, header := range headers {
		if header.Key != "" {
			req.Header.Set(header.Key, header.Value)
		}
	}

	resp, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, false, ctx.Err()
		}
		return nil, 0, isRetryableNetError(err), err
	}
	if resp == nil {
		return nil, 0, true, ErrNilResponse
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxDrainBytes))
		retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
		statusErr := &StatusError{
			StatusCode: resp.StatusCode,
			RetryAfter: retryAfter,
		}
		return nil, retryAfter, isRetryableStatus(resp.StatusCode), statusErr
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, false, ctx.Err()
		}
		return nil, 0, true, err
	}
	return body, 0, false, nil
}

func isRetryableStatus(code int) bool {
	return code == http.StatusRequestTimeout || code == http.StatusTooManyRequests || code >= http.StatusInternalServerError
}

// isRetryableNetError reports whether a non-context transport error from
// http.Client.Do is transient and worth retrying. Permanent connection, DNS
// not-found, and TLS verification/protocol errors return false so callers fail
// fast instead of sleeping through retry backoff against dead or misconfigured
// hosts.
func isRetryableNetError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return false
	}
	var unknownAuthErr x509.UnknownAuthorityError
	var certInvalidErr x509.CertificateInvalidError
	var hostnameErr x509.HostnameError
	var recordHeaderErr tls.RecordHeaderError
	if errors.As(err, &unknownAuthErr) ||
		errors.As(err, &certInvalidErr) ||
		errors.As(err, &hostnameErr) ||
		errors.As(err, &recordHeaderErr) {
		return false
	}
	return true
}

func retryDelay(attempt uint, retryAfter time.Duration) time.Duration {
	shift := attempt
	if shift > 5 {
		shift = 5
	}
	backoff := baseRetryDelay << shift
	if backoff > maxRetryDelay {
		backoff = maxRetryDelay
	}
	// Add up to 50% jitter to spread retries when multiple workers hit a rate limit.
	if half := backoff / 2; half > 0 {
		backoff += time.Duration(rand.Int63n(int64(half)))
	}
	if backoff > maxRetryDelay {
		backoff = maxRetryDelay
	}
	if retryAfter > backoff {
		if retryAfter > maxRetryDelay {
			return maxRetryDelay
		}
		return retryAfter
	}
	return backoff
}

func parseRetryAfter(raw string, now time.Time) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if secs, err := strconv.Atoi(raw); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(raw); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func getUserAgent() string {
	payload := []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:133.0) Gecko/20100101 Firefox/133.0",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15",
		"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0",
	}

	return payload[rand.Intn(len(payload))]
}
