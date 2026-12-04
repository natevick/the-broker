package main

import (
	"errors"
	"fmt"
	"net"
	"syscall"
)

func checkPeer(conn net.Conn, serverUID uint32) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return errors.New("not a unix connection")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var cred *syscall.Ucred
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		cred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if !peerAllowed(cred.Uid, serverUID) {
		return fmt.Errorf("peer uid %d is not the server uid", cred.Uid)
	}
	return nil
}
