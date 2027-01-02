package dto

const AddressInventoryPath = "/v1/address-inventory"

type AddressSnapshot struct {
	Schema     int                  `json:"schema"`
	NodeID     string               `json:"nodeId"`
	Generation string               `json:"generation"`
	Revision   string               `json:"revision"`
	ObservedAt string               `json:"observedAt"`
	Addresses  []AddressObservation `json:"addresses"`
	Routes     []AddressRoute       `json:"routes"`
}

type AddressObservation struct {
	ID           string         `json:"id"`
	Interface    string         `json:"interface"`
	LocalIP      string         `json:"localIp"`
	PrefixLength int            `json:"prefixLength"`
	Up           bool           `json:"up"`
	Kind         string         `json:"kind"`
	Observations []AddressProbe `json:"observations"`
}

type AddressProbe struct {
	Observer string `json:"observer"`
	PublicIP string `json:"publicIp"`
	Status   string `json:"status"`
}

type AddressRoute struct {
	Interface   string `json:"interface"`
	Destination string `json:"destination"`
	Gateway     string `json:"gateway"`
	Table       string `json:"table"`
}
