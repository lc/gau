package flags

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lc/gau/v2/pkg/providers"
	"github.com/spf13/pflag"
)

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gau.toml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}
	return path
}

func TestFlags_DefaultAndMissingConfigPrecedence(t *testing.T) {
	opts, err := NewFromArgs([]string{"--timeout", "3", "--retries", "0", "--blacklist", ".PNG,jpg", "example.com"}, pflag.ContinueOnError)
	if err != nil {
		t.Fatalf("NewFromArgs(): %v", err)
	}
	cfg := opts.DefaultConfig()

	if cfg.Timeout != 3 {
		t.Errorf("Timeout = %d, want 3", cfg.Timeout)
	}
	if cfg.MaxRetries != 0 {
		t.Errorf("MaxRetries = %d, want 0 (explicit --retries 0 must override default 5)", cfg.MaxRetries)
	}
	if want := []string{"wayback", "commoncrawl", "otx", "urlscan"}; !reflect.DeepEqual(cfg.Providers, want) {
		t.Errorf("Providers = %v, want %v", cfg.Providers, want)
	}

	pc, err := cfg.ProviderConfig()
	if err != nil {
		t.Fatalf("ProviderConfig(): %v", err)
	}
	if !pc.Blacklist.Contains("png") || !pc.Blacklist.Contains("jpg") {
		t.Errorf("normalized Blacklist missing png/jpg: %v", pc.Blacklist.ToSlice())
	}
	if pc.Blacklist.Contains("") {
		t.Errorf("Blacklist must not contain empty string")
	}
	tr, ok := pc.Client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Client.Transport = %T, want *http.Transport", pc.Client.Transport)
	}
	if tr.TLSClientConfig.InsecureSkipVerify {
		t.Error("InsecureSkipVerify = true by default, want false")
	}
}

func TestFlags_EmptyAndPartialTOMLKeepDefaults(t *testing.T) {
	t.Run("empty_toml_keeps_all_defaults", func(t *testing.T) {
		cfgPath := writeTempConfig(t, "")
		opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(): %v", err)
		}
		if want := []string{"wayback", "commoncrawl", "otx", "urlscan"}; !reflect.DeepEqual(cfg.Providers, want) {
			t.Errorf("Providers = %v, want %v", cfg.Providers, want)
		}
		if cfg.Threads != 1 || cfg.Timeout != 45 || cfg.MaxRetries != 5 {
			t.Errorf("defaults = (threads=%d, timeout=%d, retries=%d), want (1, 45, 5)", cfg.Threads, cfg.Timeout, cfg.MaxRetries)
		}
	})

	t.Run("toml_providers_replaces_default_slice_completely", func(t *testing.T) {
		cfgPath := writeTempConfig(t, `providers = ["urlscan"]`)
		opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(): %v", err)
		}
		if want := []string{"urlscan"}; !reflect.DeepEqual(cfg.Providers, want) {
			t.Errorf("Providers = %v, want %v (must not retain trailing default elements)", cfg.Providers, want)
		}
	})

	t.Run("cli_filter_merges_without_wiping_toml_filters", func(t *testing.T) {
		cfgPath := writeTempConfig(t, `
threads = 4
timeout = 20
subdomains = true
[filters]
  filtermimetypes = ["image/png", "image/svg+xml"]
`)
		opts, err := NewFromArgs([]string{"--config", cfgPath, "--mc", "200,500", "--subs=false", "--threads", "1", "--insecure"}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(): %v", err)
		}
		if cfg.Threads != 1 {
			t.Errorf("Threads = %d, want 1", cfg.Threads)
		}
		if cfg.Timeout != 20 {
			t.Errorf("Timeout = %d, want 20 from TOML", cfg.Timeout)
		}
		if cfg.IncludeSubdomains {
			t.Error("IncludeSubdomains = true, want false (--subs=false override)")
		}
		if !cfg.Insecure {
			t.Error("Insecure = false, want true")
		}
		if want := []string{"image/png", "image/svg+xml"}; !reflect.DeepEqual(cfg.Filters.FilterMimeTypes, want) {
			t.Errorf("FilterMimeTypes wiped: got %v, want %v", cfg.Filters.FilterMimeTypes, want)
		}
		if want := []string{"200", "500"}; !reflect.DeepEqual(cfg.Filters.MatchStatusCodes, want) {
			t.Errorf("MatchStatusCodes = %v, want %v", cfg.Filters.MatchStatusCodes, want)
		}
		pc, err := cfg.ProviderConfig()
		if err != nil {
			t.Fatalf("ProviderConfig(): %v", err)
		}
		tr := pc.Client.Transport.(*http.Transport)
		if !tr.TLSClientConfig.InsecureSkipVerify {
			t.Error("InsecureSkipVerify = false with --insecure, want true")
		}
	})
}

