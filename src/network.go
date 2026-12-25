package main

import (
	"fmt"
	"net"
	"sort"
	"strings"
)

// This file discovers the local LAN IPv4 addresses that the Python protocol
// bridge should advertise. The bridge has always accepted `--hosts
// ip1,ip2,...`, but the native backend used to pass nothing, so ui_bridge fell
// back to one address chosen by a route lookup to 8.8.8.8. On multi-homed
// Windows hosts (Hyper-V, VPN, iSCSI, Ethernet + Wi-Fi) that single address is
// often not the one a phone on the LAN can reach. We now enumerate every up,
// non-loopback interface, drop unusable addresses and hand the whole list to
// the bridge; `--hosts` bounds KCP listeners and starts one mDNS advertiser per
// address. The first address is the bridge's preferred publication address.

// LANAddress is one usable local IPv4 address considered for advertising.
type LANAddress struct {
	Interface    string `json:"interface"`
	Index        int    `json:"index"`
	IP           string `json:"ip"`
	PrefixLength int    `json:"prefixLength,omitempty"`
	CIDR         string `json:"cidr,omitempty"`
	RFC1918      bool   `json:"rfc1918"`
	Virtual      bool   `json:"virtual,omitempty"`
}

// lanAddrCandidate is the raw observation used by the pure selector. Tests
// build these synthetically; listLANAddresses fills them from net.Interfaces.
type lanAddrCandidate struct {
	Interface    string
	Index        int
	IP           net.IP
	Mask         net.IPMask
	Up           bool
	Loopback     bool
	PrefixLength int
}

// isRFC1918IPv4 reports whether ip is in 10/8, 172.16/12 or 192.168/16.
func isRFC1918IPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	switch {
	case v4[0] == 10:
		return true
	case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
		return true
	case v4[0] == 192 && v4[1] == 168:
		return true
	}
	return false
}

// usableLANIPv4 mirrors the protocol's usable_unicast_ipv4(): only ordinary
// unicast IPv4. Loopback, 0/8, APIPA 169.254/16, multicast (224/4), reserved
// (240/4) and the limited broadcast address are never advertised.
func usableLANIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4.IsLoopback() || v4.IsUnspecified() || v4.IsLinkLocalUnicast() || v4.IsMulticast() || v4.Equal(net.IPv4bcast) {
		return false
	}
	if v4[0] == 0 || v4[0] >= 224 {
		return false
	}
	return true
}

// virtualInterfaceHints marks adapters that are usually virtual switches,
// tunnels or container bridges. They are never excluded (a phone may only be
// reachable through one of them), only ranked after physical-looking adapters
// in the same address class so that the published primary IP is a real LAN NIC
// whenever one exists. Matching is on the interface's short name because Go's
// net package does not expose the adapter description or medium on Windows.
var virtualInterfaceHints = []string{
	"vethernet", "hyper-v", "virtual", "vmware", "vmnet", "virtualbox", "vbox",
	"docker", "veth", "virbr", "br-", "tailscale", "zerotier", "wireguard",
	"openvpn", "hamachi", "teredo", "isatap", "npcap", "bluetooth", "wsl",
	"loopback", "tun", "tap", "wg",
}

func isLikelyVirtualInterface(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	for _, hint := range virtualInterfaceHints {
		if strings.Contains(n, hint) {
			return true
		}
	}
	// WireGuard/OpenVPN adapters are often just "wg0"/"tun0"; the hints above
	// catch those. "br0"/"docker0" style bridges are caught by "br-" only for
	// the docker naming convention; plain Linux bridge names are intentionally
	// left as physical-looking because they may be the only LAN path.
	return false
}

// lanRank orders addresses deterministically:
//
//	0: RFC1918 on a physical-looking adapter
//	1: RFC1918 on a virtual/tunnel adapter
//	2: other unicast IPv4 on a physical-looking adapter
//	3: other unicast IPv4 on a virtual/tunnel adapter
//
// Within a rank, interface index then IP bytes break ties. RFC1918 addresses
// therefore always lead, which keeps the bridge's first (published) host on a
// private LAN instead of a public/VPN address when both exist.
func lanRank(a LANAddress) int {
	rank := 0
	if !a.RFC1918 {
		rank += 2
	}
	if a.Virtual {
		rank++
	}
	return rank
}

