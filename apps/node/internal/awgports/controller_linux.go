package awgports

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// The controller obtains the expected installation and ordered reservation
// versions from its own authority, never by adopting the agent's journal.
// Every new attempt has a fresh installation ID and private directory.
type dnatScope struct {
	Installation, Node, Generation, Boot uuid.UUID
	Namespace                            uint64
	Reservations                         []ReservationRef
}

type dnatAnchor struct {
	Scope  dnatScope
	Intent [32]byte
}

func dnatBoot() (uuid.UUID, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return uuid.Nil, ErrPortCheckUncertain
	}
	id, err := uuid.Parse(strings.TrimSpace(string(boot)))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, ErrPortCheckUncertain
	}
	return id, nil
}

func (s dnatScope) valid() bool {
	if s.Installation == uuid.Nil || s.Node == uuid.Nil || s.Generation == uuid.Nil || s.Boot == uuid.Nil || s.Namespace == 0 || len(s.Reservations) == 0 || len(s.Reservations) > 256 {
		return false
	}
	seen := make(map[uuid.UUID]bool)
	for _, r := range s.Reservations {
		if r.ID == uuid.Nil || r.Version <= 0 || seen[r.ID] {
			return false
		}
		seen[r.ID] = true
	}
	return true
}

func (s dnatScope) matches(other dnatScope) bool {
	return s.valid() && s.Installation == other.Installation && s.Node == other.Node && s.Generation == other.Generation && s.Namespace == other.Namespace && s.Boot == other.Boot && slices.Equal(s.Reservations, other.Reservations)
}

func controllerScope(installation uuid.UUID, rows []dnatIntent) (dnatScope, error) {
	if len(rows) == 0 || len(rows) > 256 {
		return dnatScope{}, ErrInvalidPortCheck
	}
	boot, err := dnatBoot()
	if err != nil {
		return dnatScope{}, err
	}
	ns, err := currentNetworkNamespace()
	if err != nil {
		return dnatScope{}, err
	}
	s := dnatScope{Installation: installation, Node: rows[0].Proof.NodeID, Generation: rows[0].Proof.Generation, Boot: boot, Namespace: ns}
	for _, row := range rows {
		p := row.Proof
		if p.NodeID != s.Node || p.Generation != s.Generation || p.Namespace != ns {
			return dnatScope{}, ErrPortCheckUncertain
		}
		s.Reservations = append(s.Reservations, p.Reservation.Ref)
	}
	if !s.valid() {
		return dnatScope{}, ErrPortCheckUncertain
	}
	return s, nil
}

// The checksum detects corruption. Trust requires an independently owned
// controller directory and the current, independently supplied scope.
func anchorBytes(anchor dnatAnchor) ([]byte, error) {
	if !anchor.Scope.valid() || anchor.Intent == [32]byte{} {
		return nil, ErrPortCheckUncertain
	}
	raw, err := json.Marshal(anchor)
	if err != nil {
		return nil, err
	}
	body := append([]byte("iceslab-dnat-anchor-v1\n"), raw...)
	sum := sha256.Sum256(body)
	return append(body, sum[:]...), nil
}

// Pin is create-only. An interrupted write, duplicate request or lost ACK
// requires inspection. Reading a prior anchor can only authorize withdrawal.
func (l *dnatLog) pin(expected dnatScope, anchor dnatAnchor) error {
	if !expected.matches(anchor.Scope) {
		return ErrPortCheckUncertain
	}
	raw, err := anchorBytes(anchor)
	if err != nil {
		return err
	}
	if err = l.createRecord("anchor", raw); err != nil {
		return err
	}
	digest, err := l.lookup(expected)
	if err != nil || digest != anchor.Intent {
		return ErrPortCheckUncertain
	}
	return nil
}

func (l *dnatLog) lookup(expected dnatScope) ([32]byte, error) {
	anchor, err := l.readAnchor()
	if err != nil || !expected.matches(anchor.Scope) {
		return [32]byte{}, ErrPortCheckUncertain
	}
	return anchor.Intent, nil
}

func (l *dnatLog) readAnchor() (dnatAnchor, error) {
	raw, err := l.readRecord("anchor")
	const prefix = "iceslab-dnat-anchor-v1\n"
	if err != nil || len(raw) <= len(prefix)+sha256.Size || !bytes.HasPrefix(raw, []byte(prefix)) {
		return dnatAnchor{}, ErrPortCheckUncertain
	}
	var anchor dnatAnchor
	if json.Unmarshal(raw[len(prefix):len(raw)-sha256.Size], &anchor) != nil {
		return dnatAnchor{}, ErrPortCheckUncertain
	}
	canonical, err := anchorBytes(anchor)
	if err != nil || !bytes.Equal(canonical, raw) {
		return dnatAnchor{}, ErrPortCheckUncertain
	}
	return anchor, nil
}
