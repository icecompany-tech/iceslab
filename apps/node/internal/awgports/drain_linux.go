package awgports

import (
	"bufio"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/netip"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/google/uuid"
)

// Never delete conntrack entries using a port selector. An unrelated SNAT
// or a newer owner can use the same number. Wait for conflicting tuples
// to disappear while the disabled hooks and socket claim stay in place.
func scanFlows(ctx context.Context, r Reservation, src io.Reader, count int, evidence io.Writer) error {
	s := bufio.NewScanner(src)
	rows := 0
	for s.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows++
		fields := strings.Fields(s.Text())
		if rows > count || len(fields) < 5 {
			return ErrPortCheckUncertain
		}
		// Keep only a transient hash of tuple order and zone. Ignore rolling
		// lifetimes, counters and other metadata, never log the raw rows.
		for _, v := range fields[2:] {
			if strings.HasPrefix(v, "src=") || strings.HasPrefix(v, "dst=") || strings.HasPrefix(v, "sport=") || strings.HasPrefix(v, "dport=") || strings.HasPrefix(v, "zone=") {
				_, _ = io.WriteString(evidence, v+" ")
			}
		}
		_, _ = io.WriteString(evidence, fields[0]+" "+fields[2]+" "+fields[3]+"\n")
		if fields[0] == "ipv6" && fields[1] == "10" {
			continue
		}
		if fields[0] != "ipv4" || fields[1] != "2" {
			return ErrPortCheckUncertain
		}
		name, number := fields[2], fields[3]
		if (name == "udp") != (number == "17") || (name == "tcp") != (number == "6") {
			return ErrPortCheckUncertain
		}
		if name != "udp" && name != "tcp" {
			continue
		}
		var tuples int
		for i := 5; i < len(fields); i++ {
			field := fields[i]
			if !strings.HasPrefix(field, "src=") {
				if strings.HasPrefix(field, "dst=") || strings.HasPrefix(field, "sport=") || strings.HasPrefix(field, "dport=") {
					return ErrPortCheckUncertain
				}
				continue
			}
			if len(fields)-i < 4 || tuples == 2 {
				return ErrPortCheckUncertain
			}
			tuples++
			var dst netip.Addr
			var port uint64
			for j, key := range []string{"src=", "dst=", "sport=", "dport="} {
				val, found := strings.CutPrefix(fields[i+j], key)
				if !found {
					return ErrPortCheckUncertain
				}
				if j < 2 {
					ip, err := netip.ParseAddr(val)
					if err != nil || !ip.Is4() {
						return ErrPortCheckUncertain
					}
					if j == 1 {
						dst = ip
					}
				} else {
					n, err := strconv.ParseUint(val, 10, 16)
					if err != nil {
						return ErrPortCheckUncertain
					}
					if j == 3 {
						port = n
					}
				}
			}
			// A collision in either direction or any zone blocks reuse.
			if name == r.Transport && dst == r.LocalIP && uint16(port) >= r.First && uint16(port) <= r.Last {
				return ErrPortConflict
			}
			i += 3
		}
		if tuples != 2 {
			return ErrPortCheckUncertain
		}
	}
	if s.Err() != nil || rows != count {
		return ErrPortCheckUncertain
	}
	return ctx.Err()
}

func openProcFlowFile(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrPortCheckUncertain
	}
	var fs syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &fs) != nil || fs.Type != 0x9fa0 {
		_ = f.Close()
		return nil, ErrPortCheckUncertain
	}
	return f, nil
}

func flowCount() (int, error) {
	f, err := openProcFlowFile("/proc/sys/net/netfilter/nf_conntrack_count")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 32))
	if err != nil || len(data) >= 32 {
		return 0, ErrPortCheckUncertain
	}
	n, err := strconv.ParseUint(strings.TrimSuffix(string(data), "\n"), 10, 31)
	if err != nil {
		return 0, ErrPortCheckUncertain
	}
	return int(n), nil
}

