// Package otx fetches archived URLs from AlienVault's Open Threat Exchange API.
package otx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/bobesa/go-domain-util/domainutil"
	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
	"github.com/sirupsen/logrus"
)

const (
	// Name is the provider identifier used in flags, config, and logs.
	Name           = "otx"
	defaultBaseURL = "https://otx.alienvault.com/"
)

// Client holds configuration and the normalized base URL for OTX queries.
type Client struct {
	config  *providers.Config
	baseURL string
}

var _ providers.Provider = (*Client)(nil)

// New constructs an OTX provider client using c.OTX.Host when set or
// https://otx.alienvault.com/ by default.
func New(c *providers.Config) *Client {
	return &Client{
		config:  c,
		baseURL: providers.NormalizeBaseURL(c.OTX.Host, defaultBaseURL),
	}
}

type otxResult struct {
	HasNext    bool `json:"has_next"`
	ActualSize int  `json:"actual_size"`
	URLList    []struct {
		Domain   string `json:"domain"`
		URL      string `json:"url"`
		Hostname string `json:"hostname"`
		HTTPCode int    `json:"httpcode"`
		PageNum  int    `json:"page_num"`
		FullSize int    `json:"full_size"`
		Paged    bool   `json:"paged"`
	} `json:"url_list"`
}

// Name returns the provider identifier ("otx").
func (c *Client) Name() string {
	return Name
}

// Fetch retrieves archived URLs for domain from AlienVault OTX and filters
// returned entries with providers.InScope so --subs semantics are strictly
// enforced for both apex domains and subdomains. When OTX responds with HTTP
// 403 and no API key is configured, the returned error includes a hint to set
// [otx] apikey in ~/.gau.toml while still wrapping the underlying StatusError.
func (c *Client) Fetch(ctx context.Context, domain string, results chan string) error {
	target := providers.NormalizeDomain(domain)
	if target == "" {
		return nil
	}

	var headers []httpclient.Header
	if c.config.OTX.APIKey != "" {
		headers = append(headers, httpclient.Header{
			Key:   "X-OTX-API-KEY",
			Value: c.config.OTX.APIKey,
		})
	}

	for page := uint(1); ; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		logrus.WithFields(logrus.Fields{"provider": Name, "page": page}).Infof("fetching %s", target)
		apiURL := c.formatURL(target, page)
		resp, err := httpclient.MakeRequest(ctx, c.config.Client, apiURL, c.config.MaxRetries, time.Duration(c.config.Timeout)*time.Second, headers...)
		if err != nil {
			var statusErr *httpclient.StatusError
			if errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusForbidden && c.config.OTX.APIKey == "" {
				return fmt.Errorf("failed to fetch alienvault(%d): authentication required (configure [otx] apikey in ~/.gau.toml): %w", page, err)
			}
			return fmt.Errorf("failed to fetch alienvault(%d): %w", page, err)
		}

		var result otxResult
		if err := json.Unmarshal(resp, &result); err != nil {
			return fmt.Errorf("failed to decode otx results for page %d: %w", page, err)
		}

		if len(result.URLList) == 0 {
			return nil
		}

		for _, entry := range result.URLList {
			host := entry.Hostname
			if host == "" {
				if u, err := url.Parse(entry.URL); err == nil {
					host = u.Hostname()
				}
			}
			if !providers.InScope(host, target, c.config.IncludeSubdomains) {
				continue
			}

			select {
			case results <- entry.URL:
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		if !result.HasNext {
			return nil
		}
	}
}

func (c *Client) formatURL(domain string, page uint) string {
	queryDomain := domain
	category := "hostname"
	if !domainutil.HasSubdomain(domain) {
		category = "domain"
	} else if c.config.IncludeSubdomains {
		if apex := domainutil.Domain(domain); apex != "" {
			queryDomain = apex
			category = "domain"
		}
	}

	return fmt.Sprintf("%sapi/v1/indicators/%s/%s/url_list?limit=100&page=%d", c.baseURL, category, url.PathEscape(queryDomain), page)
}
