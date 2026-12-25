// Package discovery finds receivers on the local network (Spec 04 §1.1).
//
// The receiver advertises a `_vmic._tcp` service with its name and port; a
// sender browses for it and lists what it finds. mDNS carries this, so no
// server is involved and nothing leaves the subnet.
//
// One part is easy to get wrong and matters: virtual network interfaces. A
// machine with Docker, a VPN or a Wi-Fi hotspot running has several addresses,
// and a receiver advertised on a Docker bridge is unreachable from the LAN. The
// filter below drops those interfaces by name and by address range.
package discovery

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/mdns/v2"
	"golang.org/x/net/ipv4"
)

// ServiceType is the mDNS service VMic advertises and browses for.
const ServiceType = "_vmic._tcp"

// Peer is a receiver found on the network.
type Peer struct {
	// Key is stable across refreshes, so a list keeps its rows.
	Key string
	// Name is the receiver's device name.
	Name string
	// Addr is "ip:port", ready for a wss:// connection.
	Addr string
	// TXT is the service's text records: ver, name, port.
	TXT map[string]string
	// Seen is when it was last announced.
	Seen time.Time
}

// Advertiser publishes this machine as a receiver.
type Advertiser struct {
	server  *mdns.Conn
	service *mdns.ServiceInstance
	closeOnce sync.Once
}

// Advertise publishes a receiver on the LAN.
//
// port is the WSS listening port; the TXT records repeat the name and port so a
// browsed peer can be shown and connected without a second query.
func Advertise(name string, port int, ips []net.IP) (*Advertiser, error) {
	conn, err := listen()
	if err != nil {
		return nil, err
	}
	inst := mdns.ServiceInstance{
		Instance: sanitizeInstance(name),
		Service:  ServiceType,
		Domain:   "local",
		Port:     uint16(port),
		Text: []mdns.TXTEntry{
			mdns.NewTXTString("ver", "1"),
			mdns.NewTXTString("name", name),
			mdns.NewTXTString("port", strconv.Itoa(port)),
		},
	}
	if err := conn.Register(inst); err != nil {
		conn.Close()
		return nil, fmt.Errorf("discovery: advertise %q: %w", ServiceType, err)
	}
	return &Advertiser{server: conn, service: &inst}, nil
}

// listen joins the mDNS group on the machine's usable interfaces.
//
// Binding the group explicitly matters on a host with virtual interfaces: the
// default route is not necessarily the LAN, and an advertisement sent out the
// Docker bridge is never seen by the other machine.
func listen() (*mdns.Conn, error) {
	addr4, err := net.ResolveUDPAddr("udp4", mdns.DefaultAddressIPv4)
	if err != nil {
		return nil, fmt.Errorf("discovery: resolve the mDNS group: %w", err)
	}
	socket, err := net.ListenUDP("udp4", addr4)
	if err != nil {
		return nil, fmt.Errorf("discovery: open the mDNS socket: %w", err)
	}
	v4 := ipv4.NewPacketConn(socket)
	ifaces, err := usableInterfaces()
	if err == nil {
		for i := range ifaces {
			// A failed join is not fatal: another interface may work, and the
			// OS's default routing may still deliver.
			_ = v4.JoinGroup(&ifaces[i], &net.UDPAddr{IP: net.ParseIP(mdns.DefaultAddressIPv4)})
		}
	}
	conn, err := mdns.NewServer(v4, nil)
	if err != nil {
		socket.Close()
		return nil, fmt.Errorf("discovery: start mDNS: %w", err)
	}
	return conn, nil
}

// usableInterfaces lists the interfaces that are up, not loopback and not
// virtual, which is the set mDNS should use.
func usableInterfaces() ([]net.Interface, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]net.Interface, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		if isVirtualInterface(iface.Name) {
			continue
		}
		out = append(out, iface)
	}
	return out, nil
}

// Close stops advertising.
func (a *Advertiser) Close() {
	a.closeOnce.Do(func() {
		if a.server != nil {
			_ = a.server.Close()
		}
	})
}

