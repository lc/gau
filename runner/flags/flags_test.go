package flags

import (
	"testing"

	"github.com/lynxsecurity/viper"
)

func TestDefaultConfigUsesTimeoutFlag(t *testing.T) {
	v := viper.New()
	v.Set("timeout", 15)
	o := &Options{viper: v}

	if got := o.DefaultConfig().Timeout; got != 15 {
		t.Errorf("got timeout %d, want 15", got)
	}
}
