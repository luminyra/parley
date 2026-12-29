// Package settings holds the environment contract shared by Parley's commands.
package settings

import (
	"os"
	"strings"

	"github.com/luminyra/conf"
	"github.com/luminyra/veto"
)

// Env preserves the direct-variable contract. Empty values keep defaults,
// and an unrelated *_FILE variable must never trigger a file read.
func Env() conf.Source {
	return conf.Lookup("PARLEY", func(key string) (string, bool) {
		v := os.Getenv(key)
		return v, v != "" && !strings.HasSuffix(key, "_FILE")
	})
}

// Control authenticates the private API between the two processes.
type Control struct {
	Key string `env:"RTC_KEY" secret:"true"`
}

func (c Control) Validate() error {
	return veto.Field("PARLEY_RTC_KEY", len(c.Key), veto.Min(32))
}
