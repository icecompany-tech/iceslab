//go:build !linux

package xray

func xrayTCPLaunchCheck([]byte) (*xrayTCPCheck, error) {
	return nil, nil
}
