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

// Command fpverify verifies a model fingerprint transparency log from the
// outside: its signed checkpoints and key changes, the consistency of the
// tree over time, its external anchors (Rekor, OpenTimestamps and Bitcoin
// block headers), the entries themselves, and end-to-end evaluation entries
// against the lab evidence bundles they name. It depends on the standard
// library and golang.org/x/mod only, never on the gateway's code, so it is
// an independent check of what the gateway publishes.
//
// Exit codes: 0 verified, 1 verification failed, 2 usage error, 3
// incomplete (a network or server error, or an index not yet covered by a
// checkpoint).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// version is the program version, sent in the User-Agent.
var version = "0.1.0"

// deps are what a run takes from its environment, replaced in tests.
type deps struct {
	transport http.RoundTripper
	now       func() time.Time
	getenv    func(string) string
	stdout    io.Writer
	stderr    io.Writer
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], deps{
		now: time.Now, getenv: os.Getenv, stdout: os.Stdout, stderr: os.Stderr,
	}))
}

// command is one subcommand.
type command struct {
	name    string
	args    string
	summary string
	run     func(ctx context.Context, args []string, d deps) int
}

// commands are the subcommands, in the order help lists them.
var commands = []command{
	{"verify-log", "--base-url URL [--vkey VKEY]... [flags]", "verify the latest checkpoint, the key history, consistency, anchors and (--full) every entry", runVerifyLog},
	{"verify-entry", "<index> --base-url URL [--deep] [flags]", "verify one entry and its inclusion in the latest checkpoint", runVerifyEntry},
	{"verify-batch", "<id> --base-url URL [--check-usage] [--out FILE] [flags]", "verify a revealed probe batch against its commitment", runVerifyBatch},
	{"verify-eval", "<index> --bundle FILE --base-url URL [--all] [flags]", "verify an end-to-end evaluation entry against the lab evidence bundle it names", runVerifyEval},
}

// run runs the command line args and returns the exit code.
func run(ctx context.Context, args []string, d deps) int {
	if len(args) == 0 {
		usage(d.stderr)
		return exitUsage
	}
	switch args[0] {
	case "version", "--version":
		fmt.Fprintf(d.stdout, "fpverify %s\n", version)
		return exitVerified
	case "help", "-h", "--help":
		usage(d.stdout)
		return exitVerified
	}
	for _, c := range commands {
		if c.name == args[0] {
			return c.run(ctx, args[1:], d)
		}
	}
	fmt.Fprintf(d.stderr, "fpverify: unknown command %q\n\n", args[0])
	usage(d.stderr)
	return exitUsage
}

func usage(w io.Writer) {
	var b strings.Builder
	b.WriteString("usage: fpverify <command> [arguments]\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %s %s\n      %s\n", c.name, c.args, c.summary)
	}
	b.WriteString("  version\n  help\n\n")
	b.WriteString("trust flags (every verify command):\n" +
		"  --base-url URL     the gateway's site root (https; http only with --allow-http on loopback)\n" +
		"  --vkey VKEY        pin a log verifier key (first run, or re-pin); repeatable\n" +
		"  --state FILE       the trust state (default $XDG_CONFIG_HOME/fpverify/<origin>.json)\n" +
		"  --bearer-env VAR   send the token in $VAR to the base URL's host\n" +
		"  --allow-http       allow http on a loopback host\n" +
		"  --json             print the report as JSON\n\n" +
		"exit codes: 0 verified, 1 failed, 2 usage error, 3 incomplete\n")
	_, _ = io.WriteString(w, b.String())
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

// trustFlags are the flags every verify command takes.
type trustFlags struct {
	baseURL   string
	vkeys     stringList
	state     string
	bearerEnv string
	allowHTTP bool
	json      bool
}

