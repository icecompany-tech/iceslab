package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Use the agent's baseline dimensions. Each node gets its own key and
// distinct header identifiers. Never replace material carried by issued profiles.
func newAWG3Geometry() ([]byte, error) {
	var key [32]byte
	rand.Read(key[:])
	g := map[string]any{
		"mtu": 1376, "jc": 6, "jmin": 48, "jmax": 96,
		"s1": 24, "s2": 40, "s3": 18, "s4": 20,
		"i1": "<r 64>", "i2": "", "i3": "", "i4": "", "i5": "",
		"headerProtectionKey":    base64.StdEncoding.EncodeToString(key[:]),
		"contentPaddingAddition": "1-32", "rekeyAfterTime": "100-140", "rekeyTimeout": "5-8",
		"rejectAfterTime": "210-250", "keepaliveTimeout": "10-17", "maxHandshakeAttempts": "12-18", "randomTrailers": true,
	}
	seen := map[uint32]bool{}
	for len(seen) < 4 {
		var raw [4]byte
		rand.Read(raw[:])
		id := binary.BigEndian.Uint32(raw[:]) & 0x7fffffff
		if id < 16 || seen[id] {
			continue
		}
		seen[id] = true
		g["h"+strconv.Itoa(len(seen))] = strconv.FormatUint(uint64(id), 10)
	}
	data, err := json.Marshal(g)
	if err != nil {
		return data, fmt.Errorf("encode AWG 3 geometry: %w", err)
	}
	return data, nil
}

// NodeName locks the live node before the binding checks. The conditional
// write also protects existing material if the caller changes.
func ensureAWG3Geometry(ctx context.Context, tx pgx.Tx, node uuid.UUID) error {
	var missing bool
	if err := tx.QueryRow(ctx, `SELECT awg3_geometry IS NULL FROM nodes WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, node).Scan(&missing); err != nil {
		return fmt.Errorf("read AWG 3 material state: %w", err)
	}
	if !missing {
		return nil
	}
	raw, err := newAWG3Geometry()
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE nodes SET awg3_geometry=$2::jsonb,link_changed_at=now(),updated_at=now() WHERE id=$1 AND awg3_geometry IS NULL`, node, raw)
	if err != nil {
		return fmt.Errorf("save AWG 3 geometry: %w", err)
	}
	return nil
}
