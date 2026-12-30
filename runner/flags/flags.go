// Package flags parses CLI flags and TOML configuration files into provider settings.
package flags

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	mapset "github.com/deckarep/golang-set/v2"
	"github.com/lc/gau/v2/pkg/providers"
	log "github.com/sirupsen/logrus"
	"github.com/spf13/pflag"
	"golang.org/x/net/proxy"
)

// URLScanConfig holds URLScan-specific settings from .gau.toml.
type URLScanConfig struct {
	Host   string `mapstructure:"host" toml:"host"`
	APIKey string `mapstructure:"apikey" toml:"apikey"`
}

// OTXConfig holds AlienVault OTX settings from .gau.toml.
type OTXConfig struct {
	Host   string `mapstructure:"host" toml:"host"`
	APIKey string `mapstructure:"apikey" toml:"apikey"`
}

// Config holds merged default, TOML, and CLI configuration values.
type Config struct {
	Filters           providers.Filters `mapstructure:"filters" toml:"filters"`
	Proxy             string            `mapstructure:"proxy" toml:"proxy"`
	Threads           uint              `mapstructure:"threads" toml:"threads"`
	Timeout           uint              `mapstructure:"timeout" toml:"timeout"`
	Verbose           bool              `mapstructure:"verbose" toml:"verbose"`
	MaxRetries        uint              `mapstructure:"retries" toml:"retries"`
	IncludeSubdomains bool              `mapstructure:"subdomains" toml:"subdomains"`
	RemoveParameters  bool              `mapstructure:"parameters" toml:"parameters"`
	Insecure          bool              `mapstructure:"insecure" toml:"insecure"`
	Providers         []string          `mapstructure:"providers" toml:"providers"`
	Blacklist         []string          `mapstructure:"blacklist" toml:"blacklist"`
	JSON              bool              `mapstructure:"json" toml:"json"`
	URLScan           URLScanConfig     `mapstructure:"urlscan" toml:"urlscan"`
	OTX               OTXConfig         `mapstructure:"-" toml:"-"`
	Outfile           string            `toml:"-"` // output file to write to
	Version           bool              `toml:"-"` // true when --version was requested
	configErr         error
}

// ProviderConfig validates Config and builds the shared providers.Config and
// underlying net/http.Client.
func (c *Config) ProviderConfig() (*providers.Config, error) {
	if c.configErr != nil {
		return nil, c.configErr
	}
	if c.Threads == 0 {
		return nil, errors.New("threads must be >= 1")
	}
	if c.Timeout == 0 {
		return nil, errors.New("timeout must be >= 1")
	}
	if c.Filters.From != "" {
		if _, err := time.Parse("200601", c.Filters.From); err != nil {
			return nil, fmt.Errorf("invalid --from date %q: expected YYYYMM", c.Filters.From)
		}
	}
	if c.Filters.To != "" {
		if _, err := time.Parse("200601", c.Filters.To); err != nil {
			return nil, fmt.Errorf("invalid --to date %q: expected YYYYMM", c.Filters.To)
		}
	}
	urlscanHost := strings.TrimSpace(c.URLScan.Host)
	if urlscanHost != "" {
		if err := validateHTTPURL(urlscanHost); err != nil {
			return nil, fmt.Errorf("invalid urlscan.host %q: %w", urlscanHost, err)
		}
	}
	otxHost := strings.TrimSpace(c.OTX.Host)
	if otxHost != "" {
		if err := validateHTTPURL(otxHost); err != nil {
			return nil, fmt.Errorf("invalid otx.host %q: %w", otxHost, err)
		}
	}

	dialTimeout := time.Duration(c.Timeout) * time.Second
	baseDialer := &net.Dialer{
		Timeout:   dialTimeout,
		KeepAlive: 30 * time.Second,
	}

	maxIdlePerHost := int(c.Threads)
	if maxIdlePerHost < 8 {
		maxIdlePerHost = 8
	}

	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           baseDialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          maxIdlePerHost * 4,
		MaxIdleConnsPerHost:   maxIdlePerHost,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: c.Insecure,
		},
	}

	if c.Proxy != "" {
		parsed, err := url.Parse(c.Proxy)
		if err != nil {
			return nil, fmt.Errorf("proxy url: %w", err)
		}
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https":
			transport.Proxy = http.ProxyURL(parsed)
		case "socks5", "socks5h":
			dialer, err := proxy.FromURL(parsed, baseDialer)
			if err != nil {
				return nil, fmt.Errorf("socks5 proxy: %w", err)
			}
			transport.Proxy = nil
			if ctxDialer, ok := dialer.(proxy.ContextDialer); ok {
				transport.DialContext = ctxDialer.DialContext
			} else {
				transport.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
					return dialer.Dial(network, addr)
				}
			}
		default:
			return nil, fmt.Errorf("unsupported proxy scheme: %s", parsed.Scheme)
		}
	}

	pc := &providers.Config{
		Threads:           c.Threads,
		Timeout:           c.Timeout,
		MaxRetries:        c.MaxRetries,
		IncludeSubdomains: c.IncludeSubdomains,
		RemoveParameters:  c.RemoveParameters,
		Insecure:          c.Insecure,
		Client: &http.Client{
			Transport: transport,
		},
		Providers: c.Providers,
		Output:    c.Outfile,
		JSON:      c.JSON,
		URLScan: providers.URLScan{
			Host:   urlscanHost,
			APIKey: strings.TrimSpace(c.URLScan.APIKey),
		},
		OTX: providers.OTX{
			Host:   otxHost,
			APIKey: strings.TrimSpace(c.OTX.APIKey),
		},
	}

	log.SetLevel(log.WarnLevel)
	if c.Verbose {
		log.SetLevel(log.InfoLevel)
	}

	pc.Blacklist = mapset.NewThreadUnsafeSet[string]()
	for _, ext := range c.Blacklist {
		ext = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
		if ext != "" {
			pc.Blacklist.Add(ext)
		}
	}
	return pc, nil
}

