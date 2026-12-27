package nativegre

import (
	"context"
	"encoding/json"
	"slices"
)

// Called only under the namespace leases on a fresh empty RPDB scope.
// Persist the exact installation order before the first route write.
// The actual ACK is independently minted after all writes and readback.
func persistRouteIntent(ctx context.Context, plan NetlinkPlan, index int, objects []rpdbObject, persist func(context.Context, string) error) error {
	if len(objects) != len(plan.Routes)+len(plan.Rules) {
		return ErrNativeGREConflict
	}
	digest, err := routeProjectionDigest(plan)
	if err != nil {
		return err
	}
	intent := routeReceipt{Index: index, ProjectionSHA256: digest, Ingress: make([]string, len(plan.Rules))}
	for i, obj := range objects[len(plan.Routes):] {
		intent.Ingress[i] = obj.iif
	}
	if _, err := intent.validateInterfaces(plan); err != nil {
		return err
	}
	if !slices.Equal(intent.objects(plan), objects) {
		return ErrNativeGREConflict
	}
	raw, err := json.Marshal(intent)
	if err != nil || len(raw) > maxRouteReceiptBytes {
		return ErrNativeGREInvalid
	}
	return persist(ctx, string(raw))
}
