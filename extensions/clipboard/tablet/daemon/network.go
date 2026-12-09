package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/grandcat/zeroconf"
)

var tailIPv4 = netip.MustParsePrefix("100.64.0.0/10")
var tailIPv6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

func tailAddress(ip netip.Addr) bool { return tailIPv4.Contains(ip) || tailIPv6.Contains(ip) }

type networkPath struct {
	iface  net.Interface
	local  netip.Addr
	prefix netip.Prefix
	tail   bool
}

func networkPaths() []networkPath {
	var paths []networkPath
	ifaces, _ := net.Interfaces()
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			netIP, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(netIP.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			ones, bits := netIP.Mask.Size()
			if ones <= 0 || bits != ip.BitLen() {
				continue
			}
			tail := iface.Name == "tailscale0"
			if tail != tailAddress(ip) || !tail && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() {
				continue
			}
			paths = append(paths, networkPath{iface: iface, local: ip, prefix: netip.PrefixFrom(ip, ones), tail: tail})
		}
	}
	return paths
}

func allowedRoute(local, remote net.Addr) bool {
	l, lOK := local.(*net.TCPAddr)
	r, rOK := remote.(*net.TCPAddr)
	if !lOK || !rOK {
		return false
	}
	dst, src := l.AddrPort().Addr().Unmap().WithZone(""), r.AddrPort().Addr().Unmap().WithZone("")
	if dst.IsLoopback() {
		return src.IsLoopback()
	}
	for _, path := range networkPaths() {
		if path.local != dst || l.Zone != "" && l.Zone != path.iface.Name || r.Zone != "" && r.Zone != path.iface.Name {
			continue
		}
		if path.tail {
			return tailAddress(src) && src.Is4() == dst.Is4()
		}
		if !tailAddress(src) && (src.IsPrivate() || src.IsLinkLocalUnicast()) && path.prefix.Contains(src) {
			return true
		}
	}
	return false
}

// Userspace Tailscale can forward to the tablet without a tailscale0 interface.
// These self addresses are display hints only and never participate in admission.
func tailscaleSelfAddresses() []string {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://local-tailscaled.sock/localapi/v0/status?peers=false", nil)
	if err != nil {
		return nil
	}
	transport := http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", "/run/tailscale/tailscaled.sock")
		},
		DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: 8192,
	}
	response, err := transport.RoundTrip(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	const limit = 256 << 10
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	var status struct {
		BackendState string
		TailscaleIPs []netip.Addr
		Self         struct {
			Online       *bool
			TailscaleIPs []netip.Addr
		}
	}
	if err != nil || len(body) > limit || json.Unmarshal(body, &status) != nil ||
		status.BackendState != "Running" || (status.Self.Online != nil && !*status.Self.Online) {
		return nil
	}
	var addresses []string
	for _, ip := range append(status.TailscaleIPs, status.Self.TailscaleIPs...) {
		ip = ip.Unmap()
		if tailAddress(ip) && ip.Zone() == "" {
			addresses = append(addresses, ip.String())
		}
	}
	return addresses
}

func pairingAddresses() string {
	var addresses []string
	for _, path := range networkPaths() {
		// IPv6 link-local literals require an interface name on the desktop.
		if !path.local.Is6() || !path.local.IsLinkLocalUnicast() {
			route := "LAN"
			switch {
			case path.tail:
				route = "Tailscale"
			case strings.HasPrefix(path.iface.Name, "usb"):
				route = "USB"
			case strings.HasPrefix(path.iface.Name, "wlan"), strings.HasPrefix(path.iface.Name, "mlan"):
				route = "Wi-Fi"
			}
			addresses = append(addresses, route+"  "+path.local.String())
		}
	}
	for _, ip := range tailscaleSelfAddresses() {
		addresses = append(addresses, "Tailscale  "+ip)
	}
	slices.Sort(addresses)
	return strings.Join(slices.Compact(addresses), " · ")
}

func advertise(ctx context.Context, port int, id string) {
	changes := systemChanges(ctx, watchNetwork, 10*time.Second)
	var server *zeroconf.Server
	defer func() {
		if server != nil {
			server.Shutdown()
		}
	}()
	name, _ := os.Hostname()
	var previous string
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-changes:
		case <-retry:
		}
		retry = nil
		var ifaces []net.Interface
		var ips, keys []string
		seen := make(map[int]bool)
		for _, path := range networkPaths() {
			if path.tail || path.iface.Flags&net.FlagMulticast == 0 {
				continue
			}
			if !seen[path.iface.Index] {
				ifaces = append(ifaces, path.iface)
				seen[path.iface.Index] = true
			}
			ips = append(ips, path.local.String())
			keys = append(keys, fmt.Sprintf("%d/%s", path.iface.Index, path.local))
		}
		slices.Sort(keys)
		current := strings.Join(keys, " ")
		if server != nil && current == previous {
			continue
		}
		if server != nil {
			server.Shutdown()
			server = nil
		}
		if len(ifaces) == 0 {
			continue
		}
		var err error
		server, err = zeroconf.RegisterProxy(name+" "+id, "_rmuc._tcp", "local.", port, name, ips, []string{"v=2", "id=" + id}, ifaces)
		previous = current
		if err != nil {
			retry = time.After(10 * time.Second)
		}
	}
}