// selectLANAddresses is the pure interface-selection helper. It ignores
// down/loopback interfaces and unusable addresses, then returns a
// deterministically ordered, duplicate-free list. Input order never matters.
func selectLANAddresses(candidates []lanAddrCandidate) []LANAddress {
	out := make([]LANAddress, 0, len(candidates))
	for _, c := range candidates {
		if !c.Up || c.Loopback {
			continue
		}
		v4 := c.IP.To4()
		if v4 == nil || !usableLANIPv4(v4) {
			continue
		}
		prefix := c.PrefixLength
		if prefix <= 0 && len(c.Mask) == net.IPv4len {
			prefix, _ = c.Mask.Size()
		}
		ipStr := v4.String()
		addr := LANAddress{
			Interface:    c.Interface,
			Index:        c.Index,
			IP:           ipStr,
			PrefixLength: prefix,
			RFC1918:      isRFC1918IPv4(v4),
			Virtual:      isLikelyVirtualInterface(c.Interface),
		}
		if prefix > 0 {
			addr.CIDR = fmt.Sprintf("%s/%d", ipStr, prefix)
		}
		out = append(out, addr)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := lanRank(out[i]), lanRank(out[j])
		if ri != rj {
			return ri < rj
		}
		if out[i].Index != out[j].Index {
			return out[i].Index < out[j].Index
		}
		if out[i].IP != out[j].IP {
			return out[i].IP < out[j].IP
		}
		return out[i].Interface < out[j].Interface
	})
	// One socket per address is enough; if the same IP appears on multiple
	// interfaces keep the highest-ranked (first) occurrence.
	seen := make(map[string]bool, len(out))
	uniq := out[:0]
	for _, a := range out {
		if seen[a.IP] {
			continue
		}
		seen[a.IP] = true
		uniq = append(uniq, a)
	}
	return uniq
}

// listLANAddressCandidates reads the OS interface table. It is read-only and
// safe to call frequently.
func listLANAddressCandidates() []lanAddrCandidate {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := make([]lanAddrCandidate, 0, len(ifaces))
	for _, iface := range ifaces {
		addrs, aerr := iface.Addrs()
		if aerr != nil {
			continue
		}
		up := iface.Flags&net.FlagUp != 0
		loop := iface.Flags&net.FlagLoopback != 0 || strings.EqualFold(iface.Name, "lo")
		for _, raw := range addrs {
			var ip net.IP
			var mask net.IPMask
			switch a := raw.(type) {
			case *net.IPNet:
				ip, mask = a.IP, a.Mask
			case *net.IPAddr:
				ip = a.IP
			default:
				continue
			}
			if ip == nil || ip.To4() == nil {
				continue
			}
			out = append(out, lanAddrCandidate{
				Interface: iface.Name, Index: iface.Index, IP: ip, Mask: mask, Up: up, Loopback: loop,
			})
		}
	}
	return out
}

// listLANAddresses returns the active LAN IPv4 addresses in advertisement
// order (preferred publication host first).
func listLANAddresses() []LANAddress {
	return selectLANAddresses(listLANAddressCandidates())
}

// lanHostLister is the hook SessionManager uses; tests may replace it through
// SessionConfig.DiscoverLAN.
type lanHostLister func() ([]LANAddress, error)

func defaultLANHostLister() ([]LANAddress, error) {
	return listLANAddresses(), nil
}

const protocolHostsEnv = "PENGPAI_PROTOCOL_HOSTS"

// hostDiscoveryPlan records how the --hosts argument was (or was not) chosen
// for the next protocol launch. It is surfaced in diagnostics and logs.
type hostDiscoveryPlan struct {
	// Mode is one of: auto, env, explicit, off, unavailable.
	Mode string `json:"mode"`
	// Source is one of: interfaces, environment, extraArgs, disabled, none.
	Source string `json:"source"`
	// Hosts is the comma-list that is passed to ui_bridge as --hosts (empty
	// when the protocol's own fallback is kept).
	Hosts []string `json:"hosts,omitempty"`
	// AddedArgs reports whether this backend appended --hosts.
	AddedArgs bool `json:"addedArgs"`
	// ExplicitArg names a user-supplied --hosts/--network-file when present.
	ExplicitArg string `json:"explicitArg,omitempty"`
	// Warning is a non-fatal explanation (e.g. env override ignored).
	Warning string `json:"warning,omitempty"`
}

func isOffToken(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off", "disable", "disabled", "none", "no", "false", "0":
		return true
	}
	return false
}

// explicitHostArg reports whether ExtraArgs already carries --hosts or
// --network-file. Values may be separate tokens or --flag=value.
func explicitHostArg(extraArgs []string) (flag, value string) {
	for i := 0; i < len(extraArgs); i++ {
		a := extraArgs[i]
		name, val, hasEq := strings.Cut(a, "=")
		if name != "--hosts" && name != "--network-file" {
			continue
		}
		if !hasEq && i+1 < len(extraArgs) {
			val = extraArgs[i+1]
		}
		return name, strings.TrimSpace(val)
	}
	return "", ""
}

