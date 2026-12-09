package main

import (
	"bytes"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"rmcsv/internal/endpoint"
	"rmcsv/internal/wire"
)

// Installed releases of the old watch command only take the identity lock
// during a backup. They cannot see the marker written by newer versions.
func checkCompetingPublisher(stateFile string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	target, err := os.Stat(stateFile)
	if err != nil {
		return err
	}
	targetVault, err := publisherVault(stateFile)
	if err != nil {
		return err
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, process := range processes {
		pid, err := strconv.Atoi(process.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		dir := filepath.Join("/proc", process.Name())
		cmd, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		args := bytes.Split(bytes.TrimRight(cmd, "\x00"), []byte{0})
		if len(args) < 2 {
			continue
		}
		switch string(args[1]) {
		case "watch", "sync", "publish", "setup":
		default:
			continue
		}
		// Checking Go's module path also recognizes renamed or replaced
		// binaries without confusing generic commands like 'git watch'.
		build, err := buildinfo.ReadFile(filepath.Join(dir, "exe"))
		if err != nil || build.Path != "rmcsv/cmd/rmcsv-proxy" {
			continue
		}
		profile, err := publisherStateFile(dir, args[2:])
		if err != nil {
			if _, e := os.Stat(dir); errors.Is(e, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("cannot identify the active rmcsv-proxy %s profile for PID %d: %w", args[1], pid, err)
		}
		info, err := os.Stat(profile)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot inspect rmcsv-proxy %s profile for PID %d", args[1], pid)
		}
		same := os.SameFile(target, info)
		if !same {
			// A copy of an identity in a second directory can still update
			// the very same encrypted vault on the relay.
			other, err := publisherVault(profile)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return fmt.Errorf("cannot identify the vault for rmcsv-proxy %s PID %d", args[1], pid)
			}
			same = targetVault == other
		}
		if same {
			current, err := os.ReadFile(filepath.Join(dir, "cmdline"))
			if err == nil && bytes.Equal(cmd, current) {
				return fmt.Errorf("rmcsv-proxy %s (PID %d) is already publishing this vault; stop its watcher or let the current backup finish before starting native sync", args[1], pid)
			}
		}
	}
	return nil
}

type publisherIdentity struct {
	Vault string `json:"vault"`
	URL   string `json:"url"`
}

func publisherVault(path string) (publisherIdentity, error) {
	var owner publisherIdentity
	b, err := endpoint.ReadFile(path, 4<<20, true)
	if err != nil {
		return owner, err
	}
	defer clear(b)
	if json.Unmarshal(b, &owner) != nil || !wire.ValidID(owner.Vault) || owner.URL == "" {
		return owner, errors.New("invalid publisher identity")
	}
	owner.URL = strings.TrimRight(owner.URL, "/")
	return owner, nil
}

func publisherStateFile(procDir string, args [][]byte) (string, error) {
	var dir string
	for i := 0; i < len(args); i++ {
		arg := strings.TrimLeft(string(args[i]), "-")
		key, val, inline := strings.Cut(arg, "=")
		if key == "state-dir" {
			if !inline && i+1 < len(args) {
				i++
				val = string(args[i])
			}
			dir = val
		}
	}
	if dir == "" {
		env, err := os.ReadFile(filepath.Join(procDir, "environ"))
		if err != nil {
			return "", err
		}
		defer clear(env)
		var config, home string
		for item := range bytes.SplitSeq(env, []byte{0}) {
			switch {
			case bytes.HasPrefix(item, []byte("XDG_CONFIG_HOME=")):
				config = string(item[len("XDG_CONFIG_HOME="):])
			case bytes.HasPrefix(item, []byte("HOME=")):
				home = string(item[len("HOME="):])
			}
		}
		if config == "" {
			if home == "" {
				return "", errors.New("publisher home is unavailable")
			}
			config = filepath.Join(home, ".config")
		}
		dir = filepath.Join(config, "rmcsv", "proxy")
	}
	// Paths are relative to the other process's filesystem namespace/cwd.
	if filepath.IsAbs(dir) {
		return filepath.Join(procDir, "root", dir, "state.json"), nil
	}
	return filepath.Join(procDir, "cwd", dir, "state.json"), nil
}
