// The network half of compute: which private networks an account has, which
// firewall groups, and which address a machine holds in each network.
//
// Three lists rather than one, because that is how the provider splits it: an
// instance names its networks and its firewall group by id, and what those are
// called lives in two other answers.

package vultr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"sort"
	"strings"
)

// VPC is one private network in one region.
type VPC struct {
	ID string `json:"id"`
	// Description is what somebody called it, and is often empty: the provider
	// does not ask for one.
	Description string `json:"description"`
	Region      string `json:"region"`
	// Subnet is the network in the one notation people read, "10.1.96.0/20".
	// Empty when the provider has not said both halves of it.
	Subnet string `json:"subnet"`
}

// FirewallGroup is a set of rules applied in front of a machine, outside it.
type FirewallGroup struct {
	ID          string `json:"id"`
	Description string `json:"description"`
	// Rules is how many it holds. A group with none is worth telling apart from
	// a group with twelve: the provider drops everything no rule allows, so an
	// empty group is a machine nobody can reach.
	Rules int `json:"rules"`
}

// VPCs lists the account's private networks, by name.
func (c *Client) VPCs(ctx context.Context, apiKey string) ([]VPC, error) {
	var out []VPC
	err := c.paged(ctx, apiKey, "/v2/vpcs", func(raw []byte) (string, error) {
		var page struct {
			VPCs []struct {
				ID          string `json:"id"`
				Region      string `json:"region"`
				Description string `json:"description"`
				Subnet      string `json:"v4_subnet"`
				Mask        int    `json:"v4_subnet_mask"`
			} `json:"vpcs"`
			nextCursor
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", fmt.Errorf("vultr answered something unreadable: %w", err)
		}
		for _, v := range page.VPCs {
			out = append(out, VPC{
				ID: v.ID, Region: v.Region, Description: strings.TrimSpace(v.Description),
				Subnet: subnetOf(v.Subnet, v.Mask),
			})
		}
		return page.Meta.Links.Next, nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(a, b int) bool {
		if x, y := strings.ToLower(out[a].Description), strings.ToLower(out[b].Description); x != y {
			return x < y
		}
		return out[a].Subnet < out[b].Subnet
	})
	return out, nil
}

func subnetOf(address string, mask int) string {
	address = strings.TrimSpace(address)
	if address == "" || mask <= 0 {
		return ""
	}
	return fmt.Sprintf("%s/%d", address, mask)
}

// FirewallGroups lists the account's firewall groups, by name.
func (c *Client) FirewallGroups(ctx context.Context, apiKey string) ([]FirewallGroup, error) {
	var out []FirewallGroup
	err := c.paged(ctx, apiKey, "/v2/firewalls", func(raw []byte) (string, error) {
		var page struct {
			Groups []struct {
				ID          string `json:"id"`
				Description string `json:"description"`
				RuleCount   int    `json:"rule_count"`
			} `json:"firewall_groups"`
			nextCursor
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", fmt.Errorf("vultr answered something unreadable: %w", err)
		}
		for _, v := range page.Groups {
			out = append(out, FirewallGroup{ID: v.ID, Description: strings.TrimSpace(v.Description), Rules: v.RuleCount})
		}
		return page.Meta.Links.Next, nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(a, b int) bool {
		return strings.ToLower(out[a].Description) < strings.ToLower(out[b].Description)
	})
	return out, nil
}

// InstanceVPCs answers the private address one machine holds in each network it
// is attached to, by network id.
//
// Its own call because the instance list is not good enough for it: there, a
// network carries a "subnet" that reads as an address in the provider's own
// examples and is named as something else, and internal_ip is one value for a
// machine that may be on several networks.
func (c *Client) InstanceVPCs(ctx context.Context, apiKey, instanceID string) (map[string]string, error) {
	out := map[string]string{}
	err := c.paged(ctx, apiKey, "/v2/instances/"+url.PathEscape(instanceID)+"/vpcs", func(raw []byte) (string, error) {
		var page struct {
			VPCs []struct {
				ID        string `json:"id"`
				IPAddress string `json:"ip_address"`
			} `json:"vpcs"`
			nextCursor
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return "", fmt.Errorf("vultr answered something unreadable: %w", err)
		}
		for _, v := range page.VPCs {
			out[v.ID] = usable(v.IPAddress)
		}
		return page.Meta.Links.Next, nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// usable is an address somebody could type, or nothing. A machine that is still
// installing answers 0.0.0.0, and drawn as an address that is one nobody can
// reach.
func usable(address string) string {
	address = strings.TrimSpace(address)
	parsed, err := netip.ParseAddr(address)
	if err != nil || parsed.IsUnspecified() {
		return ""
	}
	return address
}
