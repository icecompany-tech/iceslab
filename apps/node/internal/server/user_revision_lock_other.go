//go:build !linux

package server

import "errors"

// Node cores and their persistent state run on Linux.
func lockRevisionFile(string) (func(), error) {
	return nil, errors.New("durable node revision locks require Linux")
}
