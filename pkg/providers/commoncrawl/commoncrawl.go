// Package commoncrawl fetches archived URLs from the latest Common Crawl CDX index.
package commoncrawl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sync"
	"time"

	"github.com/lc/gau/v2/pkg/httpclient"
	"github.com/lc/gau/v2/pkg/providers"
	"github.com/sirupsen/logrus"
)

const (
	// Name is the provider identifier used in flags, config, and logs.
	Name            = "commoncrawl"
	defaultIndexURL = "https://index.commoncrawl.org/collinfo.json"
)

// verify interface compliance
var _ providers.Provider = (*Client)(nil)

// Client holds Common Crawl filter rules, configuration, and lazily resolved
// CDX API endpoint state. Client is safe for concurrent Fetch calls; the first
// Fetch discovers the latest CDX index via singleflight and caches the result.
type Client struct {
	filters  providers.Filters
	config   *providers.Config
	indexURL string

	mu        sync.Mutex
	apiURL    string
	initErr   error
	resolving chan struct{} // non-nil while an in-flight discovery request is active; closed on completion
}

// New returns a Client configured to lazily discover the latest Common Crawl
// CDX index over HTTPS on its first Fetch call. New performs no network I/O
// and always returns a nil error (kept for backward compatibility).
func New(c *providers.Config, filters providers.Filters) (*Client, error) {
	return newWithIndexURL(c, filters, defaultIndexURL), nil
}

func newWithIndexURL(c *providers.Config, filters providers.Filters, indexURL string) *Client {
	return &Client{
		config:   c,
		filters:  filters,
		indexURL: indexURL,
	}
}

// Name returns the provider identifier ("commoncrawl").
func (c *Client) Name() string {
	return Name
}

// Fetch lazily resolves the latest Common Crawl CDX index (if not yet cached),
// retrieves archived URLs for domain across all pages, and sends them to
// results. It decodes NDJSON via json.NewDecoder so records exceeding
// bufio.Scanner's 64 KiB token limit are never silently truncated.
func (c *Client) Fetch(ctx context.Context, domain string, results chan string) error {
	target := providers.NormalizeDomain(domain)
	if target == "" {
		return nil
	}

	apiURL, err := c.resolveAPIURL(ctx)
	if err != nil {
		return err
	}

	p, err := c.getPagination(ctx, apiURL, target)
	if err != nil {
		return err
	}
	if p.Pages == 0 {
		logrus.WithFields(logrus.Fields{"provider": Name}).Infof("no results for %s", target)
		return nil
	}

	for page := uint(0); page < p.Pages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}

		logrus.WithFields(logrus.Fields{"provider": Name, "page": page}).Infof("fetching %s", target)
		reqURL := c.formatURL(apiURL, target, page)
		resp, err := httpclient.MakeRequest(ctx, c.config.Client, reqURL, c.config.MaxRetries, time.Duration(c.config.Timeout)*time.Second)
		if err != nil {
			return fmt.Errorf("failed to fetch commoncrawl(%d): %w", page, err)
		}

		dec := json.NewDecoder(bytes.NewReader(resp))
		for {
			var res apiResponse
			if err := dec.Decode(&res); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return fmt.Errorf("failed to decode commoncrawl result: %w", err)
			}
			if res.Error != "" {
				return fmt.Errorf("received an error from commoncrawl: %s", res.Error)
			}

			select {
			case results <- res.URL:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

func (c *Client) resolveAPIURL(ctx context.Context) (string, error) {
	for {
		c.mu.Lock()
		if c.apiURL != "" {
			u := c.apiURL
			c.mu.Unlock()
			return u, nil
		}
		if c.initErr != nil {
			err := c.initErr
			c.mu.Unlock()
			return "", err
		}
		if waitCh := c.resolving; waitCh != nil {
			c.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return "", err
		}

		done := make(chan struct{})
		c.resolving = done
		c.mu.Unlock()

		return c.runDiscovery(ctx, done)
	}
}

func (c *Client) runDiscovery(ctx context.Context, done chan struct{}) (apiURL string, err error) {
	defer func() {
		c.mu.Lock()
		if err == nil && apiURL != "" {
			c.apiURL = apiURL
		} else if err != nil && ctx.Err() == nil {
			// Cache non-cancellation failures so subsequent domains do not
			// repeatedly hammer an unreachable collinfo.json endpoint.
			c.initErr = err
		}
		c.resolving = nil
		close(done)
		c.mu.Unlock()
	}()

	return c.fetchIndexURL(ctx)
}

func (c *Client) fetchIndexURL(ctx context.Context) (string, error) {
	// collinfo.json runs once per run; capping discovery retries prevents a dead
	// index.commoncrawl.org returning EOF/timeout from stalling gau.Wait() for
	// minutes when users configure high retries (e.g. 15) for page fetches.
	discoveryRetries := min(c.config.MaxRetries, uint(2))
	resp, err := httpclient.MakeRequest(ctx, c.config.Client, c.indexURL, discoveryRetries, time.Duration(c.config.Timeout)*time.Second)
	if err != nil {
		return "", err
	}

	var r apiResult
	if err = json.Unmarshal(resp, &r); err != nil {
		return "", err
	}

	if len(r) == 0 || r[0].API == "" {
		return "", errors.New("failed to grab latest commoncrawl index")
	}

	return r[0].API, nil
}

func (c *Client) formatURL(apiURL, domain string, page uint) string {
	pattern := url.QueryEscape(domain) + "/*"
	if c.config.IncludeSubdomains {
		pattern = "*." + pattern
	}

	filterParams := c.filters.GetParameters(false)
	return fmt.Sprintf("%s?url=%s&output=json&fl=url&page=%d", apiURL, pattern, page) + filterParams
}

func (c *Client) getPagination(ctx context.Context, apiURL, domain string) (r paginationResult, err error) {
	pageURL := fmt.Sprintf("%s&showNumPages=true", c.formatURL(apiURL, domain, 0))
	resp, err := httpclient.MakeRequest(ctx, c.config.Client, pageURL, c.config.MaxRetries, time.Duration(c.config.Timeout)*time.Second)
	if err != nil {
		return r, err
	}

	err = json.Unmarshal(resp, &r)
	return r, err
}