func TestFlags_OTXConfigAndValidation(t *testing.T) {
	tests := []struct {
		name       string
		toml       string
		wantHost   string
		wantAPIKey string
		wantErr    string
	}{
		{
			name:       "table_with_apikey_and_host",
			toml:       "[otx]\nhost = \"https://otx.example.com\"\napikey = \"secret-key\"\n",
			wantHost:   "https://otx.example.com",
			wantAPIKey: "secret-key",
		},
		{
			name:     "legacy_url_string_supported",
			toml:     "otx = \"https://otx.example.com/\"\n",
			wantHost: "https://otx.example.com/",
		},
		{
			name:    "bare_apikey_string_rejected",
			toml:    "otx = \"my-secret-otx-key\"\n",
			wantErr: "invalid otx config",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := writeTempConfig(t, tc.toml)
			opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
			if err != nil {
				t.Fatalf("NewFromArgs(): %v", err)
			}
			cfg, err := opts.ReadInConfig()
			if err != nil {
				t.Fatalf("ReadInConfig(): %v", err)
			}
			pc, err := cfg.ProviderConfig()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ProviderConfig() error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ProviderConfig() unexpected error: %v", err)
			}
			if pc.OTX.Host != tc.wantHost || pc.OTX.APIKey != tc.wantAPIKey {
				t.Errorf("OTX = %+v, want Host=%q APIKey=%q", pc.OTX, tc.wantHost, tc.wantAPIKey)
			}
		})
	}
}

func TestFlags_URLScanHostValidation(t *testing.T) {
	tests := []struct {
		name       string
		toml       string
		wantHost   string
		wantAPIKey string
		wantErr    string
	}{
		{
			name:       "valid_https_host_and_apikey",
			toml:       "[urlscan]\nhost = \"https://urlscan.example.com\"\napikey = \"  us-key  \"\n",
			wantHost:   "https://urlscan.example.com",
			wantAPIKey: "us-key",
		},
		{
			name: "empty_host_allowed",
			toml: "[urlscan]\nhost = \"\"\n",
		},
		{
			name:    "schemeless_host_rejected",
			toml:    "[urlscan]\nhost = \"urlscan.io\"\n",
			wantErr: "invalid urlscan.host",
		},
		{
			name:    "non_http_scheme_rejected",
			toml:    "[urlscan]\nhost = \"ftp://urlscan.io\"\n",
			wantErr: "invalid urlscan.host",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := writeTempConfig(t, tc.toml)
			opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
			if err != nil {
				t.Fatalf("NewFromArgs(): %v", err)
			}
			cfg, err := opts.ReadInConfig()
			if err != nil {
				t.Fatalf("ReadInConfig(): %v", err)
			}
			pc, err := cfg.ProviderConfig()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ProviderConfig() error = %v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ProviderConfig() unexpected error: %v", err)
			}
			if pc.URLScan.Host != tc.wantHost || pc.URLScan.APIKey != tc.wantAPIKey {
				t.Errorf("URLScan = %+v, want Host=%q APIKey=%q", pc.URLScan, tc.wantHost, tc.wantAPIKey)
			}
		})
	}
}

