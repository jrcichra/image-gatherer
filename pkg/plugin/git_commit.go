package plugin

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/jrcichra/image-gatherer/pkg/registry"
)

type GitCommit struct{}

var _ InputPlugin = &GitCommit{}

// startDepth/maxDepth bound the incremental commit fetch below: most repos
// match within the first few commits since CI just built HEAD, so we start
// shallow and only pull more history if that guess comes up empty.
const (
	startDepth = 25
	maxDepth   = 1600
)

func (g *GitCommit) GetTag(ctx context.Context, container string, options map[string]string) (string, error) {
	url := options["url"]
	branch := options["branch"]
	username, _ := os.LookupEnv(options["username_env"])
	password, _ := os.LookupEnv(options["password_env"])

	auth, err := buildAuth(username, password, options["ssh"], options["ssh_key_path"])
	if err != nil {
		return "", err
	}

	r, err := registry.NewRegistry(container)
	if err != nil {
		return "", err
	}
	tags, err := r.GetAllTags(ctx, container)
	if err != nil {
		return "", err
	}

	var matchedTag string
	for depth, seen := startDepth, 0; matchedTag == "" && depth <= maxDepth; depth *= 4 {
		hashes, err := commitHashes(ctx, url, branch, auth, depth)
		if err != nil {
			return "", err
		}
		for _, hash := range hashes[min(seen, len(hashes)):] {
			if matchedTag = findMatchingTag(hash, tags); matchedTag != "" {
				break
			}
		}
		if matchedTag != "" || len(hashes) < depth {
			break // found, or that was the whole history
		}
		seen = len(hashes)
		slog.Info("no match within depth, widening", "container", container, "depth", depth)
	}
	if matchedTag == "" {
		return "", fmt.Errorf("no matching container image found within %d commits of %s", maxDepth, branch)
	}

	return fmt.Sprintf("%s:%s", container, matchedTag), nil
}
