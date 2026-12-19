package chain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestGREKernelFenceOwnedAtomicBatches(t *testing.T) {
	ctx := t.Context()
	cfg, ip, spec := greFixture(t)
	m := newTestGRE(t, cfg)
	gate, err := NewGREKernelGate(m, spec)
	if err != nil {
		t.Fatal(err)
	}
	var batch, table string
	var owner string
	writes, fail := 0, false
	run := func(_ context.Context, input string, args ...string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "-j list tables":
			if table == "" {
				return []byte(`{"nftables":[]}`), nil
			}
			return fmt.Appendf(nil, `{"nftables":[{"table":{"family":"inet","name":%q}}]}`, table), nil
		case "-j list table inet " + table:
			return fmt.Appendf(nil, `{"nftables":[{"table":{"family":"inet","name":%q,"comment":%q}}]}`, table, owner), nil
		case "-f -":
			if fail {
				return nil, errors.New("synthetic nft transaction refusal")
			}
			if writes == 0 && ip.link != nil {
				t.Fatal("installed routing before closed fence")
			}
			state, err := m.load()
			if err != nil {
				return nil, err
			}
			writes++
			batch = input
			table = "iceslab_gre_" + strings.ReplaceAll(spec.LinkID.String(), "-", "")
			owner = fmt.Sprintf("iceslab-gre-v1:%s:gre-l3:172.23.197.1:172.23.197.2", state.Owner)
			return nil, nil
		default:
			return nil, errors.New("unexpected nft command")
		}
	}
	gate.run = run
	fail = true
	if _, err := m.prepare(ctx, 7, spec, gate); err == nil || ip.link != nil || len(ip.rules) != 0 {
		t.Fatalf("failed fence did not block kernel routing: %v", err)
	}
	fail = false
	path, err := m.prepare(ctx, 7, spec, gate)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`iifname "gre-l3" drop`, `oifname "gre-l3" drop`, `icmp type { echo-request, echo-reply } return`,
		`ip saddr 172.23.197.1 ip daddr 172.23.197.2 drop`, `type filter hook forward priority -150; policy accept;`} {
		if !strings.Contains(batch, want) {
			t.Errorf("closed fence lacks %q", want)
		}
	}
	if strings.Contains(batch, "@lease") {
		t.Fatal("prepare opened data plane")
	}
	deadline := time.Now().Add(10 * time.Second)
	if err := gate.SelectGRE(ctx, path, deadline); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(batch, "delete table inet "+table+"\ncreate table inet ") || strings.Count(batch, "@lease meta time <") != 2 ||
		strings.Count(batch, "ip protocol { tcp, udp }") != 2 ||
		!strings.Contains(batch, `172.23.197.2 timeout `) || strings.Contains(batch, "ct state") {
		t.Fatalf("wrong atomic leased fence:\n%s", batch)
	}
	if err := gate.SelectGRE(ctx, path, deadline.Add(time.Second)); err != nil || writes != 2 {
		t.Fatalf("duplicate moved expiry: writes=%d err=%v", writes, err)
	}
	restarted, err := NewGREKernelGate(m, spec)
	if err != nil {
		t.Fatal(err)
	}
	restarted.run = run
	if err := restarted.BlockGRE(ctx); err != nil || strings.Contains(batch, "@lease") || writes != 3 {
		t.Fatalf("new process did not close previous lease: writes=%d err=%v", writes, err)
	}
	owner = "foreign"
	if err := restarted.BlockGRE(ctx); !errors.Is(err, ErrGREConflict) || writes != 3 {
		t.Fatalf("foreign table was modified: writes=%d err=%v", writes, err)
	}
}
