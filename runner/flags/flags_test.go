package flags

import (
	"bytes"
	"strings"
	"testing"

	"github.com/lynxsecurity/viper"
	log "github.com/sirupsen/logrus"
)

// An invalid --from/--to value is silently dropped, and because the filter
// flag is still counted as seen it can also wipe filters from the config
// file. The user must at least be told the value was rejected.
func TestInvalidDateFiltersWarn(t *testing.T) {
	var buf bytes.Buffer
	old := log.StandardLogger().Out
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	v := viper.New()
	v.Set("from", "2024") // not YYYYMM
	o := &Options{viper: v}

	cfg := o.DefaultConfig()
	if cfg.Filters.From != "" {
		t.Fatalf("invalid --from should not be used, got %q", cfg.Filters.From)
	}
	if !strings.Contains(buf.String(), "2024") {
		t.Fatalf("expected a warning about the invalid --from value, got %q", buf.String())
	}
}
