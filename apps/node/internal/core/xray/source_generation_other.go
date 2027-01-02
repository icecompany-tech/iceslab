//go:build !linux

package xray

import (
	"os"
	"time"
)

func openSourcePublication(string) (*os.File, error) { return nil, errSourceGate }
func sourceChangeTime(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
func (*sourceSupervisor) executableAt(int) bool      { return false }
func ownsSourceAPISocket(int, int) bool              { return false }
