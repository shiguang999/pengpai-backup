package main

import (
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
)

func lanCand(name string, idx int, cidr string, up, loop bool) lanAddrCandidate {
	ip, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	ones, _ := ipnet.Mask.Size()
	return lanAddrCandidate{Interface: name, Index: idx, IP: ip, Mask: ipnet.Mask, Up: up, Loopback: loop, PrefixLength: ones}
}

func TestSelectLANAddressesOrdersAndFilters(t *testing.T) {
	// Deliberately unsorted input: wired Ethernet and Wi-Fi must both be
	// advertised, Hyper-V/VPN addresses are kept but ranked after real private
	// LAN addresses, and APIPA/loopback/down interfaces are dropped.
	input := []lanAddrCandidate{
		lanCand("vEthernet (Default Switch)", 40, "172.20.10.1/20", true, false),
		lanCand("Ethernet 2", 7, "169.254.10.20/16", true, false), // APIPA: excluded
		lanCand("Ethernet 3", 8, "203.0.113.5/24", true, false),   // public unicast: late
		lanCand("WLAN", 14, "192.168.1.108/24", true, false),
		lanCand("Ethernet", 5, "10.0.0.5/24", true, false),
		lanCand("Loopback Pseudo-Interface 1", 1, "127.0.0.1/8", true, true),
		lanCand("Ethernet 4", 2, "192.168.50.2/24", false, false), // down: excluded
		lanCand("tun0", 30, "100.64.0.5/10", true, false),
		lanCand("docker0", 20, "172.17.0.1/16", true, false),  // virtual private: after physical private
		lanCand("WLAN", 14, "fe80::1/64", true, false),        // IPv6: excluded
		lanCand("Ethernet 5", 9, "0.0.0.0/0", true, false),    // unspecified: excluded
		lanCand("Ethernet 6", 10, "224.0.0.1/4", true, false), // multicast: excluded
		lanCand("Ethernet 7", 11, "240.0.0.1/4", true, false), // reserved: excluded
	}
	got := selectLANAddresses(input)
	var hosts []string
	for _, a := range got {
		hosts = append(hosts, a.IP)
	}
	want := []string{
		"10.0.0.5",      // RFC1918 physical, lowest ifIndex
		"192.168.1.108", // RFC1918 physical (Wi-Fi)
		"172.17.0.1",    // RFC1918 virtual, lower ifIndex than vEthernet
		"172.20.10.1",   // RFC1918 virtual
		"203.0.113.5",   // public physical
		"100.64.0.5",    // non-RFC1918 virtual/tunnel
	}
	if !reflect.DeepEqual(hosts, want) {
		t.Fatalf("hosts = %v, want %v (all=%+v)", hosts, want, got)
	}
	// Detailed fields for diagnostics.
	if got[0].Interface != "Ethernet" || got[0].Index != 5 || got[0].PrefixLength != 24 || got[0].CIDR != "10.0.0.5/24" || !got[0].RFC1918 || got[0].Virtual {
		t.Errorf("Ethernet entry wrong: %+v", got[0])
	}
	if !got[2].Virtual || got[2].CIDR != "172.17.0.1/16" {
		t.Errorf("docker0 entry should be marked virtual with prefix: %+v", got[2])
	}
	if got[4].RFC1918 || got[4].Virtual {
		t.Errorf("public physical entry classification wrong: %+v", got[4])
	}
}

func TestSelectLANAddressesDeterministicAndDeduped(t *testing.T) {
	a := lanCand("Ethernet", 5, "10.0.0.5/24", true, false)
	b := lanCand("WLAN", 14, "192.168.1.108/24", true, false)
	c := lanCand("vEthernet (Default Switch)", 40, "172.20.10.1/20", true, false)
	d := lanCand("vEthernet (dup)", 3, "10.0.0.5/24", true, false) // duplicate IP on virtual
	first := selectLANAddresses([]lanAddrCandidate{a, b, c, d})
	second := selectLANAddresses([]lanAddrCandidate{d, c, b, a})
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("selection depends on input order:\n%+v\n%+v", first, second)
	}
	var ips []string
	for _, x := range first {
		ips = append(ips, x.IP)
	}
	want := []string{"10.0.0.5", "192.168.1.108", "172.20.10.1"}
	if !reflect.DeepEqual(ips, want) {
		t.Fatalf("ips=%v want %v", ips, want)
	}
	if first[0].Index != 5 || first[0].Virtual {
		t.Errorf("duplicate IP should keep the physical interface: %+v", first[0])
	}
	// Empty input never panics and yields an empty (not nil) slice.
	if out := selectLANAddresses(nil); out == nil || len(out) != 0 {
		t.Errorf("nil candidates => %#v, want empty non-nil", out)
	}
}

