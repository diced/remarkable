//go:build !windows && (!darwin || !cgo || !rmcsv_secure)

package main

import "errors"

var errUnavailable = errors.New("clipboard credential protection unavailable in this build")

func (deviceProtector) Seal([]byte) ([]byte, error) { return nil, errUnavailable }
func (deviceProtector) Open([]byte) ([]byte, error) { return nil, errUnavailable }
