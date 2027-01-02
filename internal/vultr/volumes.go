// Block storage: the disks that are not a machine's own, which can be put on one
// machine and later on another.
//
// Made, grown and deleted in the provider's console, and only ever moved from
// here: an attach and a detach lose nothing that is on the disk, and the other
// three either start a bill or end somebody's data.

package vultr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// Volume is one block storage.
type Volume struct {
	ID string `json:"id"`
	// Label is what somebody called it, and is often empty: the provider does
	// not ask for one.
	Label  string `json:"label"`
	Region string `json:"region"`
	SizeGB int    `json:"size_gb"`
	// Kind is what the disk is made of, in words.
	Kind string `json:"kind,omitempty"`
	// Status is "active", or "pending" while it is still being made.
	Status      string  `json:"status"`
	MonthlyCost float64 `json:"monthly_cost,omitempty"`
	// Bootable is a disk a machine can start from, which is one it may have.
	Bootable bool `json:"bootable,omitempty"`
	// InstanceID is the machine it is on. One at most: a disk is on one machine
	// at a time. Empty when it is on none.
	InstanceID    string `json:"instance_id,omitempty"`
	InstanceLabel string `json:"instance_label,omitempty"`
}

type vultrVolume struct {
	ID            string  `json:"id"`
	Label         string  `json:"label"`
	Region        string  `json:"region"`
	SizeGB        int     `json:"size_gb"`
	BlockType     string  `json:"block_type"`
	Status        string  `json:"status"`
	Cost          float64 `json:"cost"`
	Bootable      bool    `json:"bootable"`
	InstanceID    string  `json:"attached_to_instance"`
	InstanceLabel string  `json:"attached_to_instance_label"`
}

// volumeKinds are the provider's words for its two disks, in everybody else's.
var volumeKinds = map[string]string{"high_perf": "NVMe", "storage_opt": "HDD"}

func (v vultrVolume) volume() Volume {
	kind, known := volumeKinds[v.BlockType]
	if !known {
		kind = v.BlockType
	}
	return Volume{
		ID: v.ID, Label: strings.TrimSpace(v.Label), Region: v.Region, SizeGB: v.SizeGB,
		Kind: kind, Status: v.Status, MonthlyCost: v.Cost, Bootable: v.Bootable,
		InstanceID: v.InstanceID, InstanceLabel: strings.TrimSpace(v.InstanceLabel),
	}
}

// Volumes lists the account's block storage, by name.
func (c *Client) Volumes(ctx context.Context, apiKey string) ([]Volume, error) {
	var out []Volume
	err := c.paged(ctx, apiKey, "/v2/blocks", func(raw []byte) (string, error) {
		var page struct {
			Blocks []vultrVolume `json:"blocks"`
			nextCursor
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", fmt.Errorf("vultr answered something unreadable: %w", err)
		}
		for _, v := range page.Blocks {
			out = append(out, v.volume())
		}
		return page.Meta.Links.Next, nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(a, b int) bool {
		if x, y := strings.ToLower(out[a].Label), strings.ToLower(out[b].Label); x != y {
			return x < y
		}
		return out[a].ID < out[b].ID
	})
	return out, nil
}

// Volume reads one.
func (c *Client) Volume(ctx context.Context, apiKey, volumeID string) (Volume, error) {
	var answer struct {
		Block vultrVolume `json:"block"`
	}
	if err := c.vultr(ctx, apiKey, http.MethodGet, c.volumeAddress(volumeID), &answer); err != nil {
		return Volume{}, err
	}
	return answer.Block.volume(), nil
}

// AttachVolume puts a volume on a machine that keeps running. live is said here
// and below because without it the provider restarts the machine to do either.
func (c *Client) AttachVolume(ctx context.Context, apiKey, volumeID, instanceID string) error {
	body := map[string]any{"instance_id": instanceID, "live": true}
	return c.call(ctx, apiKey, http.MethodPost, c.volumeAddress(volumeID)+"/attach", body, nil)
}

// DetachVolume takes a volume off whichever machine it is on, while that machine
// keeps running. The provider is told the volume and not the machine, so a
// caller that means one machine has to look first.
func (c *Client) DetachVolume(ctx context.Context, apiKey, volumeID string) error {
	return c.call(ctx, apiKey, http.MethodPost, c.volumeAddress(volumeID)+"/detach", map[string]any{"live": true}, nil)
}

func (c *Client) volumeAddress(volumeID string) string {
	return c.base + "/v2/blocks/" + url.PathEscape(volumeID)
}
