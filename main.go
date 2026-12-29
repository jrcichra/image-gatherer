package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/jrcichra/image-gatherer/pkg/config"
	"github.com/jrcichra/image-gatherer/pkg/plugin"
)

type cfg struct {
	ConfigFile  string
	Interval    time.Duration
	Concurrency int
	MetricsAddr string
}

func main() {
	var cfg cfg

	flag.StringVar(&cfg.ConfigFile, "config", "config.yaml", "path to configuration file")
	flag.DurationVar(&cfg.Interval, "interval", time.Minute*5, "interval for runs")
	flag.IntVar(&cfg.Concurrency, "concurrency", 8, "max input plugins resolved at once")
	flag.StringVar(&cfg.MetricsAddr, "metrics-addr", ":9090", "address to serve Prometheus metrics on (empty to disable)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c := config.LoadConfigOrDie(cfg.ConfigFile)

	if err := validateConfig(c); err != nil {
		slog.Error("invalid config", "err", err)
		os.Exit(1)
	}

	m := newMetrics()
	if cfg.MetricsAddr != "" {
		if _, err := m.startServer(ctx, cfg.MetricsAddr); err != nil {
			slog.Error("failed to start metrics server", "addr", cfg.MetricsAddr, "err", err)
			os.Exit(1)
		}
	}

	st := newRunState()
	for {
		slog.Info("starting run")
		if err := run(ctx, c, cfg.Concurrency, m, st); err != nil {
			slog.Error("run failed", "err", err)
		}
		slog.Info("run complete, sleeping", "interval", cfg.Interval)
		select {
		case <-ctx.Done():
			slog.Info("shutting down")
			return
		case <-time.After(cfg.Interval):
		}
	}
}

func validateConfig(c config.Config) error {
	if _, err := plugin.NewOutputPlugin(c.Output.PluginName, c.Output.Options); err != nil {
		return fmt.Errorf("output: %w", err)
	}
	for name, entry := range c.Containers {
		if entry.Pin != "" {
			continue
		}
		if _, err := plugin.NewInputPlugin(entry.PluginName, entry.Options); err != nil {
			return fmt.Errorf("container %s: %w", name, err)
		}
		if _, err := resolveInterval(entry); err != nil {
			return fmt.Errorf("container %s: %s: %w", name, resolveIntervalOption, err)
		}
	}
	return nil
}

// resolveIntervalOption is a per-container option overriding the global
// -interval for a single container: resolve at most once per interval and
// keep the previously resolved value until the next due run. Useful for
// registries with strict rate limits (e.g. anonymous Docker Hub).
const resolveIntervalOption = "resolve_interval"

// registryCooldown is how long a registry is left alone after a temporary
// (e.g. rate-limit) error from it. The per-container resolve_interval is the
// main throttle; this is the safety net that keeps a throttled registry from
// being re-hit on every run.
const registryCooldown = 10 * time.Minute

// runState carries state across gather-loop iterations: when each container
// was last attempted (for resolve_interval) and which registries are cooling
// down after temporary errors. lastAttempt is only touched by the main loop
// goroutine; cooldowns are written from resolution goroutines, hence the
// mutex.
type runState struct {
	mu          sync.Mutex
	lastAttempt map[string]time.Time
	cooldowns   map[string]time.Time
}

func newRunState() *runState {
	return &runState{
		lastAttempt: map[string]time.Time{},
		cooldowns:   map[string]time.Time{},
	}
}

// mayTry reports whether a container is due for resolution: either no
// interval is set, or at least interval has passed since its last attempt.
func (s *runState) mayTry(name string, interval time.Duration, now time.Time) bool {
	if interval <= 0 {
		return true
	}
	last, ok := s.lastAttempt[name]
	return !ok || now.Sub(last) >= interval
}

// markAttempt records that resolution of this container was started. Failed
// attempts count too: the point is bounding request rate, and a failure that
// retried immediately would defeat the interval.
func (s *runState) markAttempt(name string, now time.Time) {
	s.lastAttempt[name] = now
}

// cooled reports whether a registry is within its cooldown window.
func (s *runState) cooled(registry string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	until, ok := s.cooldowns[registry]
	return ok && now.Before(until)
}

// noteTempError starts (or extends) the cooldown for a registry.
func (s *runState) noteTempError(registry string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cooldowns[registry] = now.Add(registryCooldown)
}

// noteSuccess clears any cooldown for a registry.
func (s *runState) noteSuccess(registry string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cooldowns, registry)
}

