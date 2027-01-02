package model

import "time"

// What a cloud account says about the machines in it, as the dashboard reads
// it: held in memory by internal/fleet, never written down. The one thing that
// reaches the database from here is a machine's name and which machines a
// deploy group holds — both of which are guard's own, kept in step.

// NodeCloud is what the provider says about the instance behind one machine.
//
// Attached to a node on its way out rather than stored with it, so a machine
// whose power went off reads as off and not as whatever a row said last week.
type NodeCloud struct {
	// Account is the name of the cloud account it is in, and Label what the
	// machine is called there.
	Account string `json:"account"`
	Label   string `json:"label,omitempty"`
	// Missing is a link to an instance the account no longer has. Everything
	// below it is then empty.
	Missing bool `json:"missing,omitempty"`

	Status       string `json:"status,omitempty"`
	PowerStatus  string `json:"power_status,omitempty"`
	ServerStatus string `json:"server_status,omitempty"`

	Region             string  `json:"region,omitempty"`
	Plan               string  `json:"plan,omitempty"`
	OS                 string  `json:"os,omitempty"`
	VCPUs              int     `json:"vcpu_count,omitempty"`
	RAMMB              int     `json:"ram_mb,omitempty"`
	DiskGB             int     `json:"disk_gb,omitempty"`
	AllowedBandwidthGB int     `json:"allowed_bandwidth_gb,omitempty"`
	MonthlyCost        float64 `json:"monthly_cost,omitempty"`

	PublicIP   string `json:"public_ip,omitempty"`
	PublicIPv6 string `json:"public_ipv6,omitempty"`
	// PrivateIP is a private address the provider names without saying which
	// network it is on. Empty whenever Networks holds the address, because the
	// same number twice reads as two numbers.
	PrivateIP string        `json:"private_ip,omitempty"`
	Networks  []NodeNetwork `json:"networks,omitempty"`
	Firewall  *NodeFirewall `json:"firewall,omitempty"`
	// Volumes are the disks attached to it besides its own. VolumesError is why
	// they could not be read, without which an empty list says "none".
	Volumes      []CloudVolume `json:"volumes,omitempty"`
	VolumesError string        `json:"volumes_error,omitempty"`

	// Error is why the last read failed, and ReadAt when the last good one was.
	// Both are empty while the reading is fresh: a time that moved every few
	// seconds would make every answer a different answer, and the dashboard
	// redraws what changed.
	Error  string     `json:"error,omitempty"`
	ReadAt *time.Time `json:"read_at,omitempty"`
}

// NodeNetwork is one private network a machine is on, and its address there.
type NodeNetwork struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Subnet string `json:"subnet,omitempty"`
	Region string `json:"region,omitempty"`
	// IP is empty while the provider is still handing one out.
	IP string `json:"ip,omitempty"`
	// Machines is how many instances are on this network, watched or not.
	Machines int `json:"machines"`
}

// NodeFirewall is the firewall group in front of a machine.
type NodeFirewall struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Rules is nil when the provider would not say, which is not the same as a
	// group with no rules in it.
	Rules *int `json:"rules,omitempty"`
}

// CloudAccount is one account's machines and what they are connected to: the
// answer behind the networks sheet, and what the store keeps names and deploy
// groups in step with.
type CloudAccount struct {
	AccountID int64  `json:"account_id"`
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	// Read is false until the account has answered once. An empty list from an
	// account nobody has read is not an account with nothing in it.
	Read      bool            `json:"read"`
	Networks  []CloudNetwork  `json:"networks"`
	Firewalls []CloudFirewall `json:"firewalls"`
	Instances []CloudInstance `json:"instances"`
	Volumes   []CloudVolume   `json:"volumes"`
	// Error and ReadAt, the same bargain NodeCloud makes: set only when what is
	// here is older than it should be.
	Error  string     `json:"error,omitempty"`
	ReadAt *time.Time `json:"read_at,omitempty"`
	// NetworksError, FirewallsError and VolumesError are the lists that can be
	// refused on their own — a key may be allowed to see machines and not
	// networks. The machines still know which network they are on by id.
	NetworksError  string `json:"networks_error,omitempty"`
	FirewallsError string `json:"firewalls_error,omitempty"`
	VolumesError   string `json:"volumes_error,omitempty"`
	// Unsure is a reading in which at least one machine's networks could not be
	// asked about. Good enough to draw, not good enough to conclude from it that
	// a machine has left one.
	Unsure bool `json:"-"`
}

// CloudNetwork is one private network (VPC) in one account.
type CloudNetwork struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Subnet string `json:"subnet,omitempty"`
	Region string `json:"region,omitempty"`
}

// CloudFirewall is one firewall group.
type CloudFirewall struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Rules int    `json:"rules"`
}

// CloudVolume is one block storage: a disk that is on one machine at a time, or
// on none.
type CloudVolume struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Region      string  `json:"region,omitempty"`
	SizeGB      int     `json:"size_gb,omitempty"`
	Kind        string  `json:"kind,omitempty"`
	Status      string  `json:"status,omitempty"`
	MonthlyCost float64 `json:"monthly_cost,omitempty"`
	Bootable    bool    `json:"bootable,omitempty"`
	// InstanceID is the instance it is on and InstanceName what the provider
	// calls that one. Both empty when it is on none.
	InstanceID   string `json:"instance_id,omitempty"`
	InstanceName string `json:"instance_name,omitempty"`
}

// CloudInstance is one machine in an account, watched by guard or not.
type CloudInstance struct {
	ID string `json:"id"`
	// Name is what guard would call it: its label, or the hostname when nobody
	// gave it one. Empty when it has neither.
	Name         string `json:"name"`
	Status       string `json:"status,omitempty"`
	PowerStatus  string `json:"power_status,omitempty"`
	ServerStatus string `json:"server_status,omitempty"`
	Region       string `json:"region,omitempty"`
	Plan         string `json:"plan,omitempty"`
	OS           string `json:"os,omitempty"`
	PublicIP     string `json:"public_ip,omitempty"`
	PublicIPv6   string `json:"public_ipv6,omitempty"`
	PrivateIP    string `json:"private_ip,omitempty"`
	// Networks are the VPCs it is attached to and the address it holds in each.
	Networks   []CloudAttachment `json:"networks,omitempty"`
	FirewallID string            `json:"firewall_id,omitempty"`
	// NodeID and NodeName are the machine already watching it, if there is one.
	NodeID   int64  `json:"node_id,omitempty"`
	NodeName string `json:"node_name,omitempty"`
}

// CloudAttachment is one instance on one network.
type CloudAttachment struct {
	ID string `json:"id"`
	IP string `json:"ip,omitempty"`
}

// On says whether an instance is on one network.
func (i CloudInstance) On(networkID string) bool {
	for _, network := range i.Networks {
		if network.ID == networkID {
			return true
		}
	}
	return false
}

// CloudName is what guard calls something the provider lets people leave
// unnamed. A network with no description is still a network with a range, and
// "VPC 10.1.96.0/20" is one somebody can recognise.
func CloudName(kind, name, detail string) string {
	if name != "" {
		return name
	}
	if detail != "" {
		return kind + " " + detail
	}
	return kind
}

// ProviderName trims a name from a provider to what a machine may be called.
// Theirs may be longer than guard's own limit, and a machine that cannot be
// renamed because its name is long is stuck with the old one.
func ProviderName(name string) string {
	const limit = 80
	if len(name) <= limit {
		return name
	}
	cut := 0
	for at := range name {
		if at > limit {
			break
		}
		cut = at
	}
	return name[:cut]
}
