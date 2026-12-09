//go:build !linux && !darwin

package relay

import (
	"errors"
	"os"
)

func lockDirectory(*os.File) error { return errors.New("the relay requires a Linux or macOS host") }