func (t *trustFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&t.baseURL, "base-url", "", "the gateway's site root")
	fs.Var(&t.vkeys, "vkey", "a pinned log verifier key (repeatable)")
	fs.StringVar(&t.state, "state", "", "the trust state file")
	fs.StringVar(&t.bearerEnv, "bearer-env", "", "the environment variable holding a bearer token for the base URL")
	fs.BoolVar(&t.allowHTTP, "allow-http", false, "allow http on a loopback host")
	fs.BoolVar(&t.json, "json", false, "print the report as JSON")
}

// parseArgs parses flags that may come before or after the positional
// arguments, and returns the positional ones.
func parseArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

// setup is what every verify command does first: the flags, the fetcher
// and the verifier.
func setup(name string, d deps, t *trustFlags, positional []string, wantPositional int) (*verifier, *report, error) {
	if len(positional) != wantPositional {
		return nil, nil, &usageError{msg: fmt.Sprintf("%s takes %d argument(s), got %d", name, wantPositional, len(positional))}
	}
	if t.baseURL == "" {
		return nil, nil, &usageError{msg: name + " needs --base-url"}
	}
	var bearer string
	if t.bearerEnv != "" {
		if bearer = d.getenv(t.bearerEnv); bearer == "" {
			return nil, nil, &usageError{msg: "the environment variable " + t.bearerEnv + " named by --bearer-env is empty"}
		}
	}
	f, err := newFetcher(d.transport, t.baseURL, t.allowHTTP, bearer)
	if err != nil {
		return nil, nil, &usageError{msg: err.Error()}
	}
	rep := &report{Command: name}
	return newVerifier(d, f, rep, t.state, t.vkeys), rep, nil
}

// finish prints the report, or the usage error, and returns the exit code.
func finish(d deps, rep *report, asJSON bool, err error) int {
	var usage *usageError
	if errors.As(err, &usage) {
		fmt.Fprintf(d.stderr, "fpverify: %s\n", usage.msg)
		return exitUsage
	}
	if err != nil {
		rep.record("run", incomplete(err))
	}
	if rep.Result == "" {
		rep.finish()
	}
	if werr := rep.write(d.stdout, asJSON); werr != nil {
		fmt.Fprintf(d.stderr, "fpverify: %s\n", werr)
	}
	return rep.ExitCode
}

var hexLogIDPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func runVerifyLog(ctx context.Context, args []string, d deps) int {
	fs := flag.NewFlagSet("verify-log", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	var t trustFlags
	t.register(fs)
	var opts anchorOptions
	var btcSources stringList
	var full bool
	fs.StringVar(&opts.mode, "anchors", "new", "which anchors to check: new, all or none")
	fs.BoolVar(&opts.requireAnchors, "require-anchors", false, "fail on a UTC day without a verified anchor")
	fs.BoolVar(&opts.requireOTS, "require-ots", false, "fail on an OpenTimestamps proof pending for more than 48 hours")
	fs.BoolVar(&opts.rekorOnline, "rekor-online", false, "fetch every Rekor entry again and check Rekor's consistency")
	fs.StringVar(&opts.rekorLogID, "rekor-log-id", productionRekorLogID, "the Rekor log id (hex SHA-256 of its public key)")
	fs.Var(&btcSources, "btc-source", "an Esplora API for Bitcoin headers (repeatable)")
	fs.StringVar(&opts.btcHeadersFile, "btc-headers", "", "an offline headers file {height: header hex}")
	fs.BoolVar(&full, "full", false, "fetch and check every entry")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return exitUsage
	}
	opts.btcSources = btcSources
	if opts.mode != "new" && opts.mode != "all" && opts.mode != "none" {
		return finish(d, nil, false, &usageError{msg: "--anchors must be new, all or none"})
	}
	if !hexLogIDPattern.MatchString(opts.rekorLogID) {
		return finish(d, nil, false, &usageError{msg: "--rekor-log-id must be 64 lower-case hex digits"})
	}
	v, rep, err := setup("verify-log", d, &t, positional, 0)
	if err != nil {
		return finish(d, rep, t.json, err)
	}
	ok, err := v.establish(ctx)
	if err != nil || !ok {
		return finish(d, rep, t.json, err)
	}
	walkFrom := int64(0)
	if v.saved != nil {
		walkFrom = v.saved.Size
	}
	anchors := v.checkAnchors(ctx, opts)
	if full {
		listed := opts.mode == "all"
		if !listed {
			if anchors, err = v.listAnchors(ctx, 0); err != nil {
				rep.record("anchors", err)
			} else {
				listed = true
			}
		}
		v.checkFull(ctx, walkFrom, anchors, listed)
	}
	rep.finish()
	v.saveState()
	return finish(d, rep, t.json, nil)
}

