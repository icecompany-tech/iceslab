package awgports

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"syscall"

	"github.com/google/uuid"
)

// CleanupTarget must be resolved locally from the independent controller's
// pinned installation. None of these inputs are read from the HTTP body.
type CleanupTarget struct {
	Directory                            string
	Installation, Node, Generation, Boot uuid.UUID
	Namespace                            uint64
	Reservations                         []ReservationRef
	Intent                               [32]byte
}

// ReadCleanup checks fresh kernel state against the same private journals
// as finish. list must return the unfiltered numeric nft JSON and handles
// for exactly one local IPv4 table. This reader has no write callback.
func ReadCleanup(ctx context.Context, t CleanupTarget, list func(context.Context, string) ([]byte, error)) ([]CleanupEvidence, error) {
	expected := dnatAnchor{Scope: dnatScope{Installation: t.Installation, Node: t.Node, Generation: t.Generation, Boot: t.Boot, Namespace: t.Namespace, Reservations: t.Reservations}, Intent: t.Intent}
	if list == nil || !expected.Scope.valid() || t.Intent == [32]byte{} {
		return nil, ErrInvalidPortCheck
	}
	driver := dnatCleanup{
		generation: readDNATGeneration,
		inspect: func(context.Context, ExitObservation, uuid.UUID) (dnatState, error) {
			return dnatState{}, ErrPortCheckUncertain
		},
		closed: func(ctx context.Context, table string, id uuid.UUID) (closedDNAT, error) {
			body, err := list(ctx, table)
			if err != nil {
				return closedDNAT{}, ErrPortCheckUncertain
			}
			return readCleanupTable(body, table, id)
		},
	}
	return driver.receipts(ctx, t.Directory, expected)
}

// Drain removes hooks and rules. The three inert mapping objects, empty
// gate, activation latch and unique cleanup marker must still be present.
func readCleanupTable(data []byte, table string, id uuid.UUID) (closedDNAT, error) {
	var out struct{ Nftables []map[string]json.RawMessage }
	var zero closedDNAT
	if len(data) > 32<<20 || json.Unmarshal(data, &out) != nil || len(out.Nftables) != 8 || table == "" || id == uuid.Nil {
		return zero, ErrPortCheckUncertain
	}
	got := closedDNAT{instance: id}
	inert := map[string]string{"targets": "map", "pairs": "set", "returned": "set"}
	activated := false
	for index, row := range out.Nftables {
		if len(row) != 1 {
			return zero, ErrPortCheckUncertain
		}
		if index == 0 && row["metainfo"] != nil {
			continue
		}
		for kind, raw := range row {
			var o struct {
				Name, Table, Family string
				Type                json.RawMessage
				Handle              uint64
				Hook, Elem          json.RawMessage
			}
			if json.Unmarshal(raw, &o) != nil || o.Family != "ip" || o.Handle == 0 || o.Hook != nil {
				return zero, ErrPortCheckUncertain
			}
			switch {
			case kind != "" && inert[o.Name] == kind && o.Table == table:
				delete(inert, o.Name)
			case kind == "table" && o.Name == table && got.table == 0:
				got.table = o.Handle
			case kind == "set" && o.Table == table && o.Name == permitSet(id) && string(o.Type) == `"iface_index"` && (o.Elem == nil || string(o.Elem) == "[]") && got.gate == 0:
				got.gate = o.Handle
			case kind == "chain" && o.Table == table && o.Name == "activated" && !activated:
				activated = true
			case kind == "chain" && o.Table == table && !got.drained:
				u, err := uuid.Parse(strings.TrimPrefix(o.Name, "drained_"))
				if err != nil || u == uuid.Nil || fmt.Sprintf("drained_%x", u[:]) != o.Name {
					return zero, ErrPortCheckUncertain
				}
				got.attempt = u
				got.drained = true
			default:
				return zero, ErrPortCheckUncertain
			}
		}
	}
	if len(inert) != 0 || got.table == 0 || got.gate == 0 || !activated || !got.drained {
		return zero, ErrPortCheckUncertain
	}
	return got, nil
}

func readDNATGeneration(ctx context.Context) (uint32, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_NETFILTER)
	if err != nil {
		return 0, err
	}
	defer syscall.Close(fd)
	if err = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &syscall.Timeval{Sec: 2}); err != nil {
		return 0, err
	}
	b := make([]byte, 4096)
	order := binary.NativeEndian
	order.PutUint32(b, 20)
	order.PutUint16(b[4:], 10<<8|16)
	order.PutUint16(b[6:], syscall.NLM_F_REQUEST)
	order.PutUint32(b[8:], 1)
	if err = syscall.Sendto(fd, b[:20], 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return 0, err
	}
	n, from, err := syscall.Recvfrom(fd, b, 0)
	peer, ok := from.(*syscall.SockaddrNetlink)
	if err != nil || !ok || peer.Pid != 0 || n < 28 || int(order.Uint32(b)) != n || order.Uint16(b[4:]) != 10<<8|15 || order.Uint32(b[8:]) != 1 || order.Uint16(b[20:]) != 8 || order.Uint16(b[22:]) != 1 {
		return 0, ErrPortCheckUncertain
	}
	return binary.BigEndian.Uint32(b[24:]), nil
}
