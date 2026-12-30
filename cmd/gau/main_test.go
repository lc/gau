package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lc/gau/v2/pkg/output"
	"github.com/lc/gau/v2/pkg/providers"
)

func writeConfigFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "gau.toml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", p, err)
	}
	return p
}

func TestRun_VersionFlag(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := run(context.Background(), []string{"--version"}, strings.NewReader(""), true, &stdout, &stderr)
	if err != nil {
		t.Fatalf("run(--version) unexpected error: %v", err)
	}
	want := fmt.Sprintf("gau version: %s\n", providers.Version)
	if stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRun_NoArgsInteractiveTTYReturnsUsageError(t *testing.T) {
	cfgPath := writeConfigFile(t, `providers = ["urlscan"]`)
	var stdout, stderr bytes.Buffer

	err := run(context.Background(), []string{"--config", cfgPath}, strings.NewReader(""), true, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "no domains provided") {
		t.Fatalf("run() error = %v, want usage error", err)
	}
}

func TestRun_SkipsEmptyLinesFromStdin(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		_, _ = fmt.Fprint(w, `{"results":[]}`)
	}))
	t.Cleanup(srv.Close)

	cfgPath := writeConfigFile(t, fmt.Sprintf(`
providers = ["urlscan"]
[urlscan]
  host = %q
`, srv.URL))

	var stdout, stderr bytes.Buffer
	stdin := strings.NewReader("\n   \n\t\n")
	if err := run(context.Background(), []string{"--config", cfgPath}, stdin, false, &stdout, &stderr); err != nil {
		t.Fatalf("run() unexpected error: %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("requests = %d, want 0 (blank stdin lines must never be queried)", requests.Load())
	}
}

func TestRun_JSONWithFPAndBlacklistEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"results":[
			{"page":{"domain":"example.com","url":"https://example.com/item?id=1"},"sort":[1]},
			{"page":{"domain":"example.com","url":"https://example.com/item?id=2"},"sort":[2]},
			{"page":{"domain":"example.com","url":"https://example.com/logo.PNG"},"sort":[3]},
			{"page":{"domain":"notexample.com","url":"https://notexample.com/evil"},"sort":[4]}
		],"has_more":false}`)
	}))
	t.Cleanup(srv.Close)

	cfgPath := writeConfigFile(t, fmt.Sprintf(`
providers = ["urlscan"]
[urlscan]
  host = %q
`, srv.URL))

	var stdout, stderr bytes.Buffer
	args := []string{"--config", cfgPath, "--subs", "--fp", "--json", "--blacklist", ".png", "example.com"}
	if err := run(context.Background(), args, strings.NewReader(""), false, &stdout, &stderr); err != nil {
		t.Fatalf("run() unexpected error: %v", err)
	}

	var got []string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if line == "" {
			continue
		}
		var jr output.JSONResult
		if err := json.Unmarshal([]byte(line), &jr); err != nil {
			t.Fatalf("json.Unmarshal(%q): %v", line, err)
		}
		got = append(got, jr.Url)
	}
	want := []string{"https://example.com/item?id=1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type brokenPipeWriter struct {
	err    error
	writes *atomic.Int32
}

func (b brokenPipeWriter) Write([]byte) (int, error) {
	if b.writes != nil {
		b.writes.Add(1)
	}
	return 0, b.err
}

func TestRun_PropagatesWriterErrorAndCancelsWorkers(t *testing.T) {
	// Serve 250 URLs (>10 KiB total) so bufio.Writer (4 KiB buffer) flushes and
	// fails mid-stream while workers are actively sending on the unbuffered
	// results channel.
	var sb strings.Builder
	sb.WriteString(`{"results":[`)
	const urlCount = 250
	for i := 0; i < urlCount; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"page":{"domain":"example.com","url":"https://example.com/resource/item-%04d?page=1"},"sort":[%d]}`, i, i+1)
	}
	sb.WriteString(`],"has_more":true}`)
	payload := sb.String()

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			_, _ = fmt.Fprint(w, payload)
			return
		}
		_, _ = fmt.Fprint(w, `{"results":[]}`)
	}))
	t.Cleanup(srv.Close)

	cfgPath := writeConfigFile(t, fmt.Sprintf(`
providers = ["urlscan"]
[urlscan]
  host = %q
`, srv.URL))

	wantErr := errors.New("write: broken pipe")
	var writes atomic.Int32
	var stderr bytes.Buffer
	err := run(
		context.Background(),
		[]string{"--config", cfgPath, "example.com"},
		strings.NewReader(""),
		false,
		brokenPipeWriter{err: wantErr, writes: &writes},
		&stderr,
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("run() error = %v, want %v", err, wantErr)
	}
	if writes.Load() == 0 {
		t.Fatalf("expected brokenPipeWriter.Write to be called mid-stream, got 0 calls")
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1 (worker should cancel before requesting next page)", requests.Load())
	}
}
