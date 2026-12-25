package discovery

import (
	"net"
	"net/netip"
	"testing"

	pionmDNS "github.com/pion/mdns/v2"
)

// The virtual-interface filter is the part of discovery that is pure logic, and
// the part that goes wrong silently: an advertisement on a Docker bridge is
// invisible to the other machine.
func TestUsableAddr(t *testing.T) {
	// 172.20.x is a real LAN range and must stay usable, which is why the
	// blocklist names Docker's actual defaults rather than all of 172.16/12.
	usable := []string{"192.168.1.20", "10.0.0.5", "172.20.10.3", "203.0.113.9"}
	for _, a := range usable {
		if !usableAddr(a) {
			t.Errorf("%s was rejected as unusable", a)
		}
	}
	unusable := []string{
		"127.0.0.1",       // loopback
		"169.254.1.1",     // link-local
		"0.0.0.0",         // unspecified
		"224.0.0.251",     // multicast
		"172.17.0.2",      // Docker's default bridge
		"10.88.0.3",       // podman
		"192.168.65.2",    // Docker Desktop
		"not an address",  // garbage
	}
	for _, a := range unusable {
		if usableAddr(a) {
			t.Errorf("%s was accepted as usable", a)
		}
	}
}

func TestIsVirtualInterface(t *testing.T) {
	virtual := []string{"docker0", "veth1a2b", "br-1234", "virbr0", "vmnet8", "vboxnet0", "tun0", "utun3", "tailscale0", "wg0"}
	for _, name := range virtual {
		if !isVirtualInterface(name) {
			t.Errorf("%s was not recognised as virtual", name)
		}
	}
	physical := []string{"en0", "en1", "eth0", "wlan0", "Wi-Fi", "Ethernet"}
	for _, name := range physical {
		if isVirtualInterface(name) {
			t.Errorf("%s was wrongly called virtual", name)
		}
	}
}

func TestParseTXT(t *testing.T) {
	// The records the receiver advertises, as they arrive.
	txt := parseTXT([]pionmDNS.TXTEntry{
		pionmDNS.NewTXTString("ver", "1"),
		pionmDNS.NewTXTString("name", "Jie's Mac"),
		pionmDNS.NewTXTString("port", "8471"),
	})
	if txt["ver"] != "1" || txt["name"] != "Jie's Mac" || txt["port"] != "8471" {
		t.Errorf("parsed %v", txt)
	}
}

// A name with punctuation must still make a valid DNS label: a failed
// advertisement is a receiver nobody can find.
func TestSanitizeInstance(t *testing.T) {
	cases := map[string]string{
		"Jie's Mac":     "Jie's-Mac",
		"My.Mac/Studio": "My-Mac-Studio",
		"":              "vmic",
	}
	for in, want := range cases {
		if got := sanitizeInstance(in); got != want {
			t.Errorf("sanitizeInstance(%q) = %q, want %q", in, got, want)
		}
	}
	// A very long name is cut to a label's limit.
	long := ""
	for i := 0; i < 100; i++ {
		long += "a"
	}
	if got := sanitizeInstance(long); len(got) > 63 {
		t.Errorf("a %d-character name was not cut to 63", len(got))
	}
}

// The advertised peers' list is ordered, so the UI's rows are stable.
func TestPeerListOrdering(t *testing.T) {
	b := &Browser{peers: map[string]Peer{}}
	b.peers["a"] = Peer{Key: "a", Name: "Zulu", Addr: "10.0.0.2:1"}
	b.peers["b"] = Peer{Key: "b", Name: "Alpha", Addr: "10.0.0.3:1"}
	b.peers["c"] = Peer{Key: "c", Name: "Alpha", Addr: "10.0.0.1:1"}
	got := b.snapshotLocked()
	if len(got) != 3 {
		t.Fatalf("%d peers", len(got))
	}
	if got[0].Addr != "10.0.0.1:1" || got[1].Addr != "10.0.0.3:1" || got[2].Name != "Zulu" {
		t.Errorf("order %v", got)
	}
}

// Interface listing must not fail outright on a machine with unusual interfaces,
// and must never return a loopback or virtual address.
func TestInterfacesFilters(t *testing.T) {
	ips, err := Interfaces()
	if err != nil {
		t.Skipf("no interfaces to list here: %v", err)
	}
	for _, ip := range ips {
		if !usableAddr(ip.String()) {
			t.Errorf("%s came out of Interfaces but is unusable", ip)
		}
		if ip4 := ip.To4(); ip4 == nil {
			t.Errorf("%s is not IPv4", ip)
		}
	}
}

// pionmDNS is the mDNS package under a short name in this test.
var _ = pionmDNS.TXTEntry{}

var (
	_ = net.ParseIP
	_ = netip.Addr{}
)
