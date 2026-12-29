package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jrcichra/image-gatherer/pkg/config"
)

func TestMetricsRunAndEndpoint(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "output.yaml")
	c := config.Config{
		Containers: map[string]config.Container{
			"pinned-app": {
				Name:       "docker.io/library/nginx",
				PluginName: "semver",
				Pin:        "1.27.0",
			},
			"bad-plugin": {
				Name:       "docker.io/library/busybox",
				PluginName: "nonexistent",
			},
		},
		Output: config.Output{
			PluginName: "file",
			Options:    map[string]string{"name": outFile},
		},
	}

	m := newMetrics()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	addr, err := m.startServer(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("startServer failed: %v", err)
	}

	if err := run(ctx, c, 2, m, newRunState()); err != nil {
		t.Fatalf("run failed: %v", err)
	}

	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(fmt.Sprintf("http://%s/metrics", addr.String()))
	if err != nil {
		t.Fatalf("GET /metrics failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}
	body := string(bodyBytes)

	for _, want := range []string{
		// bad-plugin fails to resolve, so the run is partial, not success.
		`image_gatherer_runs_total{status="partial"} 1`,
		`image_gatherer_containers_configured 2`,
		`image_gatherer_containers_resolved_total{container="pinned-app",plugin="semver",status="pinned"} 1`,
		`image_gatherer_containers_resolved_total{container="bad-plugin",plugin="nonexistent",status="error"} 1`,
		`image_gatherer_run_duration_seconds_count 1`,
		`image_gatherer_last_run_timestamp_seconds `,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q\nfull output:\n%s", want, body)
		}
	}
}

// scrapeMetrics starts a /metrics server for m on a random port, fetches it
// once, and returns the body.
func scrapeMetrics(t *testing.T, m *metrics) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addr, err := m.startServer(ctx, "127.0.0.1:0")
	if err != nil {
		t.Fatalf("startServer failed: %v", err)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(fmt.Sprintf("http://%s/metrics", addr.String()))
	if err != nil {
		t.Fatalf("GET /metrics failed: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body failed: %v", err)
	}
	return string(body)
}

func TestRunStatusError(t *testing.T) {
	c := config.Config{
		Containers: map[string]config.Container{},
		Output: config.Output{
			PluginName: "nonexistent", // fails output plugin creation
			Options:    map[string]string{"name": filepath.Join(t.TempDir(), "output.yaml")},
		},
	}

	m := newMetrics()
	if err := run(context.Background(), c, 1, m, newRunState()); err == nil {
		t.Fatal("expected run to fail with an unknown output plugin")
	}

	body := scrapeMetrics(t, m)
	want := `image_gatherer_runs_total{status="error"} 1`
	if !strings.Contains(body, want) {
		t.Errorf("metrics output missing %q\nfull output:\n%s", want, body)
	}
}

func TestRunStatusSuccessAllPinned(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "output.yaml")
	c := config.Config{
		Containers: map[string]config.Container{
			"pinned-app": {
				Name:       "docker.io/library/nginx",
				PluginName: "semver",
				Pin:        "1.27.0",
			},
		},
		Output: config.Output{
			PluginName: "file",
			Options:    map[string]string{"name": outFile},
		},
	}

	m := newMetrics()
	if err := run(context.Background(), c, 1, m, newRunState()); err != nil {
		t.Fatalf("run failed: %v", err)
	}

	body := scrapeMetrics(t, m)
	for _, want := range []string{
		`image_gatherer_runs_total{status="success"} 1`,
		`image_gatherer_containers_resolved_total{container="pinned-app",plugin="semver",status="pinned"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q\nfull output:\n%s", want, body)
		}
	}
}

func TestResolveIntervalSkipsSecondRun(t *testing.T) {
	outFile := filepath.Join(t.TempDir(), "output.yaml")
	c := config.Config{
		Containers: map[string]config.Container{
			"slow-app": {
				Name:       "docker.io/library/busybox",
				PluginName: "nonexistent", // errors if resolved; skipped is silent
				Options:    map[string]string{resolveIntervalOption: "1h"},
			},
		},
		Output: config.Output{
			PluginName: "file",
			Options:    map[string]string{"name": outFile},
		},
	}

	m := newMetrics()
	ctx := context.Background()
	st := newRunState()

	// First run attempts resolution (and errors: unknown plugin).
	if err := run(ctx, c, 1, m, st); err != nil {
		t.Fatalf("first run failed: %v", err)
	}
	// Second run is within the interval: skipped, not re-attempted.
	if err := run(ctx, c, 1, m, st); err != nil {
		t.Fatalf("second run failed: %v", err)
	}

	body := scrapeMetrics(t, m)
	for _, want := range []string{
		`image_gatherer_containers_resolved_total{container="slow-app",plugin="nonexistent",status="error"} 1`,
		`image_gatherer_containers_resolved_total{container="slow-app",plugin="nonexistent",status="skipped"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output missing %q\nfull output:\n%s", want, body)
		}
	}
}

func TestRegistryKey(t *testing.T) {
	tests := []struct {
		name  string
		entry config.Container
		want  string
	}{
		{"docker hub shorthand", config.Container{Name: "library/nginx", PluginName: "semver"}, "docker.io"},
		{"docker hub explicit", config.Container{Name: "docker.io/library/nginx", PluginName: "semver"}, "docker.io"},
		{"ghcr", config.Container{Name: "ghcr.io/jrcichra/foo", PluginName: "semver"}, "ghcr.io"},
		{"local registry", config.Container{Name: "localhost:5000/foo", PluginName: "semver"}, "localhost:5000"},
		{"git url", config.Container{PluginName: "git", Options: map[string]string{"url": "https://github.com/jrcichra/foo.git"}}, "github.com"},
		{"git no url", config.Container{PluginName: "git"}, "git"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := registryKey(tt.entry); got != tt.want {
				t.Errorf("registryKey() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunStateCooldown(t *testing.T) {
	st := newRunState()
	now := time.Now()

	if st.cooled("docker.io", now) {
		t.Error("fresh state should not be cooled")
	}
	st.noteTempError("docker.io", now)
	if !st.cooled("docker.io", now.Add(5*time.Minute)) {
		t.Error("registry should be cooled right after a temp error")
	}
	if st.cooled("ghcr.io", now) {
		t.Error("other registries should not be cooled")
	}
	if !st.cooled("docker.io", now.Add(registryCooldown-time.Second)) {
		t.Error("cooldown should still apply just before expiry")
	}
	if st.cooled("docker.io", now.Add(registryCooldown)) {
		t.Error("cooldown should have expired")
	}
	st.noteSuccess("docker.io")
	if st.cooled("docker.io", now.Add(registryCooldown/2)) {
		t.Error("success should clear the cooldown")
	}
}

func TestRunStateMayTry(t *testing.T) {
	st := newRunState()
	now := time.Now()

	// No interval: always due.
	if !st.mayTry("app", 0, now) {
		t.Error("interval 0 should always allow a try")
	}
	// First attempt: due.
	if !st.mayTry("app", time.Hour, now) {
		t.Error("never-attempted container should be due")
	}
	st.markAttempt("app", now)
	if st.mayTry("app", time.Hour, now.Add(30*time.Minute)) {
		t.Error("should not be due within the interval")
	}
	if !st.mayTry("app", time.Hour, now.Add(time.Hour)) {
		t.Error("should be due once the interval has elapsed")
	}
}
