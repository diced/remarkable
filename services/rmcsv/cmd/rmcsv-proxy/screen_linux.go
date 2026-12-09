package main

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// XOVI's rm-shot writes the current xochitl surface asynchronously. A unique
// private directory on /run (tmpfs on the tablet) isolates each capture.
func captureScreen(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("/run", "rmcsv-screen-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	pipe, err := os.OpenFile("/run/xovi-mb", os.O_WRONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, errors.New("screen capture needs XOVI message broker and rm-shot on the tablet")
	}
	info, err := pipe.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		pipe.Close()
		return nil, errors.New("XOVI capture pipe is unavailable")
	}
	_, err = io.WriteString(pipe, "etakeScreenshot:"+dir+",0\n")
	pipe.Close()
	if err != nil {
		return nil, err
	}
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, errors.New("screen capture timed out or stopped")
		case <-tick.C:
		}
		names, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range names {
			if !entry.Type().IsRegular() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".png") {
				continue
			}
			f, err := os.OpenInRoot(dir, filepath.Base(entry.Name()))
			if err != nil {
				continue
			}
			info, err := f.Stat()
			if err != nil || info.Size() < 33 {
				f.Close()
				continue
			}
			if info.Size() > 8<<20 {
				f.Close()
				return nil, errors.New("screen frame exceeds 8 MiB")
			}
			var tail [12]byte
			_, err = f.ReadAt(tail[:], info.Size()-12)
			if err != nil || !bytes.Equal(tail[:], []byte("\x00\x00\x00\x00IEND\xae\x42\x60\x82")) {
				f.Close()
				continue
			}
			data, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
			f.Close()
			if err != nil {
				return nil, err
			}
			if len(data) > 8<<20 {
				return nil, errors.New("screen frame exceeds 8 MiB")
			}
			cfg, err := png.DecodeConfig(bytes.NewReader(data))
			if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > 16_000_000 {
				return nil, errors.New("invalid captured PNG")
			}
			return data, nil
		}
	}
}
