//go:build !linux

package coreinstall

import (
	"context"
	"errors"
	"io"
)

func Run(context.Context) error { return errors.New("local core installation requires Linux") }
func Enroll(io.Reader) error    { return errors.New("local core enrollment requires Linux") }
