// Package config reads settings from the environment.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"
)

type Config struct {
	DatabaseURL string
	// DBSecretARN, when set, is where the database password is read from.
	DBSecretARN string
	HTTPAddr    string
	SeedOrders  bool // demo data, for local runs only
}

func Load() (Config, error) {
	c := Config{
		DatabaseURL: os.Getenv("DATABASE_URL"),
		DBSecretARN: os.Getenv("DB_SECRET_ARN"),
		HTTPAddr:    os.Getenv("HTTP_ADDR"),
		SeedOrders:  os.Getenv("SEED_ORDERS") == "true",
	}
	if c.DatabaseURL == "" {
		return Config{}, errors.New("DATABASE_URL is required")
	}
	if c.HTTPAddr == "" {
		c.HTTPAddr = ":8080"
	}
	return c, nil
}

// Worker holds the worker's own settings.
type Worker struct {
	ERPBaseURL  string
	Concurrency int
	ERPTimeout  time.Duration
	DrainGrace  time.Duration // must stay below the orchestrator's stop timeout
	Lease       time.Duration
	StopTimeout time.Duration // how long the orchestrator waits before SIGKILL
}

// What a drain needs after the grace period.
const (
	writeMargin = 5 * time.Second // recording the results
	flushMargin = 3 * time.Second // exporting the last traces
)

func LoadWorker() (Worker, error) {
	w := Worker{ERPBaseURL: os.Getenv("ERP_BASE_URL"), Concurrency: 4}
	if w.ERPBaseURL == "" {
		return Worker{}, errors.New("ERP_BASE_URL is required")
	}
	if v := os.Getenv("CONCURRENCY"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return Worker{}, fmt.Errorf("CONCURRENCY must be a positive number, got %q", v)
		}
		w.Concurrency = n
	}
	for _, d := range []struct {
		name     string
		target   *time.Duration
		fallback time.Duration
	}{
		{"ERP_TIMEOUT", &w.ERPTimeout, 10 * time.Second},
		{"DRAIN_GRACE", &w.DrainGrace, 20 * time.Second},
		{"LEASE", &w.Lease, 30 * time.Second},
		{"STOP_TIMEOUT", &w.StopTimeout, 30 * time.Second},
	} {
		*d.target = d.fallback
		if v := os.Getenv(d.name); v != "" {
			parsed, err := time.ParseDuration(v)
			if err != nil || parsed <= 0 {
				return Worker{}, fmt.Errorf("%s must be a positive duration, got %q", d.name, v)
			}
			*d.target = parsed
		}
	}
	// A call must be able to finish inside a drain, and a drain inside a lease,
	// or a healthy worker loses jobs it is still sending.
	if !(w.ERPTimeout < w.DrainGrace && w.DrainGrace < w.Lease) {
		return Worker{}, errors.New("need ERP_TIMEOUT < DRAIN_GRACE < LEASE")
	}
	// The lease also covers a slow claim before the call and a slow write after
	// it. Or a healthy worker could lose a job the ERP already has.
	if w.ERPTimeout+2*writeMargin >= w.Lease {
		return Worker{}, errors.New("need ERP_TIMEOUT + 10s < LEASE")
	}
	if w.DrainGrace+writeMargin+flushMargin >= w.StopTimeout {
		return Worker{}, errors.New("need DRAIN_GRACE + 8s < STOP_TIMEOUT")
	}
	return w, nil
}
