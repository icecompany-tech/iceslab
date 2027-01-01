//go:build linux

package amneziawg

import "context"

const managedFenceSupported = true

func (v *deviceLaunch) start(ctx context.Context, up func() error) (managedFence, error) {
	return StartNFTDeviceFence(ctx, v.iface, v.digest, func(context.Context) error { return up() })
}
