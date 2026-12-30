package flags

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lynxsecurity/pflag"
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
			toml:       "[urlscan]\nhost = \"https://urlscan.example.com\"\napikey = \"us-key\"\n",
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