// parseHostList splits a user/env supplied host list and keeps only usable
// unicast IPv4 literals, preserving the caller's order and de-duplicating.
func parseHostList(raw string) (hosts []string, invalid []string) {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	seen := map[string]bool{}
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		ip := net.ParseIP(f)
		if ip == nil || ip.To4() == nil || !usableLANIPv4(ip) {
			invalid = append(invalid, f)
			continue
		}
		s := ip.To4().String()
		if seen[s] {
			continue
		}
		seen[s] = true
		hosts = append(hosts, s)
	}
	return hosts, invalid
}

// resolveHostDiscovery decides which --hosts value to pass for one launch.
//
// Precedence:
//  1. --hosts/--network-file explicitly in ExtraArgs (cfg.ProtocolArgs or
//     PENGPAI_PROTOCOL_ARGS): never overridden, no automatic --hosts.
//  2. PENGPAI_PROTOCOL_HOSTS: "auto" (or unset) enumerates interfaces; "off"
//     disables the auto argument and keeps the bridge's own fallback; any
//     comma/space separated list of valid IPv4 literals is passed verbatim
//     (order preserved, invalid entries dropped with a warning).
//  3. Automatic enumeration of active LAN IPv4 addresses; when none exist the
//     flag is omitted so the protocol keeps its previous local_address()
//     fallback and reports its own network_unavailable error.
func resolveHostDiscovery(extraArgs []string, envValue string, lister lanHostLister) hostDiscoveryPlan {
	if flag, value := explicitHostArg(extraArgs); flag != "" {
		plan := hostDiscoveryPlan{Mode: "explicit", Source: "extraArgs", ExplicitArg: flag}
		if flag == "--hosts" {
			if hosts, invalid := parseHostList(value); len(hosts) > 0 {
				plan.Hosts = hosts
				if len(invalid) > 0 {
					plan.Warning = fmt.Sprintf("--hosts 中有 %d 个无效或不可用地址已忽略", len(invalid))
				}
			}
		}
		return plan
	}
	raw := strings.TrimSpace(envValue)
	if raw != "" && !strings.EqualFold(raw, "auto") {
		if isOffToken(raw) {
			return hostDiscoveryPlan{Mode: "off", Source: "disabled"}
		}
		hosts, invalid := parseHostList(raw)
		if len(hosts) > 0 {
			plan := hostDiscoveryPlan{Mode: "env", Source: "environment", Hosts: hosts, AddedArgs: true}
			if len(invalid) > 0 {
				plan.Warning = fmt.Sprintf("%s 中有 %d 个无效或不可用地址已忽略", protocolHostsEnv, len(invalid))
			}
			return plan
		}
		// An explicitly supplied override with no usable address must not make
		// the app silently advertise an unrelated interface; fall through to
		// auto-discovery and record the reason.
		plan := autoHostDiscovery(lister)
		plan.Warning = fmt.Sprintf("%s=%q 中没有可用的 IPv4 地址，已回退到自动发现", protocolHostsEnv, truncateRunes(raw, 120))
		return plan
	}
	return autoHostDiscovery(lister)
}

func autoHostDiscovery(lister lanHostLister) hostDiscoveryPlan {
	if lister == nil {
		lister = defaultLANHostLister
	}
	addrs, err := lister()
	plan := hostDiscoveryPlan{Mode: "auto", Source: "interfaces"}
	if err != nil || len(addrs) == 0 {
		plan.Mode = "unavailable"
		plan.Source = "none"
		if err != nil {
			plan.Warning = "枚举本机 IPv4 地址失败（" + err.Error() + "）；协议将使用其内置单地址选择"
		} else {
			plan.Warning = "未发现可用的 LAN IPv4 地址（未启动/仅回环/仅 APIPA 169.254.x.x）；协议将使用其内置单地址选择"
		}
		return plan
	}
	for _, a := range addrs {
		if a.IP != "" {
			plan.Hosts = append(plan.Hosts, a.IP)
		}
	}
	plan.AddedArgs = len(plan.Hosts) > 0
	if len(plan.Hosts) == 0 {
		plan.Mode = "unavailable"
		plan.Source = "none"
		plan.Warning = "未发现可用的 LAN IPv4 地址；协议将使用其内置单地址选择"
	}
	return plan
}

// applyHostDiscoveryArgs appends the automatic --hosts argument. ui_bridge.py
// defines --hosts as one comma-separated string (not nargs), so this must stay
// a single token; the protocol's network_hosts() splits on commas.
func applyHostDiscoveryArgs(args []string, plan hostDiscoveryPlan) []string {
	if !plan.AddedArgs || len(plan.Hosts) == 0 {
		return args
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, args...)
	out = append(out, "--hosts", strings.Join(plan.Hosts, ","))
	return out
}
