package providers

import (
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestFilters_GetParameters(t *testing.T) {
	tests := []struct {
		name       string
		filters    Filters
		forWayback bool
		wantFilter []string
		wantFrom   string
		wantTo     string
	}{
		{
			name:       "empty_filters",
			filters:    Filters{},
			forWayback: true,
			wantFilter: nil,
		},
		{
			name: "wayback_single_match_and_dates",
			filters: Filters{
				From:             "202101",
				To:               "202212",
				MatchStatusCodes: []string{"200"},
				MatchMimeTypes:   []string{"image/svg+xml"},
			},
			forWayback: true,
			wantFilter: []string{"mimetype:image/svg\\+xml", "statuscode:200"},
			wantFrom:   "202101",
			wantTo:     "202212",
		},
		{
			name: "wayback_multi_match_uses_single_OR_regex",
			filters: Filters{
				MatchStatusCodes: []string{"200", "500"},
				MatchMimeTypes:   []string{"text/html", "application/json"},
			},
			forWayback: true,
			wantFilter: []string{
				"mimetype:(text/html|application/json)",
				"statuscode:(200|500)",
			},
		},
		{
			name: "commoncrawl_multi_match_uses_tilde_OR_regex",
			filters: Filters{
				MatchStatusCodes: []string{"200", "302"},
				MatchMimeTypes:   []string{"text/html", "image/svg+xml"},
			},
			forWayback: false,
			wantFilter: []string{
				"~status:^(200|302)$",
				"~mime:^(text/html|image/svg\\+xml)$",
			},
		},
		{
			name: "wayback_and_commoncrawl_exclusions",
			filters: Filters{
				FilterStatusCodes: []string{"404", "302"},
				FilterMimeTypes:   []string{"image/png", "image/svg+xml"},
			},
			forWayback: false,
			wantFilter: []string{
				"!=status:404",
				"!=status:302",
				"!=mime:image/png",
				"!=mime:image/svg+xml",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := tc.filters.GetParameters(tc.forWayback)
			if len(tc.wantFilter) == 0 && tc.wantFrom == "" && tc.wantTo == "" {
				if raw != "" {
					t.Fatalf("GetParameters() = %q, want empty", raw)
				}
				return
			}
			if !strings.HasPrefix(raw, "&") {
				t.Fatalf("GetParameters() = %q, want leading &", raw)
			}
			vals, err := url.ParseQuery(strings.TrimPrefix(raw, "&"))
			if err != nil {
				t.Fatalf("ParseQuery(%q): %v", raw, err)
			}
			if !reflect.DeepEqual(vals["filter"], tc.wantFilter) {
				t.Errorf("filter params = %#v, want %#v", vals["filter"], tc.wantFilter)
			}
			if got := vals.Get("from"); got != tc.wantFrom {
				t.Errorf("from = %q, want %q", got, tc.wantFrom)
			}
			if got := vals.Get("to"); got != tc.wantTo {
				t.Errorf("to = %q, want %q", got, tc.wantTo)
			}
		})
	}
}
