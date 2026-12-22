//go:build !linux && !darwin

package main

import (
	"context"

	"rmcsv/internal/library"
)

// Tablet thumbnail verification requires no-follow directory descriptors.
func tabletPreview(context.Context, string) library.MCPPreview { return nil }
