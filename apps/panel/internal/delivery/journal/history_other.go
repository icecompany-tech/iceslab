//go:build !linux

package journal

import "os"

func lockHistory(string) (*os.Root, *os.File, error) { return nil, nil, errHistory }
func privateHistoryFile(os.FileInfo) bool            { return false }