func TestFlags_ValidationGuardrails(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "zero_threads", args: []string{"--threads", "0"}, wantErr: "threads must be >= 1"},
		{name: "zero_timeout", args: []string{"--timeout", "0"}, wantErr: "timeout must be >= 1"},
		{name: "invalid_from", args: []string{"--from", "2021-01"}, wantErr: "invalid --from date"},
		{name: "invalid_to", args: []string{"--to", "2021"}, wantErr: "invalid --to date"},
		{name: "unsupported_proxy", args: []string{"--proxy", "ftp://127.0.0.1:8080"}, wantErr: "unsupported proxy scheme"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := NewFromArgs(tc.args, pflag.ContinueOnError)
			if err != nil {
				t.Fatalf("NewFromArgs(): %v", err)
			}
			_, err = opts.DefaultConfig().ProviderConfig()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ProviderConfig() error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestFlags_ProxySchemes(t *testing.T) {
	for _, proxyURL := range []string{
		"http://user:p@ss@127.0.0.1:8080/",
		"https://127.0.0.1:8443",
		"socks5://user:pass@127.0.0.1:1080",
	} {
		t.Run(proxyURL, func(t *testing.T) {
			opts, err := NewFromArgs([]string{"--proxy", proxyURL}, pflag.ContinueOnError)
			if err != nil {
				t.Fatalf("NewFromArgs(): %v", err)
			}
			if _, err := opts.DefaultConfig().ProviderConfig(); err != nil {
				t.Fatalf("ProviderConfig(%q) unexpected error: %v", proxyURL, err)
			}
		})
	}
}

func TestFlags_TOMLBackwardCompatibility(t *testing.T) {
	t.Run("repo_gau_toml_decodes_all_fields", func(t *testing.T) {
		repoConfig := filepath.Join("..", "..", ".gau.toml")
		opts, err := NewFromArgs([]string{"--config", repoConfig}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(%s): %v", repoConfig, err)
		}

		want := &Config{
			Filters: providers.Filters{
				From:              "",
				To:                "",
				MatchStatusCodes:  []string{},
				MatchMimeTypes:    []string{},
				FilterStatusCodes: []string{},
				FilterMimeTypes:   []string{"image/png", "image/jpg", "image/svg+xml"},
			},
			Proxy:             "",
			Threads:           2,
			Timeout:           45,
			Verbose:           false,
			MaxRetries:        15,
			IncludeSubdomains: false,
			RemoveParameters:  false,
			Insecure:          false,
			Providers:         []string{"wayback", "commoncrawl", "otx", "urlscan"},
			Blacklist:         []string{"ttf", "woff", "svg", "png", "jpg"},
			JSON:              false,
			URLScan:           URLScanConfig{Host: "", APIKey: ""},
			OTX:               OTXConfig{Host: "", APIKey: ""},
		}
		if !reflect.DeepEqual(cfg, want) {
			t.Errorf("decoded .gau.toml = %+v, want %+v", cfg, want)
		}
	})

	t.Run("full_toml_fixture_all_fields_non_default", func(t *testing.T) {
		cfgPath := writeTempConfig(t, `
proxy = "http://127.0.0.1:8080"
threads = 8
timeout = 30
verbose = true
retries = 3
subdomains = true
parameters = true
insecure = true
providers = ["wayback", "otx"]
blacklist = ["png", "css"]
json = true

[urlscan]
  host = "https://urlscan.example.com"
  apikey = "  urlscan-secret  "

[otx]
  host = "https://otx.example.com"
  apikey = "  otx-secret  "

[filters]
  from = "202001"
  to = "202312"
  matchstatuscodes = ["200", "301"]
  matchmimetypes = ["text/html"]
  filterstatuscodes = ["404", "500"]
  filtermimetypes = ["image/png", "image/svg+xml"]
`)
		opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(): %v", err)
		}

		want := &Config{
			Filters: providers.Filters{
				From:              "202001",
				To:                "202312",
				MatchStatusCodes:  []string{"200", "301"},
				MatchMimeTypes:    []string{"text/html"},
				FilterStatusCodes: []string{"404", "500"},
				FilterMimeTypes:   []string{"image/png", "image/svg+xml"},
			},
			Proxy:             "http://127.0.0.1:8080",
			Threads:           8,
			Timeout:           30,
			Verbose:           true,
			MaxRetries:        3,
			IncludeSubdomains: true,
			RemoveParameters:  true,
			Insecure:          true,
			Providers:         []string{"wayback", "otx"},
			Blacklist:         []string{"png", "css"},
			JSON:              true,
			URLScan:           URLScanConfig{Host: "https://urlscan.example.com", APIKey: "  urlscan-secret  "},
			OTX:               OTXConfig{Host: "https://otx.example.com", APIKey: "otx-secret"},
		}
		if !reflect.DeepEqual(cfg, want) {
			t.Errorf("decoded full fixture = %+v, want %+v", cfg, want)
		}

		pc, err := cfg.ProviderConfig()
		if err != nil {
			t.Fatalf("ProviderConfig(): %v", err)
		}
		if pc.URLScan.APIKey != "urlscan-secret" {
			t.Errorf("URLScan.APIKey = %q, want trimmed %q", pc.URLScan.APIKey, "urlscan-secret")
		}
		if pc.OTX.Host != "https://otx.example.com" || pc.OTX.APIKey != "otx-secret" {
			t.Errorf("OTX = %+v, want Host=https://otx.example.com APIKey=otx-secret", pc.OTX)
		}
	})

	t.Run("missing_config_returns_defaults_and_message", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist.toml")
		opts, err := NewFromArgs([]string{"--config", missing, "--threads", "7"}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err == nil {
			t.Fatal("ReadInConfig() error = nil, want not-found error")
		}
		wantMsg := "Config file " + missing + " not found, using default config"
		if err.Error() != wantMsg {
			t.Errorf("error = %q, want %q", err.Error(), wantMsg)
		}
		if cfg.Threads != 7 || cfg.Timeout != 45 {
			t.Errorf("fallback config = (threads=%d, timeout=%d), want (7, 45)", cfg.Threads, cfg.Timeout)
		}
	})

	t.Run("malformed_toml_falls_back_to_defaults_and_returns_error", func(t *testing.T) {
		cfgPath := writeTempConfig(t, "threads = [unclosed\n")
		opts, err := NewFromArgs([]string{"--config", cfgPath, "--threads", "3"}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err == nil {
			t.Fatal("ReadInConfig() error = nil, want TOML parse error")
		}
		if cfg.Threads != 3 || cfg.Timeout != 45 {
			t.Errorf("fallback config = (threads=%d, timeout=%d), want (3, 45)", cfg.Threads, cfg.Timeout)
		}
		if want := []string{"wayback", "commoncrawl", "otx", "urlscan"}; !reflect.DeepEqual(cfg.Providers, want) {
			t.Errorf("fallback Providers = %v, want %v", cfg.Providers, want)
		}
	})

	t.Run("numeric_status_codes_and_case_insensitive_keys", func(t *testing.T) {
		cfgPath := writeTempConfig(t, `
Threads = 3
[URLScan]
  Host = "https://urlscan.example.com"
  APIKey = "us-key"
[OTX]
  Host = "https://otx.example.com"
  APIKey = "otx-key"
[Filters]
  From = 202101
  To = 202212
  MatchStatusCodes = [200, "301"]
  FilterStatusCodes = [404, 500]
`)
		opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(): %v", err)
		}
		if cfg.Threads != 3 {
			t.Errorf("Threads = %d, want 3", cfg.Threads)
		}
		if cfg.Filters.From != "202101" || cfg.Filters.To != "202212" {
			t.Errorf("From/To = (%q, %q), want (202101, 202212)", cfg.Filters.From, cfg.Filters.To)
		}
		if want := []string{"200", "301"}; !reflect.DeepEqual(cfg.Filters.MatchStatusCodes, want) {
			t.Errorf("MatchStatusCodes = %v, want %v", cfg.Filters.MatchStatusCodes, want)
		}
		if want := []string{"404", "500"}; !reflect.DeepEqual(cfg.Filters.FilterStatusCodes, want) {
			t.Errorf("FilterStatusCodes = %v, want %v", cfg.Filters.FilterStatusCodes, want)
		}
		if cfg.URLScan.Host != "https://urlscan.example.com" || cfg.OTX.Host != "https://otx.example.com" || cfg.OTX.APIKey != "otx-key" {
			t.Errorf("URLScan=%+v OTX=%+v", cfg.URLScan, cfg.OTX)
		}
	})

	t.Run("toml_zero_values_override_non_zero_defaults", func(t *testing.T) {
		cfgPath := writeTempConfig(t, "retries = 0\nproviders = []\n")
		opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		cfg, err := opts.ReadInConfig()
		if err != nil {
			t.Fatalf("ReadInConfig(): %v", err)
		}
		if cfg.MaxRetries != 0 {
			t.Errorf("MaxRetries = %d, want 0", cfg.MaxRetries)
		}
		if len(cfg.Providers) != 0 {
			t.Errorf("Providers = %v, want empty slice", cfg.Providers)
		}
	})

	t.Run("negative_uint_and_invalid_otx_types_rejected", func(t *testing.T) {
		cases := []struct {
			name    string
			toml    string
			wantErr string
		}{
			{name: "negative_threads", toml: "threads = -1\n", wantErr: "invalid threads value -1"},
			{name: "negative_timeout", toml: "timeout = -5\n", wantErr: "invalid timeout value -5"},
			{name: "negative_retries", toml: "retries = -2\n", wantErr: "invalid retries value -2"},
			{name: "otx_wrong_type", toml: "otx = 123\n", wantErr: "invalid otx config type"},
			{name: "otx_host_non_string", toml: "[otx]\nhost = 123\n", wantErr: "invalid otx.host type"},
			{name: "otx_apikey_non_string", toml: "[otx]\napikey = 123\n", wantErr: "invalid otx.apikey type"},
			{name: "otx_host_ftp_scheme", toml: "[otx]\nhost = \"ftp://otx.example.com\"\n", wantErr: "invalid otx.host"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cfgPath := writeTempConfig(t, tc.toml)
				opts, err := NewFromArgs([]string{"--config", cfgPath}, pflag.ContinueOnError)
				if err != nil {
					t.Fatalf("NewFromArgs(): %v", err)
				}
				cfg, err := opts.ReadInConfig()
				if err != nil {
					t.Fatalf("ReadInConfig(): %v", err)
				}
				_, err = cfg.ProviderConfig()
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ProviderConfig() error = %v, want substring %q", err, tc.wantErr)
				}
			})
		}
	})
}

