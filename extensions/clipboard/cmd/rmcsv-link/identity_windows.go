package main

import (
	"bytes"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (deviceProtector) Seal(data []byte) ([]byte, error) {
	return credential(data, true)
}

func (deviceProtector) Open(data []byte) ([]byte, error) {
	return credential(data, false)
}

// Use current-user DPAPI without prompts. Bind the protected data to clipboard use.
func credential(data []byte, sealing bool) ([]byte, error) {
	const limit = 64 << 10
	if len(data) == 0 || len(data) > limit {
		return nil, errors.New("invalid credential size")
	}
	purpose := []byte("rmcsv/desktop-identity/v1")
	entropy := windows.DataBlob{Size: uint32(len(purpose)), Data: &purpose[0]}
	input := windows.DataBlob{Size: uint32(len(data)), Data: &data[0]}
	var output windows.DataBlob
	var err error
	if sealing {
		err = windows.CryptProtectData(&input, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	} else {
		err = windows.CryptUnprotectData(&input, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output)
	}
	if err != nil {
		return nil, err
	}
	if output.Data == nil {
		return nil, errors.New("Windows returned an empty clipboard identity")
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data)))
	raw := unsafe.Slice(output.Data, output.Size)
	defer clear(raw)
	if len(raw) == 0 || len(raw) > limit {
		return nil, errors.New("invalid credential size")
	}
	return bytes.Clone(raw), nil
}
