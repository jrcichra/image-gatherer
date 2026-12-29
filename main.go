package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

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

	for {
		slog.Info("starting run")
		if err := run(ctx, c, cfg.Concurrency, m); err != nil {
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
	}
	return nil
}

func run(ctx context.Context, c config.Config, concurrency int, m *metrics) (runErr error) {
	start := time.Now()
	if m != nil {
		m.containersConfigured.Set(float64(len(c.Containers)))
		defer func() {
			m.runDurationSeconds.Observe(time.Since(start).Seconds())
			m.lastRunTimestamp.SetToCurrentTime()
			if runErr != nil {
				m.runsTotal.WithLabelValues("error").Inc()
			} else {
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
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			p, err := plugin.NewInputPlugin(entry.PluginName, entry.Options)
			if err != nil {
				slog.Error("failed to create input plugin, skipping", "name", name, "err", err)
				if m != nil {
					m.containersResolved.WithLabelValues(name, entry.PluginName, "error").Inc()
				}
				return
			}
			tag, err := p.GetTag(ctx, entry.Name, entry.Options)
			if err != nil {
				slog.Error("failed to resolve tag, skipping", "name", name, "err", err)
				if m != nil {
					m.containersResolved.WithLabelValues(name, entry.PluginName, "error").Inc()
				}
				return
			}
			slog.Info("resolved tag", "name", name, "tag", tag)
			outp.Add(name, tag)
			if m != nil {
				m.containersResolved.WithLabelValues(name, entry.PluginName, "success").Inc()
			}
		}()
	}
	wg.Wait()
	return outp.Close(ctx, c.Output.Options)
}
