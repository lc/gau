package providers

import "testing"

func TestInScope(t *testing.T) {
	tests := []struct {
		name              string
		resultHost        string
		targetDomain      string
		includeSubdomains bool
		want              bool
	}{
		{name: "exact_match", resultHost: "example.com", targetDomain: "example.com", includeSubdomains: false, want: true},
		{name: "exact_match_case_and_dot", resultHost: "Example.COM.", targetDomain: "example.com", includeSubdomains: false, want: true},
		{name: "subdomain_allowed_with_subs", resultHost: "a.b.example.com", targetDomain: "example.com", includeSubdomains: true, want: true},
		{name: "subdomain_rejected_without_subs", resultHost: "www.example.com", targetDomain: "example.com", includeSubdomains: false, want: false},
		{name: "lookalike_suffix_rejected", resultHost: "notexample.com", targetDomain: "example.com", includeSubdomains: true, want: false},
		{name: "prefix_domain_rejected", resultHost: "example.com.evil.com", targetDomain: "example.com", includeSubdomains: true, want: false},
		{name: "sibling_subdomain_rejected", resultHost: "other.example.com", targetDomain: "sub.example.com", includeSubdomains: true, want: false},
		{name: "nested_subdomain_allowed", resultHost: "deep.sub.example.com", targetDomain: "sub.example.com", includeSubdomains: true, want: true},
		{name: "empty_result_rejected", resultHost: "", targetDomain: "example.com", includeSubdomains: true, want: false},
		{name: "empty_target_rejected", resultHost: "example.com", targetDomain: "", includeSubdomains: true, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := InScope(tc.resultHost, tc.targetDomain, tc.includeSubdomains); got != tc.want {
				t.Errorf("InScope(%q, %q, %v) = %v, want %v", tc.resultHost, tc.targetDomain, tc.includeSubdomains, got, tc.want)
			}
		})
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		fallback string
		want     string
	}{
		{name: "empty_uses_fallback", raw: "", fallback: "https://urlscan.io/", want: "https://urlscan.io/"},
		{name: "adds_trailing_slash", raw: "https://urlscan.io", fallback: "https://fallback/", want: "https://urlscan.io/"},
		{name: "collapses_multiple_slashes", raw: "https://urlscan.io///", fallback: "https://fallback/", want: "https://urlscan.io/"},
		{name: "trims_whitespace", raw: "  https://otx.alienvault.com  ", fallback: "https://fallback/", want: "https://otx.alienvault.com/"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeBaseURL(tc.raw, tc.fallback); got != tc.want {
				t.Errorf("NormalizeBaseURL(%q, %q) = %q, want %q", tc.raw, tc.fallback, got, tc.want)
			}
		})
	}
}

func TestNormalizeDomain(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "plain_domain", raw: "Example.COM", want: "example.com"},
		{name: "trailing_dot_and_spaces", raw: "  sub.example.com.  ", want: "sub.example.com"},
		{name: "full_url_with_path_and_port", raw: "https://user:pass@Sub.Example.com:8443/path?a=1", want: "sub.example.com"},
		{name: "host_with_path_no_scheme", raw: "example.com/foo/bar", want: "example.com"},
		{name: "host_with_port_and_path_no_scheme", raw: "example.com:8443/path", want: "example.com"},
		{name: "userinfo_host_port_and_path_no_scheme", raw: "user:pass@example.com:8443/path", want: "example.com"},
		{name: "ipv6_bracketed_with_port_no_scheme", raw: "[::1]:8443/path", want: "::1"},
		{name: "ipv6_bracketed_with_scheme_and_port", raw: "https://[2001:db8::1]:8080/api", want: "2001:db8::1"},
		{name: "ipv6_bare_literal", raw: "2001:DB8::1", want: "2001:db8::1"},
		{name: "path_only_returns_empty", raw: "/only/path", want: ""},
		{name: "empty_and_whitespace", raw: "   \t\n ", want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NormalizeDomain(tc.raw); got != tc.want {
				t.Errorf("NormalizeDomain(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}
