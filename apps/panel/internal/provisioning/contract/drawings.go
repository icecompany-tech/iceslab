package contract

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/cascadeconfig"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/render"
)

// RuleNotDrawn is a rule of the node's policy the push leaves out, and why:
// lost-condition, direction-not-dialled, no-cascade-drawing or nobody-may-take.
type RuleNotDrawn = render.RuleNotDrawn

// PolicyDrawing is the drawing a push gives the node's xray (legacy, handover or
// none) and the rules of its policy it leaves out; Ungated are the rules into a
// cascade drawn for everybody because the entry cannot tell its users apart.
type PolicyDrawing struct {
	Drawing  string
	NotDrawn []RuleNotDrawn
	Ungated  []uuid.UUID
}

// Drawings answers how a push draws a node's policy, read without pushing.
type Drawings struct{ r *render.Renderer }

// Of gives a node's policy drawing.
func (d *Drawings) Of(ctx context.Context, node uuid.UUID) (PolicyDrawing, error) {
	drawing, explained, err := d.r.PolicyDrawing(ctx, node)
	if err != nil {
		return PolicyDrawing{}, fmt.Errorf("policy drawing: %w", err)
	}
	return PolicyDrawing{Drawing: string(drawing), NotDrawn: explained.NotDrawn, Ungated: explained.Ungated}, nil
}

// PolicyExits are the names a node policy rule into a direction gives its outbound in
// the two drawings that have one (policyCascadeOutTag): the agent's report names one.
func PolicyExits(directionTag int) []string {
	var out []string
	for _, d := range []cascadeconfig.Drawing{cascadeconfig.DrawingLegacy, cascadeconfig.DrawingHandover} {
		if name, ok := cascadeconfig.PolicyOutTag(directionTag, d); ok {
			out = append(out, name)
		}
	}
	return out
}
