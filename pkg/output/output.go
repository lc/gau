// Package output filters and writes fetched URLs in plain-text or JSON-lines format.
package output

import (
	"bufio"
	"encoding/json"
	"io"
	"net/url"
	"path"
	"strings"

	mapset "github.com/deckarep/golang-set/v2"
)

// JSONResult represents a single URL record emitted by WriteURLsJSON.
type JSONResult struct {
	Url string `json:"url"`
}

// WriteURLs filters URLs from results against blacklistMap and optional
// endpoint parameter deduplication (removeParameters) and writes each surviving
// URL followed by a newline to writer.
func WriteURLs(writer io.Writer, results <-chan string, blacklistMap mapset.Set[string], removeParameters bool) error {
	bw := bufio.NewWriter(writer)
	seen := make(map[string]struct{})

	for result := range results {
		if shouldSkip(result, blacklistMap, seen, removeParameters) {
			continue
		}
		if _, err := bw.WriteString(result); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// WriteURLsJSON filters URLs from results using the same blacklist and
// removeParameters rules as WriteURLs and writes each surviving URL as a JSON
// object line to writer without HTML-escaping characters such as '&'.
func WriteURLsJSON(writer io.Writer, results <-chan string, blacklistMap mapset.Set[string], removeParameters bool) error {
	bw := bufio.NewWriter(writer)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	seen := make(map[string]struct{})
	var jr JSONResult

	for result := range results {
		if shouldSkip(result, blacklistMap, seen, removeParameters) {
			continue
		}
		jr.Url = result
		if err := enc.Encode(jr); err != nil {
			return err
		}
	}
	return bw.Flush()
}

func shouldSkip(rawURL string, blacklistMap mapset.Set[string], seen map[string]struct{}, removeParameters bool) bool {
	if strings.TrimSpace(rawURL) == "" {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return true
	}

	ext := strings.TrimPrefix(strings.ToLower(path.Ext(u.Path)), ".")
	if ext != "" && blacklistMap != nil && blacklistMap.Contains(ext) {
		return true
	}

	if removeParameters {
		key := strings.ToLower(u.Host) + u.Path
		if _, exists := seen[key]; exists {
			return true
		}
		seen[key] = struct{}{}
	}
	return false
}
