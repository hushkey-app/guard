package model

import "testing"

func TestVPCIsOneWholeHost(t *testing.T) {
	for _, ok := range []string{"http://{vpc}:9000/health", "https://{vpc}/api/health", "http://{vpc}/"} {
		if err := ValidateHealthURL(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	// Anywhere but the whole host it would be a literal brace sent to
	// somebody's server, and a second one would be left unfilled.
	for _, bad := range []string{
		"{vpc}", "{vpc}:9000/health", "/health/{vpc}", "http://x/{vpc}",
		"http://{vpc}.example.com/health", "http://{vpc}:9000/{vpc}", "http://{ip}:9000/health",
	} {
		if err := ValidateHealthURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestVPCIsFilledInPerMachine(t *testing.T) {
	template := DeployTemplate{HealthURL: "http://{vpc}:9000/health"}
	if got := template.ProbeURL(Node{}, "10.1.96.3"); got != "http://10.1.96.3:9000/health" {
		t.Fatalf("aimed at %q", got)
	}
	if got := template.ProbeURL(Node{}, "fd00::3"); got != "http://[fd00::3]:9000/health" {
		t.Fatalf("an IPv6 address was aimed at %q", got)
	}
	// No address is nowhere to ask — never the machine's public one instead.
	if got := template.ProbeURL(Node{Domain: "https://uat.example.com"}, ""); got != "" {
		t.Fatalf("with no private address it was aimed at %q", got)
	}
}

func TestTheVPCAddressIsThePrivateNetworkFirst(t *testing.T) {
	node := Node{
		InternalURL: "http://10.1.96.9:8000",
		Cloud: &NodeCloud{
			PublicIP:  "45.76.1.2",
			PrivateIP: "10.5.0.2",
			Networks:  []NodeNetwork{{ID: "a", IP: "10.9.0.1"}, {ID: "b", IP: "10.1.96.3"}},
		},
	}
	if got := node.VPCAddress("b"); got != "10.1.96.3" {
		t.Fatalf("on the group's network: %q", got)
	}
	if got := node.VPCAddress(""); got != "10.9.0.1" {
		t.Fatalf("with no network named: %q", got)
	}
	node.Cloud.Networks = nil
	if got := node.VPCAddress("b"); got != "10.5.0.2" {
		t.Fatalf("with only an unnetworked private address: %q", got)
	}
	node.Cloud = nil
	if got := node.VPCAddress("b"); got != "10.1.96.9" {
		t.Fatalf("with only a typed private address: %q", got)
	}
	// The public address is never it.
	if got := (Node{Cloud: &NodeCloud{PublicIP: "45.76.1.2"}}).VPCAddress(""); got != "" {
		t.Fatalf("fell back to the public address: %q", got)
	}
}
