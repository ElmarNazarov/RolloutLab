package lab

import (
	"context"
	"net"
	"slices"
	"sort"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// The worker joins every lab network so it can drive the lab, and it may share its process with the
// API server (serve --worker). A wildcard listener would then accept connections from untrusted lab
// guests on the worker's lab-network address. ControlListenAddrs turns the listen address into
// concrete addresses that exclude every lab network, computed before any lab exists in this
// process, so nothing the control plane serves is reachable from a lab (RL-FR-11, RL-NFR-12).

// labSubnets lists the subnets of every lab network on the engine (including leftovers).
func labSubnets(ctx context.Context, c *DockerClient) ([]*net.IPNet, error) {
	nets, err := c.NetworkList(ctx, LabelLab)
	if err != nil {
		return nil, err
	}
	var out []*net.IPNet
	for _, n := range nets {
		for _, cfg := range n.IPAM.Config {
			if _, sn, err := net.ParseCIDR(cfg.Subnet); err == nil {
				out = append(out, sn)
			}
		}
	}
	return out, nil
}

func inAny(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// controlAddrs returns host:port for every usable local address outside the lab subnets.
func controlAddrs(ips []net.IP, labNets []*net.IPNet, port string, v4, v6 bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, ip := range ips {
		is4 := ip.To4() != nil
		if (is4 && !v4) || (!is4 && !v6) || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() {
			continue
		}
		if inAny(ip, labNets) {
			continue
		}
		a := net.JoinHostPort(ip.String(), port)
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		// IPv4 before IPv6, otherwise by address order of discovery.
		return net.ParseIP(hostOf(out[i])).To4() != nil && net.ParseIP(hostOf(out[j])).To4() == nil
	})
	return out
}

func hostOf(a string) string {
	h, _, _ := net.SplitHostPort(a)
	return h
}

// explicitControlAddr accepts a concrete listen address unless it lies on a lab network. A host
// name is resolved with lookup and refused when it does not resolve or when any of its addresses
// lies on a lab network, so the guarantee does not rest on what the name happens to mean. It
// returns the checked addresses, so the listener binds exactly what was checked.
func explicitControlAddr(ctx context.Context, listen string, labNets []*net.IPNet,
	lookup func(ctx context.Context, host string) ([]net.IPAddr, error)) ([]string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "listen address %q", listen)
	}
	onLab := domain.E(domain.CodePolicyDenied, "listen address %s is on a lab network; the control plane must not be reachable from labs", listen)
	if ip := net.ParseIP(host); ip != nil {
		if inAny(ip, labNets) {
			return nil, onLab
		}
		return []string{listen}, nil
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ips, err := lookup(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, domain.E(domain.CodePolicyDenied, "listen host %q does not resolve; cannot prove it is outside every lab network (use an IP address)", host)
	}
	var out []string
	for _, a := range ips {
		if inAny(a.IP, labNets) {
			return nil, onLab
		}
		// Bind the checked address itself: resolving the name again at bind time could yield an
		// address that was never checked (RL-FR-11, RL-NFR-12).
		if hp := net.JoinHostPort(a.IP.String(), port); !slices.Contains(out, hp) {
			out = append(out, hp)
		}
	}
	return out, nil
}

// ControlListenAddrs resolves the API listen address for a process that drives Docker labs. A
// wildcard host ("", 0.0.0.0, ::) becomes the current non-lab interface addresses; a concrete
// address is refused when it lies on a lab network. Call it before the worker creates labs.
func ControlListenAddrs(ctx context.Context, c *DockerClient, listen string) ([]string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "listen address %q", listen)
	}
	labNets, err := labSubnets(ctx, c)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "list lab networks")
	}
	ip := net.ParseIP(host)
	if host != "" && (ip == nil || !ip.IsUnspecified()) {
		return explicitControlAddr(ctx, listen, labNets, nil)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "interface addresses")
	}
	var ips []net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			ips = append(ips, n.IP)
		}
	}
	v4 := host == "" || ip.To4() != nil || ip.Equal(net.IPv6unspecified) // "::" listens dual-stack
	v6 := host == "" || ip.To4() == nil
	out := controlAddrs(ips, labNets, port, v4, v6)
	if len(out) == 0 {
		return nil, domain.E(domain.CodeInternal, "no non-lab interface address to listen on")
	}
	return out, nil
}

// ControlListeners opens the control-plane listeners for listen. With a Docker engine (d != nil)
// the address is resolved by ControlListenAddrs whether or not this process runs in a container:
// on a host, lab bridges' gateway addresses lie inside lab subnets and are excluded the same way.
// Without an engine the address is used as is. On error no listener stays open. serve calls this
// before its worker creates any lab (RL-FR-11, RL-NFR-12).
func ControlListeners(ctx context.Context, d *DockerRuntime, listen string) ([]net.Listener, []string, error) {
	addrs := []string{listen}
	if d != nil && d.C != nil {
		var err error
		if addrs, err = ControlListenAddrs(ctx, d.C, listen); err != nil {
			return nil, nil, err
		}
	}
	lns := make([]net.Listener, 0, len(addrs))
	for _, a := range addrs {
		var lc net.ListenConfig
		ln, err := lc.Listen(ctx, "tcp", a)
		if err != nil {
			for _, l := range lns {
				_ = l.Close()
			}
			return nil, nil, domain.Wrap(domain.CodeInternal, err, "listen %s", a)
		}
		lns = append(lns, ln)
	}
	return lns, addrs, nil
}
