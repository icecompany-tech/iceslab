// Package addressinventory collects read-only network observations for the panel.
package addressinventory

import (
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type sourceAddress struct {
	interfaceName string
	prefix        netip.Prefix
	up            bool
	kind          string
	probe         bool
}

// Inventory retains the newest complete local census for this process.
type Inventory struct {
	node, generation uuid.UUID
	collect          func(context.Context) ([]sourceAddress, []dto.AddressRoute, error)
	watch            func(context.Context, func())
	observers        []reflector
	observe          func(context.Context, reflector, sourceAddress) (netip.Addr, error)
	interval         time.Duration
	latest           atomic.Pointer[dto.AddressSnapshot]
}

// New creates the inventory for an enrolled node. Empty configuration disables
// all external measurements. On unsupported platforms the inventory is absent.
func New(nodeID, configuration string) (*Inventory, error) {
	if nodeID == "" {
		return nil, nil
	}
	node, err := uuid.Parse(nodeID)
	if err != nil || node == uuid.Nil {
		return nil, errors.New("invalid inventory node identity")
	}
	observers, err := parseReflectors(configuration)
	return newSystemInventory(node, observers), err
}

// RetirementGeneration identifies this inventory process without collecting a
// snapshot. A missing or uninitialized inventory has no generation.
func (i *Inventory) RetirementGeneration() string {
	if i == nil || i.generation == uuid.Nil {
		return ""
	}
	return i.generation.String()
}

// Snapshot returns a copy of the cached result, if currently available.
func (i *Inventory) Snapshot() (dto.AddressSnapshot, bool) {
	s := i.latest.Load()
	if s == nil {
		return dto.AddressSnapshot{}, false
	}
	result := *s
	result.Routes = slices.Clone(s.Routes)
	result.Addresses = slices.Clone(s.Addresses)
	for n := range result.Addresses {
		result.Addresses[n].Observations = slices.Clone(s.Addresses[n].Observations)
	}
	return result, true
}

// Run refreshes on startup, at each interval and on network change notifications.
// All measurements inherit ctx and no refresh is started by an HTTP request.
func (i *Inventory) Run(ctx context.Context, logger *slog.Logger) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer i.latest.Store(nil)
	changes := make(chan struct{}, 1)
	var eventMu sync.Mutex
	if i.watch != nil {
		go i.watch(ctx, func() {
			eventMu.Lock()
			defer eventMu.Unlock()
			i.latest.Store(nil)
			select {
			case changes <- struct{}{}:
			default:
			}
		})
	}
	ticker := time.NewTicker(i.interval)
	defer ticker.Stop()
	var revision uint64
	var lastFailure bool
	for ctx.Err() == nil {
		next, err := i.refresh(ctx, revision+1)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			if !lastFailure {
				logger.Warn("address inventory collection unavailable", "err", err)
			}
			lastFailure = true
			i.latest.Store(nil)
		default:
			lastFailure = false
			eventMu.Lock()
			select {
			case <-changes:
				// A network change during measurement invalidates the census.
				eventMu.Unlock()
				continue
			default:
			}
			revision++
			i.latest.Store(&next)
			eventMu.Unlock()
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case <-changes:
		}
	}
}

func (i *Inventory) refresh(ctx context.Context, revision uint64) (dto.AddressSnapshot, error) {
	collectCtx, stop := context.WithTimeout(ctx, 8*time.Second)
	addrs, routes, err := i.collect(collectCtx)
	stop()
	if err != nil {
		return dto.AddressSnapshot{}, err
	}
	s := dto.AddressSnapshot{
		Schema: 1, NodeID: i.node.String(), Generation: i.generation.String(), Revision: strconv.FormatUint(revision, 10),
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), Addresses: make([]dto.AddressObservation, len(addrs)),
		Routes: append([]dto.AddressRoute{}, routes...),
	}
	for n, addr := range addrs {
		s.Addresses[n] = dto.AddressObservation{
			ID:        uuid.NewSHA1(i.node, []byte(addr.interfaceName+"\x00"+addr.prefix.Addr().String())).String(),
			Interface: interfaceLabel(addr.interfaceName), LocalIP: addr.prefix.Addr().String(), PrefixLength: addr.prefix.Bits(),
			Up: addr.up, Kind: addr.kind, Observations: make([]dto.AddressProbe, len(i.observers)),
		}
		for j, observer := range i.observers {
			s.Addresses[n].Observations[j] = dto.AddressProbe{Observer: observer.ID, Status: "unavailable"}
		}
	}
	if len(i.observers) == 0 {
		return s, nil
	}
	probeCtx, stop := context.WithTimeout(ctx, 25*time.Second)
	defer stop()
	type work struct{ address, observer int }
	jobs := make(chan work)
	var wg sync.WaitGroup
	for range min(8, len(addrs)*len(i.observers)) {
		wg.Go(func() {
			for job := range jobs {
				ip, err := i.observe(probeCtx, i.observers[job.observer], addrs[job.address])
				if err == nil {
					observation := &s.Addresses[job.address].Observations[job.observer]
					observation.PublicIP, observation.Status = ip.String(), "ok"
				}
			}
		})
	}
queue:
	for n, addr := range addrs {
		if !addr.probe {
			continue
		}
		for j := range i.observers {
			select {
			case jobs <- work{n, j}:
			case <-probeCtx.Done():
				break queue
			}
		}
	}
	close(jobs)
	wg.Wait()
	return s, nil
}

// interfaceLabel is diagnostic only. Keep raw kernel names for source identity
// and SO_BINDTODEVICE. Escape the reserved prefix too, so the wire mapping is
// injective even if a name looks like an encoded one.
func interfaceLabel(name string) string {
	const prefix = "ifname:"
	if strings.HasPrefix(name, prefix) {
		return prefix + hex.EncodeToString([]byte(name))
	}
	for _, b := range []byte(name) {
		if b < '!' || b > '~' || b == '/' || b == '\\' {
			return prefix + hex.EncodeToString([]byte(name))
		}
	}
	return name
}
