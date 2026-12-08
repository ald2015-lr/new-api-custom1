/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/

package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// Exit codes.
const (
	exitVerified   = 0
	exitFailed     = 1
	exitUsage      = 2
	exitIncomplete = 3
)

// Statuses of a report line.
const (
	statusOK         = "ok"
	statusFail       = "FAIL"
	statusWarn       = "warn"
	statusPending    = "pending"
	statusInfo       = "info"
	statusIncomplete = "incomplete"
)

// Results of a run.
const (
	resultVerified   = "verified"
	resultFailed     = "failed"
	resultIncomplete = "incomplete"
)

// incompleteError marks an error that leaves the verification incomplete
// rather than failed: the network, the server, or an index not yet covered
// by a checkpoint.
type incompleteError struct {
	err error
}

func (e *incompleteError) Error() string { return e.err.Error() }
func (e *incompleteError) Unwrap() error { return e.err }

// incomplete wraps err as an incompleteError.
func incomplete(err error) error {
	if err == nil {
		return nil
	}
	var already *incompleteError
	if errors.As(err, &already) {
		return err
	}
	return &incompleteError{err: err}
}

// incompletef is incomplete(fmt.Errorf(format, args...)).
func incompletef(format string, args ...any) error {
	return &incompleteError{err: fmt.Errorf(format, args...)}
}

func isIncomplete(err error) bool {
	var e *incompleteError
	return errors.As(err, &e)
}

// reportLine is one check of a report.
type reportLine struct {
	Status string `json:"status"`
	Check  string `json:"check"`
	Detail string `json:"detail,omitempty"`
}

// report is what a command found. Its exit code is 1 when any check
// failed, else 3 when any could not be completed, else 0.
type report struct {
	Command  string       `json:"command"`
	Origin   string       `json:"origin,omitempty"`
	TreeSize int64        `json:"tree_size"`
	RootHash string       `json:"root_hash,omitempty"`
	Lines    []reportLine `json:"checks"`
	Entry    rawJSON      `json:"entry,omitempty"`
	Result   string       `json:"result"`
	ExitCode int          `json:"exit_code"`
}

func (r *report) add(status, check, format string, args ...any) {
	r.Lines = append(r.Lines, reportLine{Status: status, Check: check, Detail: fmt.Sprintf(format, args...)})
}

func (r *report) ok(check, format string, args ...any) { r.add(statusOK, check, format, args...) }
func (r *report) fail(check, format string, args ...any) {
	r.add(statusFail, check, format, args...)
}
func (r *report) warn(check, format string, args ...any) { r.add(statusWarn, check, format, args...) }
func (r *report) info(check, format string, args ...any) { r.add(statusInfo, check, format, args...) }
func (r *report) pending(check, format string, args ...any) {
	r.add(statusPending, check, format, args...)
}

// record adds err under check: a failure, or an incomplete check when err
// is an incompleteError. A nil err adds nothing.
func (r *report) record(check string, err error) {
	if err == nil {
		return
	}
	if isIncomplete(err) {
		r.add(statusIncomplete, check, "%s", err.Error())
		return
	}
	r.add(statusFail, check, "%s", err.Error())
}

// failed reports whether any check failed.
func (r *report) failed() bool {
	for _, l := range r.Lines {
		if l.Status == statusFail {
			return true
		}
	}
	return false
}

// finish sets the result and the exit code.
func (r *report) finish() {
	r.Result, r.ExitCode = resultVerified, exitVerified
	for _, l := range r.Lines {
		switch l.Status {
		case statusFail:
			r.Result, r.ExitCode = resultFailed, exitFailed
			return
		case statusIncomplete:
			r.Result, r.ExitCode = resultIncomplete, exitIncomplete
		}
	}
}

// write prints the report as text or, with asJSON, as JSON.
func (r *report) write(w io.Writer, asJSON bool) error {
	if asJSON {
		text, err := encodeJSONIndent(r)
		if err != nil {
			return err
		}
		_, err = w.Write(text)
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "fpverify %s", r.Command)
	if r.Origin != "" {
		fmt.Fprintf(&b, ": %s, tree size %d, root %s", r.Origin, r.TreeSize, r.RootHash)
	}
	b.WriteByte('\n')
	for _, l := range r.Lines {
		fmt.Fprintf(&b, "  %-10s %s", l.Status, l.Check)
		if l.Detail != "" {
			fmt.Fprintf(&b, ": %s", l.Detail)
		}
		b.WriteByte('\n')
	}
	if len(r.Entry) > 0 {
		fmt.Fprintf(&b, "entry: %s\n", r.Entry)
	}
	fmt.Fprintf(&b, "result: %s (exit %d)\n", r.Result, r.ExitCode)
	_, err := io.WriteString(w, b.String())
	return err
}
