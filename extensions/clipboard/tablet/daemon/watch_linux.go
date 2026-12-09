package main

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// xochitl leaves device descriptors and wake alarms open across exec. The relay
// uses only standard streams from its launcher. Go-created descriptors are CLOEXEC.
func releaseInheritedFiles() error {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err == nil && flags&unix.FD_CLOEXEC == 0 {
			unix.Close(fd)
		}
	}
	return nil
}

// An absolute deadline elapses across suspend without waking the tablet to run.
func wallExpiry(at int64, fire func()) func() {
	fd, err := unix.TimerfdCreate(unix.CLOCK_REALTIME, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		return monotonicExpiry(at, fire)
	}
	when := unix.ItimerSpec{Value: unix.NsecToTimespec(at * 1_000_000_000)}
	if err = unix.TimerfdSettime(fd, unix.TFD_TIMER_ABSTIME, &when, nil); err != nil {
		unix.Close(fd)
		return monotonicExpiry(at, fire)
	}
	f := os.NewFile(uintptr(fd), "rmuc-expiry")
	go func() {
		defer f.Close()
		var result [8]byte
		if n, err := f.Read(result[:]); n == len(result) && err == nil {
			fire()
		}
	}()
	return func() { f.Close() }
}

func watchNetwork() (*os.File, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	addr := &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR}
	if err = unix.Bind(fd, addr); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "rmuc-network-events"), nil
}
