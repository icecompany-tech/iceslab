package contract

import (
	"testing"

	"github.com/google/uuid"
	wire "github.com/icecompany-tech/iceslab/packages/contract"
)

func TestGREDrawingProofRefusesStoredGREBeforeProductionAdmission(t *testing.T) {
	request := &wire.ApplyInboundsRequest{Chain: &wire.NodeChain{GRETunnels: []wire.ChainGRETunnel{{LinkID: uuid.NewString()}}}}
	if _, err := greDrawingProof(t.Context(), nil, nil, uuid.New(), request, func() bool { return false }); err == nil {
		t.Fatal("stored GRE drawing reached proof transport before production admission")
	}
}
