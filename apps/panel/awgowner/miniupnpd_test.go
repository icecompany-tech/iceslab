package awgowner

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/awgprofile"
)

func routerFixture() (Result, RouterNetwork) {
	n := RouterNetwork{Tunnel: "awg0", Inside: "lan0", Peer: netip.MustParseAddr("10.66.66.2"), Client: netip.MustParseAddr("192.168.10.2"), LAN: netip.MustParsePrefix("192.168.10.1/24")}
	p := awgprofile.PortReply{OperationID: uuid.New(), BindingID: uuid.New(), DeviceID: uuid.New(), Generation: 1, Revision: 2, DeliveryRevision: 5, ExternalIP: netip.MustParseAddr("1.1.1.1"), TrustedLANOnly: true, ValidUntil: time.Now().Unix() + 20}
	for _, proto := range []string{"tcp", "udp"} {
		p.Ranges = append(p.Ranges, PortRange{Transport: proto, First: 24011, Last: 24012, PeerFirst: 24011})
	}
	return Result{Action: RouterPorts, DeviceID: p.DeviceID, OperationID: p.OperationID, Revision: p.Revision, DeliveryRevision: p.DeliveryRevision, ports: &portExport{reply: p}}, n
}

func TestMiniUPnPDRouter(t *testing.T) {
	r, n := routerFixture()
	plan, err := r.MiniUPnPD(n)
	if err != nil || !strings.HasSuffix(plan.Config, "allow 24011 192.168.10.2/32 24011\nallow 24012 192.168.10.2/32 24012\ndeny 0-65535 0.0.0.0/0 0-65535\n") || strings.Count(plan.Config, "allow ") != 2 || !strings.Contains(plan.Firewall, "meta time <") || !strings.Contains(plan.Firewall, "flags timeout") {
		t.Fatal("wrong mapping")
	}
	if enc, _ := json.Marshal(plan); string(enc) != "{}" || strings.Contains(fmt.Sprintf("%#v", plan), "192.") {
		t.Fatal("exposed private plan")
	}
	if _, err = r.MiniUPnP(); err == nil {
		t.Fatal("reusable approval")
	}
	for i, mutate := range []func(*RouterNetwork, *awgprofile.PortReply){
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Inside = "lan0\nallow" },
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Inside = "awg0" },
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Tunnel = "awg3" },
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Client = n.LAN.Addr() },
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Peer = n.Client },
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Client = netip.MustParseAddr("192.168.10.255") },
		func(n *RouterNetwork, p *awgprofile.PortReply) { n.Client = netip.MustParseAddr("192.168.11.2") },
		func(n *RouterNetwork, p *awgprofile.PortReply) { p.Ranges = p.Ranges[:1] },
		func(n *RouterNetwork, p *awgprofile.PortReply) { p.Ranges = p.Ranges[1:] },
		func(n *RouterNetwork, p *awgprofile.PortReply) { p.Ranges[1].Last-- },
		func(n *RouterNetwork, p *awgprofile.PortReply) {
			p.Ranges[1].PeerFirst = 31011
			p.Ranges[0].PeerFirst = 31011
		},
		func(n *RouterNetwork, p *awgprofile.PortReply) {
			for j := range p.Ranges {
				p.Ranges[j].First = 5351
				p.Ranges[j].Last = 5351
				p.Ranges[j].PeerFirst = 5351
			}
		},
		func(n *RouterNetwork, p *awgprofile.PortReply) { p.ValidUntil = time.Now().Unix() },
		func(n *RouterNetwork, p *awgprofile.PortReply) { p.TrustedLANOnly = false },
	} {
		bad, local := routerFixture()
		mutate(&local, &bad.ports.reply)
		if got, e := bad.MiniUPnPD(local); e == nil || got != (RouterPlan{}) {
			t.Fatalf("unsafe router plan %d", i)
		}
	}
	single, local := routerFixture()
	for i := range single.ports.reply.Ranges {
		m := &single.ports.reply.Ranges[i]
		m.First = 65535
		m.Last = 65535
		m.PeerFirst = 65535
	}
	if got, e := single.MiniUPnPD(local); e != nil || strings.Count(got.Config, "allow ") != 1 {
		t.Fatal("last port")
	}
	if os.Getenv("ICESLAB_E4_ROUTER_PLAN") == "1" {
		// Only generated lab addresses cross this pipe. No service credentials.
		raw, e := json.Marshal([]any{plan.Config, plan.Firewall, plan.Withdraw, plan.ValidUntil.Unix()})
		if e != nil {
			t.Fatal("plan")
		}
		fmt.Println("PLAN", string(raw))
	}
}
