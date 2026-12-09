//go:build !linux

package main

import (
	"context"
	"errors"
)

func captureScreen(context.Context) ([]byte, error) {
	return nil, errors.New("live capture requires XOVI and rm-shot on a Linux tablet")
}
