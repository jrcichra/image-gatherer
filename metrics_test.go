package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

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

	if err := run(ctx, c, 2, m); err != nil {
		t.Fatalf("run failed: %v", err)
	}

	resp, err := http.Get(fmt.Sprintf("http://%s/metrics", addr.String()))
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
		`image_gatherer_runs_total{status="success"} 1`,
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
