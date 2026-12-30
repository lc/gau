package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	mapset "github.com/deckarep/golang-set/v2"
)

func TestWriteURLs_And_WriteURLsJSON_Parity(t *testing.T) {
	input := []string{
		"https://example.com/page?a=1",
		"https://Example.COM/page?a=2",
		"https://example.com/logo.PNG",
		"https://example.com/photo.jpg?size=large",
		"https://example.com/api/v1?x=1",
		"http://[::1]:badport",
	}
	want := []string{
		"https://example.com/page?a=1",
		"https://example.com/api/v1?x=1",
	}

	blacklist := mapset.NewThreadUnsafeSet("png", "jpg")

	t.Run("plain_text", func(t *testing.T) {
		ch := make(chan string, len(input))
		for _, u := range input {
			ch <- u
		}
		close(ch)

		var buf bytes.Buffer
		if err := WriteURLs(&buf, ch, blacklist, true); err != nil {
			t.Fatalf("WriteURLs() unexpected error: %v", err)
		}
		got := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WriteURLs() = %v, want %v", got, want)
		}
	})

	t.Run("json_honors_fp_and_blacklist", func(t *testing.T) {
		ch := make(chan string, len(input))
		for _, u := range input {
			ch <- u
		}
		close(ch)

		var buf bytes.Buffer
		if err := WriteURLsJSON(&buf, ch, blacklist, true); err != nil {
			t.Fatalf("WriteURLsJSON() unexpected error: %v", err)
		}

		var got []string
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			var jr JSONResult
			if err := json.Unmarshal([]byte(line), &jr); err != nil {
				t.Fatalf("json.Unmarshal(%q): %v", line, err)
			}
			got = append(got, jr.Url)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("WriteURLsJSON() = %v, want %v", got, want)
		}
	})
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

func TestWriters_ReturnWriteError(t *testing.T) {
	wantErr := errors.New("broken pipe")

	t.Run("WriteURLs", func(t *testing.T) {
		ch := make(chan string, 1)
		ch <- "https://example.com/a"
		close(ch)
		if err := WriteURLs(failingWriter{err: wantErr}, ch, nil, false); !errors.Is(err, wantErr) {
			t.Fatalf("WriteURLs() error = %v, want %v", err, wantErr)
		}
	})

	t.Run("WriteURLsJSON", func(t *testing.T) {
		ch := make(chan string, 1)
		ch <- "https://example.com/a"
		close(ch)
		if err := WriteURLsJSON(failingWriter{err: wantErr}, ch, nil, false); !errors.Is(err, wantErr) {
			t.Fatalf("WriteURLsJSON() error = %v, want %v", err, wantErr)
		}
	})
}