// Options holds parsed CLI flags for reading and overriding TOML configuration.
type Options struct {
	flags *pflag.FlagSet
}

var parsedArgs []string

// New parses os.Args[1:] into an Options instance using ExitOnError.
func New() *Options {
	opts, err := NewFromArgs(os.Args[1:], pflag.ExitOnError)
	if err != nil {
		log.Fatal(err)
	}
	parsedArgs = opts.Args()
	return opts
}

// NewFromArgs parses the provided argument slice into an isolated FlagSet.
// Tests and programmatic callers can invoke it repeatedly without mutating
// global flag state.
func NewFromArgs(args []string, errorHandling pflag.ErrorHandling) (*Options, error) {
	fs := pflag.NewFlagSet("gau", errorHandling)

	fs.String("o", "", "filename to write results to")
	fs.String("config", "", "location of config file (default $HOME/.gau.toml or %USERPROFILE%\\.gau.toml)")
	fs.Uint("threads", 1, "number of workers to spawn")
	fs.Uint("timeout", 45, "timeout (in seconds) for HTTP client")
	fs.Uint("retries", 5, "retries for HTTP client")
	fs.String("proxy", "", "proxy to use (http://, https://, or socks5://)")
	fs.StringSlice("blacklist", []string{}, "list of extensions to skip")
	fs.StringSlice("providers", []string{}, "list of providers to use (wayback,commoncrawl,otx,urlscan)")
	fs.Bool("subs", false, "include subdomains of target domain")
	fs.Bool("fp", false, "remove different parameters of the same endpoint")
	fs.Bool("verbose", false, "show verbose output")
	fs.Bool("json", false, "output as json")
	fs.Bool("insecure", false, "skip TLS certificate verification")

	// filter flags
	fs.StringSlice("mc", []string{}, "list of status codes to match")
	fs.StringSlice("fc", []string{}, "list of status codes to filter")
	fs.StringSlice("mt", []string{}, "list of mime-types to match")
	fs.StringSlice("ft", []string{}, "list of mime-types to filter")
	fs.String("from", "", "fetch urls from date (format: YYYYMM)")
	fs.String("to", "", "fetch urls to date (format: YYYYMM)")
	fs.Bool("version", false, "show gau version")

	if errorHandling == pflag.ExitOnError {
		fs.AddGoFlagSet(flag.CommandLine)
	}

	if err := fs.Parse(args); err != nil {
		return nil, err
	}

	return &Options{
		flags: fs,
	}, nil
}

// Args returns the non-flag positional arguments parsed by the last New() call.
func Args() []string {
	return parsedArgs
}

// Args returns the non-flag positional arguments parsed by this Options instance.
func (o *Options) Args() []string {
	return o.flags.Args()
}

