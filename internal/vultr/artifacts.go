// What a registry's space is spent on: the images in a repository with their
// dates, the pieces each one is made of, and the one delete that gives space
// back.
//
// It takes both of this provider's APIs again. The account API lists images
// with a push date and says which ones no tag points at; the registry itself
// says which blobs an image is made of, which the account API does not — and
// without that, ten images sharing one base look ten times their size.

package vultr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/hushkey-app/guard/internal/cloud"
)

// Artifacts lists every image in one repository, tagged or not. The image is
// the opaque token Repositories answers with, the same one the delete takes.
func (c *Client) Artifacts(ctx context.Context, apiKey, registryID, image string) ([]cloud.Artifact, error) {
	var out []cloud.Artifact
	path := "/v2/registry/" + url.PathEscape(registryID) + "/repository/" + url.PathEscape(image) + "/artifacts"
	err := c.pagedBy(ctx, apiKey, path, registryPageSize, func(raw []byte) (string, error) {
		var page struct {
			Artifacts []struct {
				Digest string `json:"digest"`
				Size   int64  `json:"size"`
				Pushed string `json:"push_time"`
				Tags   []struct {
					Name   string `json:"name"`
					Pushed string `json:"push_time"`
				} `json:"tags"`
			} `json:"artifacts"`
			nextCursor
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", fmt.Errorf("vultr answered something unreadable: %w", err)
		}
		for _, found := range page.Artifacts {
			artifact := cloud.Artifact{Digest: found.Digest, SizeBytes: found.Size, PushedAt: pushedAt(found.Pushed)}
			for _, tag := range found.Tags {
				artifact.Tags = append(artifact.Tags, tag.Name)
				// An old image given a new tag today was wanted today.
				if at := pushedAt(tag.Pushed); at.After(artifact.PushedAt) {
					artifact.PushedAt = at
				}
			}
			out = append(out, artifact)
		}
		return page.Meta.Links.Next, nil
	})
	return out, err
}

// pushedAt reads the provider's date in the spellings its APIs use. One it
// cannot read is the zero time, and the caller leaves that image alone.
func pushedAt(text string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if at, err := time.Parse(layout, strings.TrimSpace(text)); err == nil && at.Year() > 1970 {
			return at.UTC()
		}
	}
	return time.Time{}
}

// Manifests reads what each named image is made of, a few at a time under one
// token. An image that is gone is left out; any other failure fails the call.
func (c *Client) Manifests(ctx context.Context, reg Registry, repo string, digests []string) (map[string]cloud.Manifest, error) {
	out := make(map[string]cloud.Manifest, len(digests))
	if len(digests) == 0 {
		return out, nil
	}
	token, err := c.token(ctx, reg, repo, "pull")
	if err != nil {
		return nil, err
	}
	// The first failure stops the rest: the answer is already no use, and a
	// registry that has started refusing does not need two hundred more asks.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed error
	)
	slots := make(chan struct{}, tagWorkers)
	for _, digest := range digests {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			manifest, err := c.pieces(ctx, reg, token, repo, digest)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case errors.Is(err, ErrNotFound):
			case err != nil:
				if failed == nil {
					failed = err
				}
				stop()
			default:
				out[digest] = manifest
			}
		}()
	}
	wg.Wait()
	if failed != nil {
		return nil, failed
	}
	return out, context.Cause(ctx)
}

// pieces reads one manifest as the blobs it names, or the images an index does.
func (c *Client) pieces(ctx context.Context, reg Registry, token, repo, digest string) (cloud.Manifest, error) {
	type descriptor struct {
		Digest string `json:"digest"`
		Size   int64  `json:"size"`
	}
	var body struct {
		Config    descriptor   `json:"config"`
		Layers    []descriptor `json:"layers"`
		Manifests []descriptor `json:"manifests"`
	}
	if _, err := c.harborManifest(ctx, reg, token, repo, digest, &body); err != nil {
		return cloud.Manifest{}, err
	}
	manifest := cloud.Manifest{Config: body.Config.Digest}
	if body.Config.Digest != "" {
		manifest.Blobs = append(manifest.Blobs, cloud.Blob(body.Config))
	}
	for _, layer := range body.Layers {
		manifest.Blobs = append(manifest.Blobs, cloud.Blob(layer))
	}
	for _, child := range body.Manifests {
		manifest.Children = append(manifest.Children, child.Digest)
	}
	return manifest, nil
}

// DeleteArtifact removes one image by its digest, and every tag on it. It is
// the registry's own delete, the one DeleteTag ends in, without the lookup:
// the caller has a digest, and asking what a tag means now could answer with
// an image nobody looked at.
func (c *Client) DeleteArtifact(ctx context.Context, reg Registry, repo, digest string) error {
	if !strings.HasPrefix(digest, "sha256:") {
		return fmt.Errorf("%q is not an image digest", digest)
	}
	token, err := c.token(ctx, reg, repo, "pull,delete")
	if err != nil {
		return err
	}
	return c.harbor(ctx, reg, token, http.MethodDelete, "/v2/"+repo+"/manifests/"+digest, nil, nil)
}
