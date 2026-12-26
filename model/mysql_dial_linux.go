package model

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// limitUnanswered ends a connection whose data the other side has not
// acknowledged for mysqlUnansweredFor. Linux itself gives up after about 15
// minutes only, and the request would wait that long.
func limitUnanswered(_, _ string, raw syscall.RawConn) error {
	var optionErr error
	err := raw.Control(func(fd uintptr) {
		optionErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_USER_TIMEOUT, int(mysqlUnansweredFor.Milliseconds()))
	})
	if err != nil {
		return err
	}
	return optionErr
}
