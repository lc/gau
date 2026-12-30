// Package runner coordinates worker goroutines that execute archive provider jobs.
package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/lc/gau/v2/pkg/providers"
	"github.com/lc/gau/v2/pkg/providers/commoncrawl"
	"github.com/lc/gau/v2/pkg/providers/otx"
	"github.com/lc/gau/v2/pkg/providers/urlscan"
	"github.com/lc/gau/v2/pkg/providers/wayback"
	"github.com/sirupsen/logrus"
)

// Runner manages initialized archive providers and a pool of worker goroutines.
type Runner struct {
	sync.WaitGroup

	Providers []providers.Provider
	threads   uint
}

// Init initializes all requested unique providers. If commoncrawl fails to
// initialize (for example due to a network outage), remaining providers are
// still instantiated and the combined initialization errors are returned.
func (r *Runner) Init(c *providers.Config, providerNames []string, filters providers.Filters) error {
	r.threads = c.Threads
	seen := make(map[string]struct{}, len(providerNames))
	var initErrs []error

	for _, rawName := range providerNames {
		name := strings.ToLower(strings.TrimSpace(rawName))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}

		switch name {
		case urlscan.Name:
			r.Providers = append(r.Providers, urlscan.New(c))
		case otx.Name:
			r.Providers = append(r.Providers, otx.New(c))
		case wayback.Name:
			r.Providers = append(r.Providers, wayback.New(c, filters))
		case commoncrawl.Name:
			cc, err := commoncrawl.New(c, filters)
			if err != nil {
				initErrs = append(initErrs, fmt.Errorf("error instantiating commoncrawl: %w", err))
				continue
			}
			r.Providers = append(r.Providers, cc)
		default:
			initErrs = append(initErrs, fmt.Errorf("unknown provider %q", rawName))
		}
	}

	return errors.Join(initErrs...)
}

// Start spawns the worker pool reading jobs from workChan and emitting URLs to
// results. If Init was given 0 threads, Start falls back to 1 worker to prevent
// deadlocking on workChan.
func (r *Runner) Start(ctx context.Context, workChan chan Work, results chan string) {
	threads := r.threads
	if threads == 0 {
		threads = 1
	}
	for i := uint(0); i < threads; i++ {
		r.Add(1)
		go func() {
			defer r.Done()
			r.worker(ctx, workChan, results)
		}()
	}
}

// Work pairs a single target domain with one archive provider.
type Work struct {
	domain   string
	provider providers.Provider
}

// NewWork constructs a Work item for domain and provider.
func NewWork(domain string, provider providers.Provider) Work {
	return Work{domain: domain, provider: provider}
}

// Do executes the provider fetch for this work item.
func (w *Work) Do(ctx context.Context, results chan string) error {
	return w.provider.Fetch(ctx, w.domain, results)
}

func (r *Runner) worker(ctx context.Context, workChan chan Work, results chan string) {
	for {
		select {
		case <-ctx.Done():
			return
		case work, ok := <-workChan:
			if !ok {
				return
			}
			if err := work.Do(ctx, results); err != nil && !errors.Is(err, context.Canceled) {
				logrus.WithField("provider", work.provider.Name()).Warnf("%s - %v", work.domain, err)
			}
		}
	}
}