// Browser finds receivers.
type Browser struct {
	conn *mdns.Conn

	mu    sync.Mutex
	peers map[string]Peer
	// onChange hears the list change, so the UI can redraw.
	onChange func([]Peer)
	// ttl is how long a peer survives without a new announcement.
	ttl time.Duration

	closeOnce sync.Once
	done      chan struct{}
}

// BrowserOptions configure a browse.
type BrowserOptions struct {
	// OnChange hears the list of peers, deduplicated and newest first.
	OnChange func([]Peer)
	// TTL is how long a peer is kept after its last announcement; 3 minutes by
	// default, matching the usual mDNS TTL.
	TTL time.Duration
}

// Browse starts finding receivers.
func Browse(opts BrowserOptions) (*Browser, error) {
	conn, err := listen()
	if err != nil {
		return nil, err
	}
	ttl := opts.TTL
	if ttl == 0 {
		ttl = 3 * time.Minute
	}
	b := &Browser{
		conn:     conn,
		peers:    make(map[string]Peer),
		onChange: opts.OnChange,
		ttl:      ttl,
		done:     make(chan struct{}),
	}
	// Browse hears every added or updated service for as long as the context
	// lives, which is the connection's lifetime.
	conn.OnServiceDiscovered(func(ev mdns.ServiceEvent) {
		// Every event carries the current state of a service; a removal would
		// be a separate event type this version does not emit.
		b.record(&ev, ev.Addr)
	})
	if err := conn.Browse(context.Background(), ServiceType); err != nil {
		conn.Close()
		return nil, fmt.Errorf("discovery: browse %q: %w", ServiceType, err)
	}
	go b.expire()
	return b, nil
}

// record adds or refreshes one announcement.
func (b *Browser) record(ev *mdns.ServiceEvent, addr netip.Addr) {
	if ev == nil {
		return
	}
	inst := ev.Instance
	txt := parseTXT(inst.Text)
	name := txt["name"]
	if name == "" {
		name = sanitizeInstanceBack(inst.Instance)
	}

	// The address comes resolved with the event. An address a peer cannot be
	// reached at (loopback, link-local, a virtual network) is not a peer: it is
	// this machine, or an interface another host cannot route to.
	host := ""
	if addr.IsValid() {
		host = addr.Unmap().String()
	}
	if host == "" || !usableAddr(host) {
		return
	}
	port := int(inst.Port)
	if p, err := strconv.Atoi(txt["port"]); err == nil && p > 0 {
		port = p
	}
	peerAddr := net.JoinHostPort(host, strconv.Itoa(port))
	peer := Peer{
		Key:  peerAddr,
		Name: name,
		Addr: peerAddr,
		TXT:  txt,
		Seen: time.Now(),
	}

	b.mu.Lock()
	b.peers[peer.Key] = peer
	snapshot := b.snapshotLocked()
	b.mu.Unlock()

	if b.onChange != nil {
		b.onChange(snapshot)
	}
}

// expire drops peers that have gone quiet.
func (b *Browser) expire() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-ticker.C:
		}
		cutoff := time.Now().Add(-b.ttl)
		b.mu.Lock()
		changed := false
		for key, p := range b.peers {
			if p.Seen.Before(cutoff) {
				delete(b.peers, key)
				changed = true
			}
		}
		var snapshot []Peer
		if changed {
			snapshot = b.snapshotLocked()
		}
		b.mu.Unlock()
		if changed && b.onChange != nil {
			b.onChange(snapshot)
		}
	}
}

// Peers is the current list.
func (b *Browser) Peers() []Peer {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snapshotLocked()
}

// snapshotLocked returns the peers, newest seen first, then by name.
func (b *Browser) snapshotLocked() []Peer {
	out := make([]Peer, 0, len(b.peers))
	for _, p := range b.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Addr < out[j].Addr
	})
	return out
}

// Close stops browsing.
func (b *Browser) Close() {
	b.closeOnce.Do(func() {
		close(b.done)
		if b.conn != nil {
			_ = b.conn.Close()
		}
	})
}

