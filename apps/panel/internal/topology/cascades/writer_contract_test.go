package cascades

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type contractIssuer struct{}

func (contractIssuer) Issue(context.Context, pgx.Tx, TopologyMaterialRequest) (TopologyMaterials, error) {
	return TopologyMaterials{}, nil
}

type contractEffects struct{}

func (contractEffects) EnqueueInboundSync(context.Context, pgx.Tx, uuid.UUID) error { return nil }

type contractGates struct{}

func (contractGates) Validate(context.Context, pgx.Tx, TopologyMaterialRequest) error { return nil }

func TestWriterDependenciesKeepMaterialAndEffectsTransactional(t *testing.T) {
	var _ MaterialIssuer = contractIssuer{}
	var _ WriteEffects = contractEffects{}
	var _ TopologyGates = contractGates{}
	if NewWriter(nil, WriterDependencies{Gates: contractGates{}, Materials: contractIssuer{}, Effects: contractEffects{}}) == nil {
		t.Fatal("NewWriter returned nil")
	}
}