func TestUsableLANIPv4(t *testing.T) {
	for _, s := range []string{"192.168.1.1", "10.1.2.3", "172.16.0.1", "100.64.0.1", "203.0.113.5", "8.8.8.8"} {
		if !usableLANIPv4(net.ParseIP(s)) {
			t.Errorf("%s should be usable", s)
		}
	}
	for _, s := range []string{"127.0.0.1", "169.254.1.1", "0.0.0.0", "224.0.0.251", "239.1.2.3", "255.255.255.255", "240.0.0.1", "::1", "fe80::1", "not-an-ip"} {
		if usableLANIPv4(net.ParseIP(s)) {
			t.Errorf("%s should not be usable", s)
		}
	}
}

func TestResolveHostDiscoveryModes(t *testing.T) {
	lan := []LANAddress{
		{Interface: "Ethernet", Index: 5, IP: "10.0.0.5", RFC1918: true},
		{Interface: "WLAN", Index: 14, IP: "192.168.1.108", RFC1918: true},
	}
	lister := func() ([]LANAddress, error) { return lan, nil }

	t.Run("auto enumerates", func(t *testing.T) {
		p := resolveHostDiscovery(nil, "", lister)
		if p.Mode != "auto" || p.Source != "interfaces" || !p.AddedArgs || !reflect.DeepEqual(p.Hosts, []string{"10.0.0.5", "192.168.1.108"}) {
			t.Fatalf("plan=%+v", p)
		}
	})
	t.Run("auto keyword", func(t *testing.T) {
		p := resolveHostDiscovery(nil, "AUTO", lister)
		if p.Mode != "auto" || len(p.Hosts) != 2 || !p.AddedArgs {
			t.Fatalf("plan=%+v", p)
		}
	})
	t.Run("off keeps protocol fallback", func(t *testing.T) {
		for _, v := range []string{"off", "OFF", "disabled", "none", "0", "false"} {
			p := resolveHostDiscovery(nil, v, func() ([]LANAddress, error) {
				t.Fatalf("lister must not be called for %q", v)
				return nil, nil
			})
			if p.Mode != "off" || p.AddedArgs || len(p.Hosts) != 0 || p.Source != "disabled" {
				t.Errorf("%q => %+v", v, p)
			}
		}
	})
	t.Run("env list is validated and ordered as given", func(t *testing.T) {
		p := resolveHostDiscovery(nil, "192.168.1.5, 10.0.0.9;169.254.1.1 garbage 192.168.1.5 fe80::1", lister)
		if p.Mode != "env" || p.Source != "environment" || !p.AddedArgs {
			t.Fatalf("plan=%+v", p)
		}
		if !reflect.DeepEqual(p.Hosts, []string{"192.168.1.5", "10.0.0.9"}) {
			t.Errorf("hosts=%v", p.Hosts)
		}
		if p.Warning == "" || !strings.Contains(p.Warning, "3") {
			t.Errorf("expected warning about 3 invalid entries, got %q", p.Warning)
		}
	})
	t.Run("env with no usable address falls back to auto with warning", func(t *testing.T) {
		p := resolveHostDiscovery(nil, "169.254.1.1,not-an-ip", lister)
		if p.Mode != "auto" || !p.AddedArgs || !reflect.DeepEqual(p.Hosts, []string{"10.0.0.5", "192.168.1.108"}) {
			t.Fatalf("plan=%+v", p)
		}
		if p.Warning == "" || !strings.Contains(p.Warning, protocolHostsEnv) {
			t.Errorf("fallback warning missing: %+v", p)
		}
	})
	t.Run("explicit --hosts in ExtraArgs wins over env and lister", func(t *testing.T) {
		p := resolveHostDiscovery([]string{"--settings-file", "x.json", "--hosts", "192.0.2.55,192.0.2.56"}, "off", func() ([]LANAddress, error) {
			t.Fatal("lister must not be called when --hosts is explicit")
			return nil, nil
		})
		if p.Mode != "explicit" || p.Source != "extraArgs" || p.ExplicitArg != "--hosts" || p.AddedArgs {
			t.Fatalf("plan=%+v", p)
		}
		if !reflect.DeepEqual(p.Hosts, []string{"192.0.2.55", "192.0.2.56"}) {
			t.Errorf("display hosts=%v", p.Hosts)
		}
	})
	t.Run("explicit --hosts=value form", func(t *testing.T) {
		p := resolveHostDiscovery([]string{"--hosts=192.0.2.55"}, "192.168.9.9", lister)
		if p.Mode != "explicit" || p.ExplicitArg != "--hosts" || p.AddedArgs || !reflect.DeepEqual(p.Hosts, []string{"192.0.2.55"}) {
			t.Fatalf("plan=%+v", p)
		}
	})
	t.Run("explicit --network-file wins and is not overridden", func(t *testing.T) {
		p := resolveHostDiscovery([]string{"--network-file", "C:\\state\\lan.json"}, "192.168.9.9", lister)
		if p.Mode != "explicit" || p.ExplicitArg != "--network-file" || p.AddedArgs || len(p.Hosts) != 0 {
			t.Fatalf("plan=%+v", p)
		}
	})
	t.Run("no active LAN address keeps fallback", func(t *testing.T) {
		p := resolveHostDiscovery(nil, "", func() ([]LANAddress, error) { return nil, nil })
		if p.Mode != "unavailable" || p.AddedArgs || len(p.Hosts) != 0 || p.Warning == "" {
			t.Fatalf("plan=%+v", p)
		}
	})
	t.Run("lister error keeps fallback with warning", func(t *testing.T) {
		p := resolveHostDiscovery(nil, "", func() ([]LANAddress, error) { return nil, errors.New("boom") })
		if p.Mode != "unavailable" || p.AddedArgs || !strings.Contains(p.Warning, "boom") {
			t.Fatalf("plan=%+v", p)
		}
	})
}

