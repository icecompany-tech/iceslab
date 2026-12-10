package contract

// The route tag a client's UUID carries in bytes 7-8 and xray reads as vlessRoute:
// the route policy ordinal in the high byte, the direction in the low one, and the
// Auto lines from the top of uint16 down (cascade.config.ts:1995-2039). One place
// for the node's rules, the subscription's lines and the gate between them.

// MaxDirectionOrdinal is the highest route policy ordinal a tag can carry: the top
// band belongs to the Auto tags.
const MaxDirectionOrdinal = 254

// RouteTag is the tag of a (policy ordinal, exit index) profile; ordinal 0 is the
// plain one.
func RouteTag(ordinal, exitIndex int) int { return ordinal*256 + exitIndex + 1 }

// AutoRouteTag is the tag of the Auto profile of a policy ordinal.
func AutoRouteTag(ordinal int) int { return 0xffff - ordinal }

// IsAutoRouteTag says whether a tag names an Auto profile rather than a direction.
func IsAutoRouteTag(tag int) bool { return tag >= AutoRouteTag(MaxDirectionOrdinal) }

// DirectionOfRouteTag is the direction tag a route tag leads to, false for Auto.
func DirectionOfRouteTag(tag int) (int, bool) {
	if IsAutoRouteTag(tag) {
		return 0, false
	}
	return tag % 256, true
}