// ReadInConfig loads the config file specified by --config or $HOME/.gau.toml,
// falling back to DefaultConfig when the file does not exist.
func (o *Options) ReadInConfig() (*Config, error) {
	confFile, _ := o.flags.GetString("config")
	if confFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return o.DefaultConfig(), err
		}
		confFile = filepath.Join(home, ".gau.toml")
	}

	return o.ReadConfigFile(confFile)
}

// ReadConfigFile reads TOML settings from name onto default values and then
// overlays any explicitly supplied CLI flags.
func (o *Options) ReadConfigFile(name string) (*Config, error) {
	if _, err := os.Stat(name); errors.Is(err, os.ErrNotExist) {
		return o.DefaultConfig(), fmt.Errorf("Config file %s not found, using default config", name)
	}

	c := baseDefaults()
	// Decode otx, uint fields, and filters via an inline wrapper so both [otx]
	// tables and legacy URL strings work, negative integers cannot wrap uint64,
	// and numeric status codes/dates (e.g. [200, 301]) remain compatible with
	// configs written for viper's weak typing.
	raw := struct {
		*Config
		Threads    *int64       `toml:"threads"`
		Timeout    *int64       `toml:"timeout"`
		MaxRetries *int64       `toml:"retries"`
		Filters    *tomlFilters `toml:"filters"`
		OTX        interface{}  `toml:"otx"`
	}{
		Config: c,
	}
	if _, err := toml.DecodeFile(name, &raw); err != nil {
		return o.DefaultConfig(), err
	}

	if err := applyNonNegativeUint("threads", raw.Threads, &c.Threads); err != nil {
		c.configErr = err
	}
	if c.configErr == nil {
		if err := applyNonNegativeUint("timeout", raw.Timeout, &c.Timeout); err != nil {
			c.configErr = err
		}
	}
	if c.configErr == nil {
		if err := applyNonNegativeUint("retries", raw.MaxRetries, &c.MaxRetries); err != nil {
			c.configErr = err
		}
	}
	if c.configErr == nil && raw.Filters != nil {
		filters, err := raw.Filters.toProvidersFilters()
		if err != nil {
			c.configErr = err
		} else {
			c.Filters = filters
		}
	}

	if c.configErr == nil {
		otxCfg, err := parseOTXConfig(raw.OTX)
		if err != nil {
			c.configErr = err
		} else {
			c.OTX = otxCfg
		}
	}

	o.applyChangedFlags(c)
	return c, nil
}

// DefaultConfig returns the built-in default configuration overlaid with any
// explicitly supplied CLI flags.
func (o *Options) DefaultConfig() *Config {
	c := baseDefaults()
	o.applyChangedFlags(c)
	return c
}

func baseDefaults() *Config {
	return &Config{
		Filters:           providers.Filters{},
		Proxy:             "",
		Timeout:           45,
		Threads:           1,
		Verbose:           false,
		MaxRetries:        5,
		IncludeSubdomains: false,
		RemoveParameters:  false,
		Insecure:          false,
		Providers:         []string{"wayback", "commoncrawl", "otx", "urlscan"},
		Blacklist:         []string{},
		JSON:              false,
		Outfile:           "",
	}
}

func parseOTXConfig(raw interface{}) (OTXConfig, error) {
	switch v := raw.(type) {
	case nil:
		return OTXConfig{}, nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return OTXConfig{}, nil
		}
		if err := validateHTTPURL(s); err != nil {
			return OTXConfig{}, fmt.Errorf("invalid otx config %q: expected http(s) URL or [otx] table with host/apikey", s)
		}
		return OTXConfig{Host: s}, nil
	case map[string]interface{}:
		var cfg OTXConfig
		for k, val := range v {
			switch strings.ToLower(k) {
			case "host":
				host, ok := val.(string)
				if !ok {
					return OTXConfig{}, fmt.Errorf("invalid otx.host type %T: expected string", val)
				}
				host = strings.TrimSpace(host)
				if host != "" {
					if err := validateHTTPURL(host); err != nil {
						return OTXConfig{}, fmt.Errorf("invalid otx.host %q: %w", host, err)
					}
					cfg.Host = host
				}
			case "apikey":
				key, ok := val.(string)
				if !ok {
					return OTXConfig{}, fmt.Errorf("invalid otx.apikey type %T: expected string", val)
				}
				cfg.APIKey = strings.TrimSpace(key)
			}
		}
		return cfg, nil
	default:
		return OTXConfig{}, fmt.Errorf("invalid otx config type %T: expected [otx] table or http(s) URL string", raw)
	}
}

func validateHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Host == "" {
		return errors.New("URL must include http:// or https:// scheme and host")
	}
	return nil
}

type tomlFilters struct {
	From              interface{}   `toml:"from"`
	To                interface{}   `toml:"to"`
	MatchStatusCodes  []interface{} `toml:"matchstatuscodes"`
	MatchMimeTypes    []string      `toml:"matchmimetypes"`
	FilterStatusCodes []interface{} `toml:"filterstatuscodes"`
	FilterMimeTypes   []string      `toml:"filtermimetypes"`
}

func (f *tomlFilters) toProvidersFilters() (providers.Filters, error) {
	from, err := toStringOrInt("filters.from", f.From)
	if err != nil {
		return providers.Filters{}, err
	}
	to, err := toStringOrInt("filters.to", f.To)
	if err != nil {
		return providers.Filters{}, err
	}
	mc, err := toStringSlice("filters.matchstatuscodes", f.MatchStatusCodes)
	if err != nil {
		return providers.Filters{}, err
	}
	fc, err := toStringSlice("filters.filterstatuscodes", f.FilterStatusCodes)
	if err != nil {
		return providers.Filters{}, err
	}
	return providers.Filters{
		From:              from,
		To:                to,
		MatchStatusCodes:  mc,
		MatchMimeTypes:    f.MatchMimeTypes,
		FilterStatusCodes: fc,
		FilterMimeTypes:   f.FilterMimeTypes,
	}, nil
}

func toStringOrInt(field string, raw interface{}) (string, error) {
	switch v := raw.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	default:
		return "", fmt.Errorf("invalid %s type %T: expected string or integer", field, raw)
	}
}

func toStringSlice(field string, raw []interface{}) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	for _, elem := range raw {
		s, err := toStringOrInt(field, elem)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func applyNonNegativeUint(field string, raw *int64, dst *uint) error {
	if raw == nil {
		return nil
	}
	if *raw < 0 {
		return fmt.Errorf("invalid %s value %d: must be >= 0", field, *raw)
	}
	*dst = uint(*raw)
	return nil
}

func (o *Options) applyChangedFlags(c *Config) {
	if o.flags == nil {
		return
	}
	if o.flags.Changed("version") {
		c.Version, _ = o.flags.GetBool("version")
	}
	if o.flags.Changed("proxy") {
		c.Proxy, _ = o.flags.GetString("proxy")
	}
	if o.flags.Changed("o") {
		c.Outfile, _ = o.flags.GetString("o")
	}
	if o.flags.Changed("threads") {
		c.Threads, _ = o.flags.GetUint("threads")
	}
	if o.flags.Changed("timeout") {
		c.Timeout, _ = o.flags.GetUint("timeout")
	}
	if o.flags.Changed("retries") {
		c.MaxRetries, _ = o.flags.GetUint("retries")
	}
	if o.flags.Changed("blacklist") {
		c.Blacklist, _ = o.flags.GetStringSlice("blacklist")
	}
	if o.flags.Changed("providers") {
		c.Providers, _ = o.flags.GetStringSlice("providers")
	}
	if o.flags.Changed("subs") {
		c.IncludeSubdomains, _ = o.flags.GetBool("subs")
	}
	if o.flags.Changed("fp") {
		c.RemoveParameters, _ = o.flags.GetBool("fp")
	}
	if o.flags.Changed("json") {
		c.JSON, _ = o.flags.GetBool("json")
	}
	if o.flags.Changed("verbose") {
		c.Verbose, _ = o.flags.GetBool("verbose")
	}
	if o.flags.Changed("insecure") {
		c.Insecure, _ = o.flags.GetBool("insecure")
	}
	if o.flags.Changed("mc") {
		c.Filters.MatchStatusCodes, _ = o.flags.GetStringSlice("mc")
	}
	if o.flags.Changed("fc") {
		c.Filters.FilterStatusCodes, _ = o.flags.GetStringSlice("fc")
	}
	if o.flags.Changed("mt") {
		c.Filters.MatchMimeTypes, _ = o.flags.GetStringSlice("mt")
	}
	if o.flags.Changed("ft") {
		c.Filters.FilterMimeTypes, _ = o.flags.GetStringSlice("ft")
	}
	if o.flags.Changed("from") {
		c.Filters.From, _ = o.flags.GetString("from")
	}
	if o.flags.Changed("to") {
		c.Filters.To, _ = o.flags.GetString("to")
	}
}
