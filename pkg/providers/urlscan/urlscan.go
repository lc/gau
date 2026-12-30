package urlscan

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	jsoniter "github.com/json-iterator/go"
	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
	"github.com/sirupsen/logrus"
)

const (
	Name = "urlscan"
)

type Client struct {
	config *providers.Config
}

func New(c *providers.Config) *Client {
	if c.URLScan.Host != "" {
		setBaseURL(c.URLScan.Host)
	}

	return &Client{config: c}
}

func (c *Client) Name() string {
	return Name
}

func (c *Client) Fetch(ctx context.Context, domain string, results chan string) error {
	var searchAfter string
	var header httpclient.Header

	if c.config.URLScan.APIKey != "" {
		header.Key = "API-Key"
		header.Value = c.config.URLScan.APIKey
	}

	for page := uint(0); ; page++ {
		select {
		case <-ctx.Done():
			return nil
		default:
			logrus.WithFields(logrus.Fields{"provider": Name, "page": page}).Infof("fetching %s", domain)
			apiURL := c.formatURL(domain, searchAfter)
			resp, err := httpclient.MakeRequest(c.config.Client, apiURL, c.config.MaxRetries, c.config.Timeout, header)
			if err != nil {
				return fmt.Errorf("failed to fetch urlscan: %s", err)
			}
			var result apiResponse
			decoder := jsoniter.NewDecoder(bytes.NewReader(resp))
			decoder.UseNumber()
			if err = decoder.Decode(&result); err != nil {
				return fmt.Errorf("failed to decode urlscan result:  %s", err)
			}
			// rate limited
			if result.Status == 429 {
				logrus.WithField("provider", "urlscan").Warnf("urlscan responded with 429, probably being rate limited")
				return nil
			}

			total := len(result.Results)
			if total == 0 {
				// An empty page has no sort value for the next page,
				// so asking again would repeat the same request.
				return nil
			}
			for i, res := range result.Results {
				if inScope(res.Page.Domain, domain, c.config.IncludeSubdomains) {
					results <- res.Page.URL
				}

				if i == total-1 {
					sortParam := parseSort(res.Sort)
					if sortParam == "" || sortParam == searchAfter {
						return nil
					}
					searchAfter = sortParam
				}
			}

			if !result.HasMore {
				return nil
			}
		}
	}
}

func (c *Client) formatURL(domain string, after string) string {
	if after != "" {
		after = "&search_after=" + after
	}

	return fmt.Sprintf(_BaseURL+"api/v1/search/?q=domain:%s&size=100", domain) + after
}

func setBaseURL(baseURL string) {
	_BaseURL = baseURL
}

// inScope reports whether resultDomain is domain itself, or a subdomain of
// it when subdomains are included. A plain suffix check would also match
// notexample.com for example.com.
func inScope(resultDomain, domain string, includeSubdomains bool) bool {
	resultDomain = strings.TrimSuffix(strings.ToLower(resultDomain), ".")
	domain = strings.TrimSuffix(strings.ToLower(domain), ".")
	if resultDomain == domain {
		return true
	}
	return includeSubdomains && strings.HasSuffix(resultDomain, "."+domain)
}