// registryKey returns the host a container's resolutions hit, used to group
// rate-limit cooldowns: git plugins by their repo URL host, everything else
// by container registry (defaulting to docker.io like the docker CLI).
func registryKey(entry config.Container) string {
	if entry.PluginName == "git" {
		if u, err := url.Parse(entry.Options["url"]); err == nil && u.Host != "" {
			return u.Host
		}
		return "git"
	}
	host, _, _ := strings.Cut(entry.Name, "/")
	if host == "" || !(strings.ContainsAny(host, ".:") || host == "localhost") {
		return "docker.io"
	}
	return host
}

// resolveInterval parses the per-container resolve_interval option. Empty or
// missing means "use the global -interval".
func resolveInterval(entry config.Container) (time.Duration, error) {
	s := entry.Options[resolveIntervalOption]
	if s == "" {
		return 0, nil
	}
	return time.ParseDuration(s)
}

func run(ctx context.Context, c config.Config, concurrency int, m *metrics, st *runState) (runErr error) {
	start := time.Now()
	// Per-run count of container resolution failures; drives the
	// success/partial/error status of the run counter below.
	var containerFailures atomic.Int64
	if m != nil {
		m.containersConfigured.Set(float64(len(c.Containers)))
		defer func() {
			m.runDurationSeconds.Observe(time.Since(start).Seconds())
			m.lastRunTimestamp.SetToCurrentTime()
			switch {
			case runErr != nil:
				m.runsTotal.WithLabelValues("error").Inc()
			case containerFailures.Load() > 0:
				// Run completed, but some containers failed to resolve and
				// their previous pins carried over.
				m.runsTotal.WithLabelValues("partial").Inc()
			default:
				m.runsTotal.WithLabelValues("success").Inc()
			}
		}()
	}

	outp, err := plugin.NewOutputPlugin(c.Output.PluginName, c.Output.Options)
	if err != nil {
		return err
	}

	if err := outp.Open(ctx, c.Output.Options); err != nil {
		return fmt.Errorf("failed to open output: %w", err)
	}

	var wg sync.WaitGroup
	// Bounds how many registries and git servers are asked at once.
	sem := make(chan struct{}, concurrency)
	for name, entry := range c.Containers {
		name, entry := name, entry
		if entry.Pin != "" {
			slog.Info("pinning container", "name", name, "pin", entry.Pin)
			separator := ":"
			if strings.Contains(entry.Pin, "sha256") {
				separator = "@"
			}
			// pins always override whatever was loaded from the previous output
			outp.Add(name, fmt.Sprintf("%s%s%s", entry.Name, separator, entry.Pin))
			if m != nil {
				m.containersResolved.WithLabelValues(name, entry.PluginName, "pinned").Inc()
			}
			continue
		}
		now := time.Now()
		reg := registryKey(entry)
		if st.cooled(reg, now) {
			slog.Debug("registry cooling down after temporary error, skipping", "name", name, "registry", reg)
			if m != nil {
				m.containersResolved.WithLabelValues(name, entry.PluginName, "skipped").Inc()
			}
			continue
		}
		interval, err := resolveInterval(entry)
		if err != nil {
			// validateConfig rejects invalid values at startup, so this only
			// fires for direct run() callers. Fail open: resolve every run.
			slog.Warn("invalid resolve_interval, resolving every run", "name", name, "err", err)
			interval = 0
		}
		if !st.mayTry(name, interval, now) {
			slog.Debug("resolve_interval not elapsed, skipping", "name", name, "interval", interval.String())
			if m != nil {
				m.containersResolved.WithLabelValues(name, entry.PluginName, "skipped").Inc()
			}
			continue
		}
		st.markAttempt(name, now)
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			p, err := plugin.NewInputPlugin(entry.PluginName, entry.Options)
			if err != nil {
				slog.Error("failed to create input plugin, skipping", "name", name, "err", err)
				containerFailures.Add(1)
				if m != nil {
					m.containersResolved.WithLabelValues(name, entry.PluginName, "error").Inc()
				}
				return
			}
			tag, err := p.GetTag(ctx, entry.Name, entry.Options)
			if err != nil {
				slog.Error("failed to resolve tag, skipping", "name", name, "err", err)
				containerFailures.Add(1)
				var terr *transport.Error
				if errors.As(err, &terr) && terr.Temporary() {
					st.noteTempError(reg, time.Now())
					slog.Warn("temporary registry error, cooling down registry", "name", name, "registry", reg, "cooldown", registryCooldown.String())
				}
				if m != nil {
					m.containersResolved.WithLabelValues(name, entry.PluginName, "error").Inc()
				}
				return
			}
			slog.Info("resolved tag", "name", name, "tag", tag)
			st.noteSuccess(reg)
			outp.Add(name, tag)
			if m != nil {
				m.containersResolved.WithLabelValues(name, entry.PluginName, "success").Inc()
			}
		}()
	}
	wg.Wait()
	return outp.Close(ctx, c.Output.Options)
}
