//go:build !linux

package main

import "os"

func releaseInheritedFiles() error { return nil }

func wallExpiry(at int64, fire func()) func() { return monotonicExpiry(at, fire) }

// The off-tablet development build uses the timed fallback.
func watchNetwork() (*os.File, error) { return nil, os.ErrInvalid }
