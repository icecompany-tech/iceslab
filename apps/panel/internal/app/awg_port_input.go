package app

import (
	"encoding/json"
	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgports"
)

type awgPortPath struct {
	ID            string `path:"id"`
	ReservationID string `path:"reservationId"`
}

func (in awgPortPath) ids() (uuid.UUID, uuid.UUID, bool) {
	d, a := awgGrantID(in.ID)
	id, b := awgGrantID(in.ReservationID)
	return d, id, a && b
}

type awgPortInput struct {
	ID            string `path:"id"`
	ReservationID string `path:"reservationId"`
	RawBody       []byte
}

func parseAWGPort(in *awgPortInput) (awgports.Request, int64, bool) {
	device, id, ok := (awgPortPath{in.ID, in.ReservationID}).ids()
	r := awgports.Request{ID: id, DeviceID: device}
	if !ok {
		return r, 0, false
	}
	fields, ok := strictOperatorFields(in.RawBody, 11)
	var action, attempt string
	var version int64
	if !ok || json.Unmarshal(fields["action"], &action) != nil || json.Unmarshal(fields["expectedVersion"], &version) != nil {
		return r, 0, false
	}
	if action == "revoke" {
		return r, version, len(fields) == 2 && version > 0 && version < maxAWGGrantNumber
	}
	if action != "reserve" || len(fields) != 11 || version != 0 || json.Unmarshal(fields["routeAttemptId"], &attempt) != nil || json.Unmarshal(fields["transport"], &r.Transport) != nil {
		return r, 0, false
	}
	if r.AttemptID, ok = awgGrantID(attempt); !ok {
		return r, 0, false
	}
	for k, dst := range map[string]*int64{"grantVersion": &r.GrantVersion, "deviceRevision": &r.DeviceRevision, "deliveryRevision": &r.DeliveryRevision, "routeRevision": &r.RouteRevision} {
		if json.Unmarshal(fields[k], dst) != nil || *dst < 1 || *dst > maxAWGGrantNumber {
			return r, 0, false
		}
	}
	for k, dst := range map[string]*int32{"firstPort": &r.First, "lastPort": &r.Last, "peerFirst": &r.PeerFirst} {
		if json.Unmarshal(fields[k], dst) != nil {
			return r, 0, false
		}
	}
	return r, version, r.Valid()
}

func awgPortSchema() *huma.RequestBody {
	shape := func(action string) *huma.Schema {
		version := &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maxAWGGrantNumber - 1))}
		s := &huma.Schema{Type: "object", AdditionalProperties: false, Properties: map[string]*huma.Schema{
			"action": {Type: "string", Enum: []any{action}}, "expectedVersion": version}, Required: []string{"action", "expectedVersion"}}
		if action == "reserve" {
			version.Minimum, version.Maximum = new(0.0), new(0.0)
			s.Properties["routeAttemptId"] = &huma.Schema{Type: "string", Format: "uuid"}
			s.Properties["transport"] = &huma.Schema{Type: "string", Enum: []any{"tcp", "udp"}}
			s.Required = append(s.Required, "routeAttemptId", "transport")
			for _, k := range []string{"grantVersion", "deviceRevision", "deliveryRevision", "routeRevision"} {
				s.Properties[k] = &huma.Schema{Type: "integer", Format: "int64", Minimum: new(1.0), Maximum: new(float64(maxAWGGrantNumber))}
				s.Required = append(s.Required, k)
			}
			for _, k := range []string{"firstPort", "lastPort", "peerFirst"} {
				s.Properties[k] = &huma.Schema{Type: "integer", Minimum: new(1.0), Maximum: new(65535.0)}
				s.Required = append(s.Required, k)
			}
		}
		return s
	}
	return &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{OneOf: []*huma.Schema{shape("reserve"), shape("revoke")}}}}}
}
