package hostcreate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/catalog/hostcreate/sqlcgen"
)

// EditedAdapter is the proposed profile at a binding. Only operator settings
// are needed for slot, MTU and overlap decisions.
type EditedAdapter struct {
	ID       uuid.UUID
	Protocol string
	Engine   *string
	AWG      *int16
	Config   map[string]any
}

func CheckEditedSlot(ctx context.Context, tx sqlcgen.DBTX, node uuid.UUID, name string, binding uuid.UUID, over map[string]any, old, next EditedAdapter) error {
	slotChanged := slot(old.Protocol, old.Engine, old.AWG) != slot(next.Protocol, next.Engine, next.AWG)
	slotCheck := slotChanged || next.Protocol == "mieru"
	subnetCheck := next.Protocol == "amneziawg" && (slotChanged || subnet(old.Config) != subnet(next.Config))
	if !slotCheck && !subnetCheck {
		return nil
	}
	q := sqlcgen.New(tx)
	rows, e := q.OccupiedAdapters(ctx, sqlcgen.OccupiedAdaptersParams{NodeID: node, Protocol: next.Protocol})
	if e != nil {
		return fmt.Errorf("query bound adapter slots: %w", e)
	}
	cfg := maps.Clone(next.Config)
	if v, ok := over["mtu"]; ok && next.Protocol == "mieru" {
		cfg["mtu"] = v
	}
	doc, e := json.Marshal(cfg)
	if e != nil {
		return errors.New("invalid profile adapter settings")
	}
	p := sqlcgen.HostProfileRow{Protocol: next.Protocol, Engine: next.Engine, AwgProtocol: next.AWG, Config: doc}
	ownDoc, _ := json.Marshal(next.Config)
	for _, r := range rows {
		if r.BindingID == binding {
			continue
		}
		if r.ProfileID == next.ID {
			r.Engine = next.Engine
			r.AwgProtocol = next.AWG
			r.Config = ownDoc
		}
		same := slot(r.Protocol, r.Engine, r.AwgProtocol) == slot(next.Protocol, next.Engine, next.AWG)
		if (same && !slotCheck) || (!same && !subnetCheck) {
			continue
		}
		if e = catalogGates(name, next.ID, p, []sqlcgen.OccupiedAdaptersRow{r}); e != nil {
			return e
		}
	}
	return nil
}
func EditedTransport(protocol string, network any) string {
	n, _ := network.(string)
	return transport(protocol, n)
}
func RefusedXrayField(c map[string]any) string { return fieldRefused(c) }
