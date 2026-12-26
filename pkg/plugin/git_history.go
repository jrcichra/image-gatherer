package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/sideband"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/storage/memory"
)

// commitHashes lists the newest commits on a branch, newest first, following
// first parents. It asks the server for commits only (the tree:0 filter), so
// the cost does not depend on what the repo holds. go-git's CloneOptions has no
// filter, and a shallow clone without one downloads every file in the range:
// repos with large committed files ran the pod out of memory.
func commitHashes(ctx context.Context, url, branch string, auth transport.AuthMethod, depth int) (_ []string, err error) {
	ep, err := transport.NewEndpoint(url)
	if err != nil {
		return nil, err
	}
	cl, err := client.NewClient(ep)
	if err != nil {
		return nil, err
	}
	sess, err := cl.NewUploadPackSession(ep, auth)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, sess.Close()) }()

	adv, err := sess.AdvertisedReferencesContext(ctx)
	if err != nil {
		return nil, err
	}
	head, ok := adv.References["refs/heads/"+branch]
	if !ok {
		return nil, fmt.Errorf("branch %q not found", branch)
	}
	if !adv.Capabilities.Supports(capability.Filter) || !adv.Capabilities.Supports(capability.Shallow) {
		return nil, errors.New("git server does not support commit-only shallow fetches")
	}

	req := packp.NewUploadPackRequestFromCapabilities(adv.Capabilities)
	req.Wants = append(req.Wants, head)
	req.Depth = packp.DepthCommits(depth)
	req.Filter = packp.FilterTreeDepth(0)
	for _, c := range []capability.Capability{capability.Shallow, capability.Filter} {
		if err := req.Capabilities.Set(c); err != nil {
			return nil, err
		}
	}
	resp, err := sess.UploadPack(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Close()

	var pack io.Reader = resp
	switch {
	case req.Capabilities.Supports(capability.Sideband64k):
		pack = sideband.NewDemuxer(sideband.Sideband64k, resp)
	case req.Capabilities.Supports(capability.Sideband):
		pack = sideband.NewDemuxer(sideband.Sideband, resp)
	}
	store := memory.NewStorage()
	if err := packfile.UpdateObjectStorage(store, pack); err != nil {
		return nil, err
	}

	var hashes []string
	for h := head; len(hashes) < depth; {
		c, err := object.GetCommit(store, h)
		if errors.Is(err, plumbing.ErrObjectNotFound) && len(hashes) > 0 {
			break // the shallow boundary
		}
		if err != nil {
			return nil, err
		}
		hashes = append(hashes, h.String())
		if len(c.ParentHashes) == 0 {
			break
		}
		h = c.ParentHashes[0]
	}
	return hashes, nil
}
