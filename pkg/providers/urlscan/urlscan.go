// Package urlscan fetches archived URLs from the urlscan.io search API.
package urlscan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
	"github.com/sirupsen/logrus"
)

const (
	// Name is the provider identifier used in flags, config, and logs.
	Name           = "urlscan"
	defaultBaseURL = "https://urlscan.io/"
	pageSize       = 100
)

var _ providers.Provider = (*Client)(nil)

// Client holds configuration and the normalized base URL for urlscan queries.
type Client struct {
	config  *providers.Config
	baseURL string
}

// New constructs a urlscan provider client using c.URLScan.Host when set or
// https://urlscan.io/ by default.
func New(c *providers.Config) *Client {
	return &Client{
		config:  c,
		baseURL: providers.NormalizeBaseURL(c.URLScan.Host, defaultBaseURL),
	}
}

// Name returns the provider identifier ("urlscan").
func (c *Client) Name() string {
	return Name
}

// Fetch retrieves archived URLs for domain from urlscan.io using search_after
// cursor pagination. It stops when a page is empty, smaller than pageSize, or
// yields no advancing cursor (rather than stopping on has_more, which urlscan
// sets to false whenever total hits are below 10,000).
func (c *Client) Fetch(ctx context.Context, domain string, results chan string) error {
	target := providers.NormalizeDomain(domain)
	if target == "" {
		return nil
	}

	var searchAfter string
	var headers []httpclient.Header
	if c.config.URLScan.APIKey != "" {
		headers = append(headers, httpclient.Header{
			Key:   "API-Key",
			Value: c.config.URLScan.APIKey,
		})
	}

	for page := uint(0); ; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		logrus.WithFields(logrus.Fields{"provider": Name, "page": page}).Infof("fetching %s", target)
		apiURL := c.formatURL(target, searchAfter)
		resp, err := httpclient.MakeRequest(ctx, c.config.Client, apiURL, c.config.MaxRetries, time.Duration(c.config.Timeout)*time.Second, headers...)
		if err != nil {
			var statusErr *httpclient.StatusError
			if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusTooManyRequests {
				logrus.WithField("provider", Name).Warnf("urlscan responded with 429, probably being rate limited")
				return nil
			}
			return fmt.Errorf("failed to fetch urlscan: %w", err)
		}

		var result apiResponse
		decoder := json.NewDecoder(bytes.NewReader(resp))
		decoder.UseNumber()
		if err = decoder.Decode(&result); err != nil {
			return fmt.Errorf("failed to decode urlscan result: %w", err)
		}

		total := len(result.Results)
		if total == 0 {
			return nil
		}

		for _, res := range result.Results {
			if !providers.InScope(res.Page.Domain, target, c.config.IncludeSubdomains) {
				continue
			}
			select {
			case results <- res.Page.URL:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		if total < pageSize {
			return nil
		}

		sortParam := parseSort(result.Results[total-1].Sort)
		if sortParam == "" || sortParam == searchAfter {
			return nil
		}
		searchAfter = sortParam
	}
}

func (c *Client) formatURL(domain string, after string) string {
	params := url.Values{}
	params.Set("q", "domain:"+domain)
	params.Set("size", strconv.Itoa(pageSize))
	if after != "" {
		params.Set("search_after", after)
	}
	return c.baseURL + "api/v1/search/?" + params.Encode()
}