func TestApplyHostDiscoveryArgs(t *testing.T) {
	base := []string{"-B", "-u", "-X", "utf8", "ui_bridge.py", "--root", "/data"}
	plan := resolveHostDiscovery(nil, "192.168.1.5,10.0.0.9", nil)
	got := applyHostDiscoveryArgs(append([]string(nil), base...), plan)
	wantTail := []string{"--hosts", "192.168.1.5,10.0.0.9"}
	if !reflect.DeepEqual(got[len(got)-2:], wantTail) {
		t.Fatalf("args tail=%q, want %q", got[len(got)-2:], wantTail)
	}
	// ui_bridge.py's --hosts is one comma-separated string, never two tokens.
	count := 0
	for _, a := range got {
		if a == "--hosts" {
			count++
		}
	}
	if count != 1 || len(got) != len(base)+2 {
		t.Fatalf("unexpected args: %q", got)
	}
	// off/unavailable/explicit must leave args untouched.
	for _, plan := range []hostDiscoveryPlan{{Mode: "off"}, {Mode: "explicit", ExplicitArg: "--network-file"}, {Mode: "unavailable"}} {
		if out := applyHostDiscoveryArgs(append([]string(nil), base...), plan); !reflect.DeepEqual(out, base) {
			t.Errorf("plan %+v modified args: %q", plan, out)
		}
	}
	// An explicit --hosts list must not gain a second auto --hosts token.
	explicit := resolveHostDiscovery([]string{"--hosts", "192.0.2.55"}, "192.168.1.5", nil)
	if out := applyHostDiscoveryArgs(append([]string{"--hosts", "192.0.2.55"}, base...), explicit); len(out) != len(base)+2 {
		t.Errorf("explicit args grew unexpectedly: %q", out)
	}
}