func checkDrained(ctx context.Context, r Reservation, evidence io.Writer) error {
	before, err := flowCount()
	if err != nil {
		return err
	}
	// Scoped enumeration isn't always available to mapped root. A real
	// zero is sufficient; an unreadable table with any entries is not.
	if before != 0 {
		f, err := openProcFlowFile("/proc/thread-self/net/nf_conntrack")
		if err != nil {
			return err
		}
		defer f.Close()
		if err = scanFlows(ctx, r, f, before, evidence); err != nil {
			return err
		}
	}
	after, err := flowCount()
	if err != nil || before != after {
		return ErrPortCheckUncertain
	}
	return ctx.Err()
}

// closedDNAT identifies a read-back of the retired, empty gate. The
// observer must verify the exact table, activation and withdrawal markers,
// disabled permit and hook state, not just an empty set in another table.
// A drained table must have the same identity, no hooks and the drained marker.
type closedDNAT struct {
	table, gate uint64
	instance    uuid.UUID
	drained     bool
	attempt     uuid.UUID
}
type observeClosedDNAT func(context.Context, string, uuid.UUID) (closedDNAT, error)

func (c *PortClaim) verifyDNATFlows(ctx context.Context, expected closedDNAT, observe observeClosedDNAT) error {
	if c == nil || c.state == nil || c.state.Load() != claimRetired || observe == nil || expected.instance == uuid.Nil ||
		expected.instance != c.instance || expected.table == 0 || expected.gate == 0 {
		return ErrPortCheckUncertain
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	name := dnatTable(c.proof)
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-c.done:
			return ErrPortCheckUncertain
		default:
		}
		ns, err := currentNetworkNamespace()
		if err != nil || ns != c.proof.Namespace {
			return ErrPortCheckUncertain
		}
		got, err := observe(ctx, name, c.instance)
		after, nsErr := currentNetworkNamespace()
		if err != nil || got != expected || nsErr != nil || after != ns {
			return ErrPortCheckUncertain
		}
		return ctx.Err()
	}
	// Equal counts alone cannot distinguish the replacement of a flow.
	// Compare two complete scans bracketing a second ownership read-back.
	var first [sha256.Size]byte
	for i := range 2 {
		if err := check(); err != nil {
			return err
		}
		h := sha256.New()
		if err := checkDrained(ctx, c.proof.Reservation, h); err != nil {
			return err
		}
		stamp := [sha256.Size]byte(h.Sum(nil))
		if i == 0 {
			first = stamp
		} else if stamp != first {
			return ErrPortCheckUncertain
		}
	}
	if err := check(); err != nil {
		return err
	}
	select {
	case <-c.done:
		return ErrPortCheckUncertain
	default:
	}
	return ctx.Err()
}

// Re-read both the kernel marker and the flow inventory after the atomic
// hook removal. A prepared batch or its exit status is not a release proof.
// The caller must keep the ports until all transport claims are confirmed.
func (c *PortClaim) confirmDNATDrain(ctx context.Context, before closedDNAT, observe observeClosedDNAT) error {
	if before.drained {
		return ErrPortCheckUncertain
	}
	before.drained = true
	return c.verifyDNATFlows(ctx, before, observe)
}

func (c *PortClaim) drainDNAT(ctx context.Context, expected closedDNAT, observe observeClosedDNAT) (string, error) {
	if expected.drained {
		return "", ErrPortCheckUncertain
	}
	if err := c.verifyDNATFlows(ctx, expected, observe); err != nil {
		return "", err
	}
	return drainBatch(c.proof, c.instance, uuid.Nil), nil
}

func drainBatch(proof ExitObservation, instance, attempt uuid.UUID) string {
	name := dnatTable(proof)
	// Consume the exact withdrawal witness in the same atomic transaction
	// that removes the hooks. Keep the table and activation latch to refuse
	// delayed preparation and activation even after a new assignment.
	var b strings.Builder
	marker := "drained"
	if attempt != uuid.Nil {
		marker = fmt.Sprintf("drained_%x", attempt[:])
	}
	fmt.Fprintf(&b, "create chain ip %s %s\ndelete chain ip %s withdrawn_%x\n", name, marker, name, instance[:])
	for _, chain := range []string{"publish", "local_guard", "forwarded", "translated"} {
		fmt.Fprintf(&b, "delete chain ip %s %s\n", name, chain)
	}
	return b.String()
}