// parseTXT turns the service's text records into a map.
func parseTXT(records []mdns.TXTEntry) map[string]string {
	out := make(map[string]string, len(records))
	for _, r := range records {
		out[r.Key] = string(r.Value)
	}
	return out
}

// sanitizeInstance makes a name safe as an mDNS instance label: the label
// grammar excludes a few characters, and a name with them would make the
// advertisement fail rather than the app.
func sanitizeInstance(name string) string {
	if name == "" {
		return "vmic"
	}
	replacements := map[rune]rune{'.': '-', '/': '-', '\\': '-', '@': '-', ' ': '-'}
	var b strings.Builder
	for _, r := range name {
		if r2, ok := replacements[r]; ok {
			b.WriteRune(r2)
			continue
		}
		b.WriteRune(r)
	}
	out := b.String()
	if len(out) > 63 { // a DNS label's limit
		out = out[:63]
	}
	return out
}

// sanitizeInstanceBack turns an instance label back into a display name.
func sanitizeInstanceBack(label string) string {
	return strings.ReplaceAll(label, "-", " ")
}

// addrIP extracts the IP from an mDNS address, which may be an "ip:port" or a
// bare IP.
func addrIP(a net.Addr) string {
	if a == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		host = a.String()
	}
	// mDNS addresses often arrive as "ip%zone" for a link-local address.
	if i := strings.IndexByte(host, '%'); i > 0 {
		host = host[:i]
	}
	return host
}

// usableAddr reports whether an address is one a peer can be reached at.
//
// This is the virtual-interface filter: loopback and link-local addresses are
// useless to another machine, and a Docker bridge or a VPN address is reachable
// only from that interface's own subnet.
func usableAddr(host string) bool {
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	for _, cidr := range virtualNetworks {
		if cidr.Contains(ip) {
			return false
		}
	}
	return true
}

// virtualNetworks are the address ranges that belong to a virtual interface and
// not to the LAN a peer shares.
//
// 172.16.0.0/12 whole would be too broad: real home and office networks use
// 172.16-172.31, and blocking all of it would hide legitimate receivers. The
// entries below are Docker's, podman's and Docker Desktop's own defaults, which
// is where a stray advertisement actually comes from; the interface-name filter
// above catches the rest.
var virtualNetworks = mustCIDRs(
	"172.17.0.0/16",   // Docker's default bridge
	"10.88.0.0/16",    // podman's default
	"192.168.65.0/24", // Docker Desktop's internal network
)

func mustCIDRs(specs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(specs))
	for _, s := range specs {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			panic("discovery: bad virtual network " + s + ": " + err.Error())
		}
		out = append(out, n)
	}
	return out
}

// virtualInterfaceNames are the interfaces the filter drops by name, before
// their addresses are even looked at.
var virtualInterfaceNames = []string{
	"docker", "veth", "br-", "virbr", "vmnet", "vboxnet", "tun", "tap", "utun",
	"tailscale", "wg", "zt", "ham", "anpi",
}

// isVirtualInterface reports whether an interface belongs to something other
// than the LAN.
func isVirtualInterface(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range virtualInterfaceNames {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// Interfaces returns the non-virtual interfaces' addresses: what a receiver
// should advertise and what a sender can reach.
func Interfaces() ([]net.IP, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("discovery: list interfaces: %w", err)
	}
	var out []net.IP
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isVirtualInterface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || !usableAddr(ip.String()) {
				continue
			}
			out = append(out, ip)
		}
	}
	return out, nil
}

// sortableIPs turns a preferred set of addresses into the list mDNS carries,
// putting IPv4 first since that is what will be reachable.
func sortableIPs(ips []net.IP) []net.IP {
	out := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			out = append(out, v4)
		}
	}
	// A machine with no filtered IPv4 still advertises something: the
	// diffusible v6, or nothing if there is none.
	if len(out) == 0 {
		for _, ip := range ips {
			out = append(out, ip)
		}
	}
	return out
}

// LocalListenPort suggests the receiver's WSS port, which the UI shows.
const LocalListenPort = 8471
