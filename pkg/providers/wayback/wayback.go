// Package wayback fetches archived URLs from the Internet Archive Wayback CDX API.
package wayback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
	"github.com/sirupsen/logrus"
)

const (
	// Name is the provider identifier used in flags, config, and logs.
	Name           = "wayback"
	defaultBaseURL = "https://web.archive.org/"
)

// verify interface compliance
var _ providers.Provider = (*Client)(nil)

// Client holds Wayback filter rules and shared provider configuration.
type Client struct {
	filters providers.Filters
	config  *providers.Config
	baseURL string
}

// New constructs a Wayback provider client using the default Wayback endpoint.
func New(config *providers.Config, filters providers.Filters) *Client {
	return newWithBaseURL(config, filters, defaultBaseURL)
}

func newWithBaseURL(config *providers.Config, filters providers.Filters, baseURL string) *Client {
	return &Client{
		filters: filters,
		config:  config,
		baseURL: providers.NormalizeBaseURL(baseURL, defaultBaseURL),
	}
}

// Name returns the provider identifier ("wayback").
func (c *Client) Name() string {
	return Name
}

// waybackResult holds the JSON 2D array response from the Wayback CDX API.
type waybackResult [][]string

// Fetch retrieves archived URLs for domain across paginated Wayback CDX
// responses and sends each URL to results until exhaustion or ctx cancellation.
func (c *Client) Fetch(ctx context.Context, domain string, results chan string) error {
	target := providers.NormalizeDomain(domain)
	if target == "" {
		return nil
	}

	for page := uint(0); ; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		logrus.WithFields(logrus.Fields{"provider": Name, "page": page}).Infof("fetching %s", target)
		apiURL := c.formatURL(target, page)

		resp, err := httpclient.MakeRequest(ctx, c.config.Client, apiURL, c.config.MaxRetries, time.Duration(c.config.Timeout)*time.Second)
		if err != nil {
			// Wayback signals out-of-range pagination with HTTP 400 on page > 0;
			// a 400 on page 0 indicates an invalid query or filter.
			if page > 0 && errors.Is(err, httpclient.ErrBadRequest) {
				return nil
			}
			return fmt.Errorf("failed to fetch wayback results page %d: %w", page, err)
		}

		var result waybackResult
		if err = json.Unmarshal(resp, &result); err != nil {
			return fmt.Errorf("failed to decode wayback results for page %d: %w", page, err)
		}

		// Empty array or header-only response ([["original"]]) means no more results.
		if len(result) <= 1 {
			return nil
		}

		for _, entry := range result[1:] {
			if len(entry) == 0 {
				continue
			}
			select {
			case results <- entry[0]:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (c *Client) formatURL(domain string, page uint) string {
	pattern := url.QueryEscape(domain) + "/*"
	if c.config.IncludeSubdomains {
		pattern = "*." + pattern
	}
	filterParams := c.filters.GetParameters(true)
	return fmt.Sprintf(
		"%scdx/search/cdx?url=%s&output=json&collapse=urlkey&fl=original&pageSize=100&page=%d",
		c.baseURL, pattern, page,
	) + filterParams
}
