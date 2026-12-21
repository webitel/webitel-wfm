package config

import (
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"
)

func serverFlags(t *testing.T, args ...string) *pflag.FlagSet {
	t.Helper()

	fs := pflag.NewFlagSet("wfm", pflag.ContinueOnError)
	registerServiceFlags(fs)

	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}

	return fs
}

func TestNodeIDSurvivesARestart(t *testing.T) {
	first, _ := serverFlags(t).GetString("service.node_id")
	second, _ := serverFlags(t).GetString("service.node_id")

	if first == "" || first != second || !strings.HasPrefix(first, "wfm@") {
		t.Fatalf("node ids %q and %q, want one wfm@<hostname>", first, second)
	}
}

func TestValidate(t *testing.T) {
	valid := func() *Config {
		return &Config{
			Service: Service{NodeID: "wfm@host", Addr: "127.0.0.1:10031"},
			LeaderElection: LeaderElection{
				SessionTTL:      15 * time.Second,
				LockDelay:       time.Second,
				RetryInterval:   10 * time.Second,
				ErrorCooldown:   5 * time.Second,
				MonitorInterval: 5 * time.Second,
			},
			JobTimeout: 5 * time.Minute,
			Forecast:   Forecast{Timeout: 30 * time.Second},
		}
	}

	cfg := valid()
	cfg.Postgres.DSN = "dsn"

	if err := cfg.validate(); err != nil {
		t.Fatalf("valid config refused: %v", err)
	}

	for name, breakIt := range map[string]func(*Config){
		"no node id":         func(c *Config) { c.Service.NodeID = "" },
		"ttl below consul's": func(c *Config) { c.LeaderElection.SessionTTL = 9 * time.Second },
		"ttl above consul's": func(c *Config) { c.LeaderElection.SessionTTL = 25 * time.Hour },
		"no lock delay":      func(c *Config) { c.LeaderElection.LockDelay = 0 },
		"no retry interval":  func(c *Config) { c.LeaderElection.RetryInterval = 0 },
		"no error cooldown":  func(c *Config) { c.LeaderElection.ErrorCooldown = 0 },
		"no monitor":         func(c *Config) { c.LeaderElection.MonitorInterval = 0 },
		"no job timeout":     func(c *Config) { c.JobTimeout = 0 },
		"forecast under 1s":  func(c *Config) { c.Forecast.Timeout = 999 * time.Millisecond },
		"daily rest of 25h":  func(c *Config) { c.DailyRest = 25 * time.Hour },
		"daily rest of 10m":  func(c *Config) { c.DailyRest = 10 * time.Minute },
		"weekly rest of 7d":  func(c *Config) { c.WeeklyRest = 7 * 24 * time.Hour },
		"weekly rest of 10m": func(c *Config) { c.WeeklyRest = 10 * time.Minute },
	} {
		cfg := valid()
		cfg.Postgres.DSN = "dsn"
		breakIt(cfg)

		if err := cfg.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
