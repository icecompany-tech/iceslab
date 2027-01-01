//go:build !linux

package amneziawg

import "context"

const managedFenceSupported = false

func (*deviceLaunch) start(context.Context, func() error) (managedFence, error) {
	return nil, ErrMultiDeviceInvalid
}
