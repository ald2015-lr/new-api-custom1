//go:build !linux

package model

import "syscall"

// limitUnanswered needs Linux.
func limitUnanswered(_, _ string, _ syscall.RawConn) error { return nil }
