// Package providers defines shared contracts, configuration, and scope helpers
// implemented by archive URL providers.
package providers

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strings"

	mapset "github.com/deckarep/golang-set/v2"
)

// Version is the current gau release version reported by --version.
const Version = `2.2.4`

// Provider is a generic interface for all archive fetchers.
type Provider interface {
	Fetch(ctx context.Context, domain string, results chan string) error
	Name() string
}

// URLScan holds optional host and API key settings for the URLScan provider.
type URLScan struct {
	Host   string
	APIKey string
}

// OTX holds optional host and API key settings for the AlienVault OTX provider.
type OTX struct {
	Host   string
	APIKey string
}

// Config holds shared runtime settings passed to each provider.
// Timeout is specified in seconds; a zero value means no per-request deadline
// beyond the caller's context.
type Config struct {
	Threads           uint
	Timeout           uint
	MaxRetries        uint
	IncludeSubdomains bool
	RemoveParameters  bool
	Insecure          bool
	Client            *http.Client
	Providers         []string
	Blacklist         mapset.Set[string]
	Output            string
	JSON              bool
	URLScan           URLScan
	OTX               OTX
}

// InScope reports whether resultHost matches targetDomain or, when
// includeSubdomains is true, is a strict subdomain of targetDomain
// (matching "." + targetDomain). Comparisons are case-insensitive and ignore
// trailing DNS dots.
func InScope(resultHost, targetDomain string, includeSubdomains bool) bool {
	resultHost = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(resultHost)), ".")
	targetDomain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(targetDomain)), ".")
	if resultHost == "" || targetDomain == "" {
		return false
	}
	if resultHost == targetDomain {
		return true
	}
	return includeSubdomains && strings.HasSuffix(resultHost, "."+targetDomain)
}

// NormalizeBaseURL returns raw (or fallback when raw is blank) trimmed of
// whitespace and guaranteed to end with a single "/".
func NormalizeBaseURL(raw, fallback string) string {
	base := strings.TrimSpace(raw)
	if base == "" {
		base = strings.TrimSpace(fallback)
	}
	return strings.TrimRight(base, "/") + "/"
}

// NormalizeDomain trims whitespace, lowercases, strips any URL scheme,
// userinfo, port, path, query, or fragment, and removes trailing DNS dots. It
// returns an empty string if no host remains.
func NormalizeDomain(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if net.ParseIP(s) != nil {
		return strings.ToLower(s)
	}
	toParse := s
	if !strings.Contains(s, "://") {
		toParse = "http://" + s
	}
	if u, err := url.Parse(toParse); err == nil {
		return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(u.Hostname())), ".")
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndex(s, "@"); idx >= 0 {
		s = s[idx+1:]
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}
