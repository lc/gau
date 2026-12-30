package providers

import (
	"net/url"
	"regexp"
	"strings"
)

// Filters configures server-side status code, MIME type, and date-range
// filters supported by Wayback and Common Crawl CDX APIs.
type Filters struct {
	From              string   `mapstructure:"from" toml:"from"`
	To                string   `mapstructure:"to" toml:"to"`
	MatchStatusCodes  []string `mapstructure:"matchstatuscodes" toml:"matchstatuscodes"`
	MatchMimeTypes    []string `mapstructure:"matchmimetypes" toml:"matchmimetypes"`
	FilterStatusCodes []string `mapstructure:"filterstatuscodes" toml:"filterstatuscodes"`
	FilterMimeTypes   []string `mapstructure:"filtermimetypes" toml:"filtermimetypes"`
}

// GetParameters encodes Filters as CDX query parameters (prefixed with "&"
// when non-empty) for Wayback (forWayback=true) or Common Crawl (false).
// Multiple match values are combined into a single OR regex filter because
// CDX APIs evaluate repeated filter= query parameters with logical AND.
func (f *Filters) GetParameters(forWayback bool) string {
	form := url.Values{}
	if f.From != "" {
		form.Add("from", f.From)
	}
	if f.To != "" {
		form.Add("to", f.To)
	}

	if forWayback {
		addMatchFilter(form, "mimetype", f.MatchMimeTypes, true)
		addMatchFilter(form, "statuscode", f.MatchStatusCodes, true)
		addExcludeFilters(form, "!statuscode:", f.FilterStatusCodes, true)
		addExcludeFilters(form, "!mimetype:", f.FilterMimeTypes, true)
	} else {
		addMatchFilter(form, "status", f.MatchStatusCodes, false)
		addMatchFilter(form, "mime", f.MatchMimeTypes, false)
		addExcludeFilters(form, "!=status:", f.FilterStatusCodes, false)
		addExcludeFilters(form, "!=mime:", f.FilterMimeTypes, false)
	}

	params := form.Encode()
	if params != "" {
		return "&" + params
	}
	return ""
}

func addMatchFilter(form url.Values, field string, values []string, forWayback bool) {
	if len(values) == 0 {
		return
	}
	if len(values) == 1 {
		v := values[0]
		if forWayback {
			v = regexp.QuoteMeta(v)
		}
		form.Add("filter", field+":"+v)
		return
	}

	escaped := make([]string, len(values))
	for i, v := range values {
		escaped[i] = regexp.QuoteMeta(v)
	}
	pattern := strings.Join(escaped, "|")
	if forWayback {
		form.Add("filter", field+":("+pattern+")")
		return
	}
	// Common Crawl pywb CDX uses "~field:regex" for regex matching.
	form.Add("filter", "~"+field+":^("+pattern+")$")
}

func addExcludeFilters(form url.Values, prefix string, values []string, quoteRegex bool) {
	for _, v := range values {
		if quoteRegex {
			v = regexp.QuoteMeta(v)
		}
		form.Add("filter", prefix+v)
	}
}
