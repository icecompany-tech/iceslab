package contract

import "errors"

// ErrManagedOperatorCatalog signals an incomplete product-scoped catalog.
// A legacy renderer cannot enforce this policy, even when the client retries.
var ErrManagedOperatorCatalog = errors.New("managed operator catalog unavailable")

// OperatorEndpoint is the explicit Fastify projection for the user card.
// Client credentials occur only in the URI handed to the operator.
type OperatorEndpoint struct {
	Protocol    string `json:"protocol"`
	Engine      string `json:"engine"`
	Subprotocol string `json:"subprotocol,omitempty"`
	Label       string `json:"label"`
	NodeID      string `json:"nodeId"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	URI         string `json:"uri"`
}

type EndpointList struct {
	Endpoints []OperatorEndpoint `json:"endpoints"`
}
