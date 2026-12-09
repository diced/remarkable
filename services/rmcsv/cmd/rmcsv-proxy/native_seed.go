package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"

	"rmcsv/internal/nativesync"
)

// A synced tablet caches its cloud generation and root address in xochitl/.tree.
// Use this generation only if independently encoding the verified backup produced
// the same native root. In particular, an older backup must not become a newer cloud head.
func nativeSeedGeneration(source, hash string) (int64, error) {
	head, exists, err := tabletCachedHead(source)
	if err != nil {
		return 0, err
	}
	if !exists {
		return 1, nil
	}
	if head.Hash != hash {
		return 0, fmt.Errorf("%w: the verified backup and the tablet's last native sync have different roots; finish syncing the tablet and publish a fresh backup before switching sync servers", nativesync.ErrNotReady)
	}
	return head.Generation, nil
}

func tabletCachedHead(source string) (nativesync.Head, bool, error) {
	var head nativesync.Head
	if source == "" {
		return head, false, nil
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return head, false, err
	}
	defer root.Close()
	info, err := root.Lstat(".tree")
	if errors.Is(err, os.ErrNotExist) {
		return head, false, nil // A tablet which has never synced can have no native checkpoint.
	}
	if err != nil {
		return head, false, err
	}
	if !info.Mode().IsRegular() {
		return head, false, fmt.Errorf("%w: tablet sync tree is not a regular file", nativesync.ErrNotReady)
	}
	f, err := root.Open(".tree")
	if err != nil {
		return head, false, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil {
		return head, false, err
	}
	if !os.SameFile(info, current) {
		return head, false, fmt.Errorf("%w: tablet sync tree changed during setup; retry", nativesync.ErrNotReady)
	}
	generation, address, err := cachedNativeHead(f)
	if err != nil {
		return head, false, fmt.Errorf("%w: could not read the tablet's native sync checkpoint: %v", nativesync.ErrNotReady, err)
	}
	return nativesync.Head{Generation: generation, Hash: address}, true, nil
}

// Firmware 3.29.2.1 uses QDataStream (big endian). The rest of the file indexes
// document nodes; only the fixed root header and bounded account field are needed here.
func cachedNativeHead(r io.Reader) (int64, string, error) {
	var fixed [40]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return 0, "", err
	}
	be := binary.BigEndian
	if be.Uint32(fixed[:4]) != 12 || string(fixed[4:16]) != "rM sync tree" || be.Uint32(fixed[16:20]) != 8 {
		return 0, "", errors.New("unsupported sync tree version")
	}
	// Bytes 20..27 contain the timestamp, followed by a qint64 generation.
	generation := be.Uint64(fixed[28:36])
	if generation == 0 || generation >= math.MaxInt64 {
		return 0, "", errors.New("invalid sync tree generation")
	}
	accountBytes := be.Uint32(fixed[36:])
	if accountBytes > 4096 || accountBytes%2 != 0 {
		return 0, "", errors.New("invalid cached account field")
	}
	if _, err := io.CopyN(io.Discard, r, int64(accountBytes)); err != nil {
		return 0, "", err
	}
	var node [73]byte // schema, name ".", SHA-256, kind, child count, flags, size and timestamp.
	if _, err := io.ReadFull(r, node[:]); err != nil {
		return 0, "", err
	}
	if !bytes.Equal(node[:13], []byte{0, 0, 0, 4, 0, 0, 0, 1, '.', 0, 0, 0, 32}) ||
		be.Uint32(node[45:49]) != 0x80000000 {
		return 0, "", errors.New("invalid cached root node")
	}
	return int64(generation), hex.EncodeToString(node[13:45]), nil
}
