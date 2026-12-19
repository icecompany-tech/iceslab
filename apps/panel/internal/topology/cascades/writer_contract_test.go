package cascades

import (
	"context"
	"encoding/json"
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

func TestValidateMaterialsRejectsUnsafeOrAmbiguousRows(t *testing.T) {
	n1, n2 := uuid.New(), uuid.New()
	good := json.RawMessage(`{"protocol":"vless","port":24000}`)
	if err := validateMaterials(TopologyMaterials{Links: []LinkMaterial{{FromNodeID: n1, ToNodeID: n2, DirectionTag: 1, Protocol: "vless", Port: 24000, Config: good}}}); err != nil {
		t.Fatalf("valid material rejected: %v", err)
	}
	cases := []TopologyMaterials{
		{Links: []LinkMaterial{{FromNodeID: n1, ToNodeID: n2, DirectionTag: 1, Protocol: "vless", Port: 0, Config: good}}},
		{Links: []LinkMaterial{{FromNodeID: n1, ToNodeID: n2, DirectionTag: 1, Protocol: "xray", Port: 24000, Config: good}}},
		{Links: []LinkMaterial{{FromNodeID: n1, ToNodeID: n2, DirectionTag: 1, Protocol: "vless", Port: 24000, Config: []byte(`[]`)}}},
		{Links: []LinkMaterial{{FromNodeID: n1, ToNodeID: n2, DirectionTag: 1, Protocol: "vless", Port: 24000, Config: good}, {FromNodeID: n1, ToNodeID: n2, DirectionTag: 1, Protocol: "vless", Port: 24000, Config: good}}},
	}
	for i, material := range cases {
		if err := validateMaterials(material); err == nil {
			t.Errorf("case %d unexpectedly accepted", i)
		}
	}
}