func runVerifyEntry(ctx context.Context, args []string, d deps) int {
	fs := flag.NewFlagSet("verify-entry", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	var t trustFlags
	t.register(fs)
	var deep bool
	fs.BoolVar(&deep, "deep", false, "also fetch and check every entry the entry cites")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return exitUsage
	}
	v, rep, err := setup("verify-entry", d, &t, positional, 1)
	if err != nil {
		return finish(d, rep, t.json, err)
	}
	index, err := strconv.ParseInt(positional[0], 10, 64)
	if err != nil || index < 0 {
		return finish(d, rep, t.json, &usageError{msg: fmt.Sprintf("%q is not a log index", positional[0])})
	}
	ok, err := v.establish(ctx)
	if err != nil || !ok {
		return finish(d, rep, t.json, err)
	}
	v.verifyEntry(ctx, index, deep)
	rep.finish()
	v.saveState()
	return finish(d, rep, t.json, nil)
}

func runVerifyBatch(ctx context.Context, args []string, d deps) int {
	fs := flag.NewFlagSet("verify-batch", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	var t trustFlags
	t.register(fs)
	var opts batchOptions
	fs.BoolVar(&opts.checkUsage, "check-usage", false, "check the audits that used the batch")
	fs.StringVar(&opts.out, "out", "", "write the revealed content to FILE")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return exitUsage
	}
	v, rep, err := setup("verify-batch", d, &t, positional, 1)
	if err != nil {
		return finish(d, rep, t.json, err)
	}
	if positional[0] == "" {
		return finish(d, rep, t.json, &usageError{msg: "the batch id is empty"})
	}
	ok, err := v.establish(ctx)
	if err != nil || !ok {
		return finish(d, rep, t.json, err)
	}
	v.verifyBatch(ctx, positional[0], opts)
	rep.finish()
	v.saveState()
	return finish(d, rep, t.json, nil)
}

func runVerifyEval(ctx context.Context, args []string, d deps) int {
	fs := flag.NewFlagSet("verify-eval", flag.ContinueOnError)
	fs.SetOutput(d.stderr)
	var t trustFlags
	t.register(fs)
	var bundlePath string
	var all bool
	fs.StringVar(&bundlePath, "bundle", "", "the lab evidence bundle file the entry names")
	fs.BoolVar(&all, "all", false, "also verify every other entry logged for the bundle")
	positional, err := parseArgs(fs, args)
	if err != nil {
		return exitUsage
	}
	v, rep, err := setup("verify-eval", d, &t, positional, 1)
	if err != nil {
		return finish(d, rep, t.json, err)
	}
	index, err := strconv.ParseInt(positional[0], 10, 64)
	if err != nil || index < 0 {
		return finish(d, rep, t.json, &usageError{msg: fmt.Sprintf("%q is not a log index", positional[0])})
	}
	if bundlePath == "" {
		return finish(d, rep, t.json, &usageError{msg: "verify-eval needs --bundle FILE"})
	}
	file, err := readEvalBundle(bundlePath)
	if err != nil {
		return finish(d, rep, t.json, &usageError{msg: err.Error()})
	}
	ok, err := v.establish(ctx)
	if err != nil || !ok {
		return finish(d, rep, t.json, err)
	}
	v.verifyEval(ctx, index, file, all)
	rep.finish()
	v.saveState()
	return finish(d, rep, t.json, nil)
}
