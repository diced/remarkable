//go:build darwin && cgo && rmcsv_secure

package main

/*
#cgo LDFLAGS: -lrmcsv_credentials
#include <stdint.h>
extern int32_t rmcsv_credential(int32_t purpose, int32_t sealing, const uint8_t *input, int32_t length, uint8_t *output, int32_t capacity);
*/
import "C"

import (
	"errors"
	"unsafe"
)

func (deviceProtector) Seal(data []byte) ([]byte, error) {
	return credential(data, 1)
}

func (deviceProtector) Open(data []byte) ([]byte, error) {
	return credential(data, 0)
}

func credential(data []byte, sealing C.int32_t) ([]byte, error) {
	const clipboard = 2
	const limit = 64 << 10
	if len(data) == 0 || len(data) > limit {
		return nil, errors.New("invalid credential size")
	}
	out := make([]byte, limit)
	n := C.rmcsv_credential(clipboard, sealing,
		(*C.uint8_t)(unsafe.Pointer(&data[0])), C.int32_t(len(data)),
		(*C.uint8_t)(unsafe.Pointer(&out[0])), limit)
	if n <= 0 || n > limit {
		clear(out)
		return nil, errors.New("could not access the clipboard identity on this Mac")
	}
	return out[:n], nil
}
