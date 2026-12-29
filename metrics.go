package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

type metrics struct {
	registry             *prometheus.Registry
	runsTotal            *prometheus.CounterVec
	runDurationSeconds   prometheus.Histogram
	lastRunTimestamp     prometheus.Gauge
	containersConfigured prometheus.Gauge
	containersResolved   *prometheus.CounterVec
}

func newMetrics() *metrics {
	reg := prometheus.NewRegistry()
	m := &metrics{
		registry: reg,
		runsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "image_gatherer_runs_total",
			Help: "Total number of gather runs by status.",
		}, []string{"status"}),
		runDurationSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "image_gatherer_run_duration_seconds",
			Help: "Duration of gather runs in seconds.",
			// DefBuckets top out at 10s; runs resolve dozens of containers
			// (registry listings, git fetches) and routinely take longer,
			// which would collapse everything into +Inf.
			Buckets: []float64{0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600},
		}),
		lastRunTimestamp: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "image_gatherer_last_run_timestamp_seconds",
			Help: "Unix timestamp of the last completed gather run.",
		}),
		containersConfigured: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "image_gatherer_containers_configured",
			Help: "Number of containers configured in the current run.",
		}),
		containersResolved: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "image_gatherer_containers_resolved_total",
			Help: "Total number of container tag resolutions by container, plugin, and status.",
		}, []string{"container", "plugin", "status"}),
	}
	reg.MustRegister(
		m.runsTotal,
		m.runDurationSeconds,
		m.lastRunTimestamp,
		m.containersConfigured,
		m.containersResolved,
	)
	return m
}

func (m *metrics) handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

func (m *metrics) startServer(ctx context.Context, addr string) (net.Addr, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", m.handler())
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("metrics server shutdown error", "err", err)
		}
	}()
	go func() {
		slog.Info("starting metrics server", "addr", ln.Addr().String())
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics server error", "err", err)
		}
	}()
	return ln.Addr(), nil
}
