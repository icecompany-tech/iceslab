package awgports

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestDNATFlowInventory(t *testing.T) {
	p := preparePortFixture(101, time.Now().UTC())
	q := p.Reservation
	row := "ipv4 2 udp 17 30 src=198.51.100.4 dst=192.0.2.10 sport=50000 dport=31001 src=10.77.0.2 dst=198.51.100.4 sport=41001 dport=50000 [ASSURED] mark=0 use=2"
	other := strings.Replace(row, "192.0.2.10", "192.0.2.11", 1)
	outbound := "ipv4 2 udp 17 100 src=10.77.0.2 dst=198.51.100.4 sport=41001 dport=50000 src=198.51.100.4 dst=192.0.2.10 sport=50000 dport=31001 mark=0 use=1"
	for i, tc := range []struct {
		input string
		count int
		want  error
	}{
		{"", 0, nil}, {row, 1, ErrPortConflict}, {other, 1, nil}, {outbound, 1, ErrPortConflict},
		{strings.Replace(row, "dport=31001", "dport=31002", 1), 1, ErrPortConflict},
		{strings.Replace(row, "dport=31001", "dport=31003", 1), 1, nil},
		{strings.Replace(row, "src=10.77.0.2", "src=10.77.0.6", 1), 1, ErrPortConflict},
		{strings.Replace(row, "udp 17", "tcp 6", 1), 1, nil},
		{strings.Replace(row, "udp 17", "udp 6", 1), 1, ErrPortCheckUncertain},
		{other, 2, ErrPortCheckUncertain}, {other, 0, ErrPortCheckUncertain},
		{"", 1, ErrPortCheckUncertain}, {other + "\ntruncated", 2, ErrPortCheckUncertain},
		{strings.Split(other, " [ASSURED]")[0] + " dport=31001", 1, ErrPortCheckUncertain},
		{strings.Split(other, " src=10.77")[0], 1, ErrPortCheckUncertain},
		{other + "\n" + row, 2, ErrPortConflict},
		{strings.Replace(other, "udp 17", "tcp 6", 1) + " dport=123", 1, ErrPortCheckUncertain},
	} {
		err := scanFlows(context.Background(), q, strings.NewReader(tc.input), tc.count, io.Discard)
		if !errors.Is(err, tc.want) {
			t.Fatalf("case %d unexpected inventory verdict %v", i, err)
		}
	}
}

func TestDNATStableTuples(t *testing.T) {
	r := preparePortFixture(101, time.Now().UTC()).Reservation
	row := "ipv4 2 udp 17 30 src=198.51.100.4 dst=192.0.2.11 sport=50000 dport=31001 src=10.77.0.2 dst=198.51.100.4 sport=41001 dport=50000 zone=2 use=2"
	signature := func(s string) [32]byte {
		h := sha256.New()
		if err := scanFlows(t.Context(), r, strings.NewReader(s), 1, h); err != nil {
			t.Fatal(err)
		}
		return [32]byte(h.Sum(nil))
	}
	if signature(row) != signature(strings.Replace(row, "17 30", "17 28", 1)) {
		t.Fatal("timer altered tuple")
	}
	for _, change := range [][2]string{{"zone=2", "zone=1"}, {"50000", "50001"}, {"10.77.0.2", "10.77.0.6"}, {"192.0.2.11", "192.0.2.12"}} {
		if signature(row) == signature(strings.ReplaceAll(row, change[0], change[1])) {
			t.Fatal("unnoticed tuple replacement")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(scanFlows(ctx, r, strings.NewReader(row), 1, io.Discard), context.Canceled) {
		t.Fatal("cancelled inventory accepted")
	}
}
