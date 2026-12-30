// Command gau fetches known URLs for target domains from AlienVault OTX,
// the Wayback Machine, Common Crawl, and URLScan.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/lc/gau/v2/pkg/output"
	"github.com/lc/gau/v2/pkg/providers"
	"github.com/lc/gau/v2/runner"
	"github.com/lc/gau/v2/runner/flags"
	"github.com/lynxsecurity/pflag"
	log "github.com/sirupsen/logrus"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, os.Args[1:], os.Stdin, isCharDevice(os.Stdin), os.Stdout, os.Stderr); err != nil {
		log.Fatal(err)
	}
}

func isCharDevice(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func run(ctx context.Context, args []string, stdin io.Reader, stdinIsTTY bool, stdout, stderr io.Writer) error {
	log.SetOutput(stderr)

	opts, err := flags.NewFromArgs(args, pflag.ContinueOnError)
	if err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}
		return err
	}

	cfg, err := opts.ReadInConfig()
	if cfg.Version {
		_, err = fmt.Fprintf(stdout, "gau version: %s\n", providers.Version)
		return err
	}
	if err != nil {
		log.Warnf("error reading config: %v", err)
	}

	config, err := cfg.ProviderConfig()
	if err != nil {
		return err
	}

	domains := opts.Args()
	if len(domains) == 0 && stdinIsTTY {
		return errors.New("no domains provided: pass domain arguments or pipe domains via stdin (run `gau -h` for help)")
	}

	gau := new(runner.Runner)
	if err = gau.Init(config, cfg.Providers, cfg.Filters); err != nil {
		log.Warn(err)
	}
	if len(gau.Providers) == 0 {
		return errors.New("no providers initialized")
	}

	out := stdout
	var outFile *os.File
	if config.Output != "" {
		outFile, err = os.OpenFile(config.Output, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return fmt.Errorf("could not open output file: %w", err)
		}
		out = outFile
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make(chan string)
	writeErrCh := make(chan error, 1)
	go func(w io.Writer, asJSON bool) {
		var wErr error
		if asJSON {
			wErr = output.WriteURLsJSON(w, results, config.Blacklist, config.RemoveParameters)
		} else {
			wErr = output.WriteURLs(w, results, config.Blacklist, config.RemoveParameters)
		}
		if wErr != nil {
			// Cancel workers so any blocked results<- sends unblock immediately.
			cancel()
		}
		writeErrCh <- wErr
	}(out, config.JSON)

	workChan := make(chan runner.Work)
	gau.Start(runCtx, workChan, results)

	enqueue := func(raw string) bool {
		domain := strings.TrimSpace(raw)
		if domain == "" {
			return true
		}
		for _, provider := range gau.Providers {
			select {
			case workChan <- runner.NewWork(domain, provider):
			case <-runCtx.Done():
				return false
			}
		}
		return true
	}

	var scanErr error
	if len(domains) > 0 {
		for _, domain := range domains {
			if !enqueue(domain) {
				break
			}
		}
	} else {
		sc := bufio.NewScanner(stdin)
		for sc.Scan() {
			if !enqueue(sc.Text()) {
				break
			}
		}
		scanErr = sc.Err()
	}
	close(workChan)

	gau.Wait()
	close(results)
	writeErr := <-writeErrCh

	var closeErr error
	if outFile != nil {
		closeErr = outFile.Close()
	}

	return errors.Join(scanErr, writeErr, closeErr)
}
