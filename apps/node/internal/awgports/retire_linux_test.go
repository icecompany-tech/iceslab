package awgports

import (
	"context"
	"encoding/binary"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDNATRetirementPacket(t *testing.T) {
	ns, err := currentNetworkNamespace()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	row, err := newDNATIntent(preparePortFixture(ns, now), uuid.New(), dnatState{Identity: dnatIdentity{Table: 42, Gate: 11, Rules: [32]byte{1}}}, now)
	if err != nil {
		t.Fatal(err)
	}
	change := dnatChange{rows: []dnatIntent{row}}
	for _, gen := range []uint32{0, ^uint32(0)} {
		if _, err := change.packet(gen); err == nil {
			t.Fatal("invalid generation")
		}
	}
	for _, rows := range [][]dnatIntent{nil, {{}}, {row, row}} {
		if _, err := (dnatChange{rows: rows}).packet(17); err == nil {
			t.Fatal("unscoped batch")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(applyDNATChange(ctx, 17, change), context.Canceled) {
		t.Fatal("cancelled command")
	}
	for _, kinds := range [][]uint16{{0xa03, 0xa0e, 0xa03}, {0xa03, 0xa05, 0xa08, 0xa05, 0xa08, 0xa05, 0xa08, 0xa05, 0xa08, 0xa05}} {
		p, err := change.packet(17)
		if err != nil {
			t.Fatal(err)
		}
		order := binary.NativeEndian
		if len(p.pending) != len(kinds) || binary.BigEndian.Uint32(p.data[24:]) != 17 {
			t.Fatal("generation or count")
		}
		var last []byte
		for i, want := range kinds {
			seq := uint32(i + 2)
			start := p.pending[seq]
			h := p.data[start : start+16]
			if order.Uint16(h[4:]) != want || order.Uint32(h[8:]) != seq {
				t.Fatal("operation")
			}
			ack := make([]byte, 36)
			order.PutUint32(ack, 36)
			order.PutUint16(ack[4:], syscall.NLMSG_ERROR)
			order.PutUint32(ack[8:], seq)
			copy(ack[20:], h)
			if i == 0 {
				for _, at := range []int{0, 4, 8, 16, 24, 28} {
					bad := append([]byte(nil), ack...)
					bad[at] ^= 1
					if p.accept(bad) == nil || len(p.pending) != len(kinds) {
						t.Fatal("unverified acknowledgement")
					}
				}
				if p.accept(ack[:35]) == nil {
					t.Fatal("truncated acknowledgement")
				}
			}
			if err = p.accept(ack); err != nil || len(p.pending) != len(kinds)-i-1 {
				t.Fatal("missing acknowledgement")
			}
			last = ack
		}
		if p.accept(last) == nil {
			t.Fatal("duplicate acknowledgement")
		}
		change.attempt = uuid.New()
	}
}
