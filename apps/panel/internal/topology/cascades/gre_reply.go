package cascades

import (
	"reflect"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/negotiation"
)

const (
	cascadeJSON    = "application/json"
	cascadeGREJSON = "application/vnd.iceslab.cascade-gre+json"
)

type cascadeMediaRequest struct {
	Accept string `header:"Accept" hidden:"true"`
}

type cascadeMediaItem struct {
	Accept string `header:"Accept" hidden:"true"`
	ID     string `path:"id"`
}

type cascadeReply struct {
	ContentType string   `header:"Content-Type" hidden:"true"`
	Vary        []string `header:"Vary"`
	Body        any
}

// The original media type keeps its closed legParams schema. Only a client
// opting into GRE JSON receives the extra field.
type greLegParams struct {
	LegParams
	GREMTU *int `json:"greMtu,omitempty" minimum:"1280" maximum:"1476"`
}

type grePosition struct {
	Position
	LinkParams *greLegParams `json:"linkParams"`
}

type greDirection struct {
	Direction
	LinkParams *greLegParams `json:"linkParams"`
}

type greCascade struct {
	Cascade
	Positions  []grePosition  `json:"positions"`
	Directions []greDirection `json:"directions"`
}

type greListBody struct {
	Cascades []greCascade `json:"cascades"`
	Fields   []string     `json:"fields"`
}

func greReplyParams(params *LegParams) *greLegParams {
	if params == nil {
		return nil
	}
	return &greLegParams{LegParams: *params, GREMTU: params.GREMTU}
}

func greReplyCascade(c Cascade) greCascade {
	out := greCascade{
		Cascade:    c,
		Positions:  make([]grePosition, len(c.Positions)),
		Directions: make([]greDirection, len(c.Directions)),
	}
	for i, p := range c.Positions {
		out.Positions[i] = grePosition{Position: p, LinkParams: greReplyParams(p.LinkParams)}
	}
	for i, d := range c.Directions {
		out.Directions[i] = greDirection{Direction: d, LinkParams: greReplyParams(d.LinkParams)}
	}
	return out
}

func wantsCascadeGRE(accept string) bool {
	return negotiation.SelectQValue(strings.ToLower(accept), []string{cascadeJSON, cascadeGREJSON}) == cascadeGREJSON
}

func replyCascade(accept string, c Cascade) *cascadeReply {
	if wantsCascadeGRE(accept) {
		return &cascadeReply{ContentType: cascadeGREJSON, Vary: []string{"Accept"}, Body: greReplyCascade(c)}
	}
	return &cascadeReply{ContentType: cascadeJSON, Vary: []string{"Accept"}, Body: c}
}

func replyCascadeList(accept string, cascades []Cascade) *cascadeReply {
	if wantsCascadeGRE(accept) {
		out := make([]greCascade, len(cascades))
		for i, c := range cascades {
			out[i] = greReplyCascade(c)
		}
		return &cascadeReply{ContentType: cascadeGREJSON, Vary: []string{"Accept"}, Body: greListBody{Cascades: out, Fields: Fields()}}
	}
	return &cascadeReply{ContentType: cascadeJSON, Vary: []string{"Accept"}, Body: listBody{Cascades: cascades, Fields: Fields()}}
}

func documentCascadeReply[Default, GRE any](api huma.API, op *huma.Operation, status string) {
	schemas := api.OpenAPI().Components.Schemas
	content := op.Responses[status].Content
	content[cascadeJSON] = &huma.MediaType{Schema: schemas.Schema(reflect.TypeFor[Default](), true, "")}
	content[cascadeGREJSON] = &huma.MediaType{Schema: schemas.Schema(reflect.TypeFor[GRE](), true, "")}
}