func TestFlags_CLIBackwardCompatibility(t *testing.T) {
	t.Run("interspersed_flags_and_single_letter_o_flag", func(t *testing.T) {
		opts, err := NewFromArgs([]string{"example.com", "--subs", "--o", "out.txt", "--blacklist", "png,jpg"}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		if want := []string{"example.com"}; !reflect.DeepEqual(opts.Args(), want) {
			t.Errorf("Args() = %v, want %v", opts.Args(), want)
		}
		cfg := opts.DefaultConfig()
		if !cfg.IncludeSubdomains {
			t.Error("IncludeSubdomains = false, want true")
		}
		if cfg.Outfile != "out.txt" {
			t.Errorf("Outfile = %q, want %q", cfg.Outfile, "out.txt")
		}
		if want := []string{"png", "jpg"}; !reflect.DeepEqual(cfg.Blacklist, want) {
			t.Errorf("Blacklist = %v, want %v", cfg.Blacklist, want)
		}
	})

	t.Run("single_letter_o_flag_equals_syntax", func(t *testing.T) {
		opts, err := NewFromArgs([]string{"--o=results.txt", "example.org"}, pflag.ContinueOnError)
		if err != nil {
			t.Fatalf("NewFromArgs(): %v", err)
		}
		if cfg := opts.DefaultConfig(); cfg.Outfile != "results.txt" {
			t.Errorf("Outfile = %q, want %q", cfg.Outfile, "results.txt")
		}
	})

	for _, helpFlag := range []string{"-h", "--help"} {
		t.Run("help_flag_"+helpFlag, func(t *testing.T) {
			_, err := NewFromArgs([]string{helpFlag}, pflag.ContinueOnError)
			if !errors.Is(err, pflag.ErrHelp) {
				t.Fatalf("NewFromArgs(%q) error = %v, want pflag.ErrHelp", helpFlag, err)
			}
		})
	}

	t.Run("unknown_flag_returns_error", func(t *testing.T) {
		_, err := NewFromArgs([]string{"--definitely-unknown-flag"}, pflag.ContinueOnError)
		if err == nil {
			t.Fatal("NewFromArgs(--definitely-unknown-flag) error = nil, want unknown flag error")
		}
		if !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("error = %q, want substring %q", err.Error(), "unknown flag")
		}
	})
}

func TestFlags_ProgrammaticOTXHostValidation(t *testing.T) {
	cfg := &Config{
		Threads: 1,
		Timeout: 45,
		OTX:     OTXConfig{Host: "not-a-url"},
	}
	_, err := cfg.ProviderConfig()
	if err == nil || !strings.Contains(err.Error(), "invalid otx.host") {
		t.Fatalf("ProviderConfig() error = %v, want substring %q", err, "invalid otx.host")
	}
}
