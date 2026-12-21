// Command rolloutlab-labproxy is the lab delay proxy (RL-FR-19). The lab runs it as a lab-owned
// container (no capabilities, read-only rootfs, non-root, internal lab network only) in front of a
// fault target, sets its latency by exec'ing "set" and holds or releases all forwarded traffic by
// exec'ing "mode stall" / "mode forward" (stall faults on the kube lab, RL-FR-35); it never runs
// inside a guest.
//
//	rolloutlab-labproxy serve -route 5432=rl-lab-postgres:5432 [-route ...]
//	rolloutlab-labproxy set -latency-ms 200 -jitter-ms 20
//	rolloutlab-labproxy mode stall|forward
//	rolloutlab-labproxy ready -port 5432 [-port ...]
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/lab/proxy"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	if len(os.Args) < 2 {
		fail("usage: rolloutlab-labproxy serve|set|mode|ready [flags]")
	}
	switch os.Args[1] {
	case "serve":
		serve(os.Args[2:])
	case "set":
		set(os.Args[2:])
	case "mode":
		mode(os.Args[2:])
	case "ready":
		ready(os.Args[2:])
	default:
		fail("unknown command " + strconv.Quote(os.Args[1]))
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, msg)
	os.Exit(2)
}

func serve(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var routes multi
	fs.Var(&routes, "route", "<port>=<host>:<port> (repeatable)")
	state := fs.String("state", proxy.StatePath, "latency state file")
	modeState := fs.String("mode-state", proxy.ModePath, "forwarding mode state file")
	_ = fs.Parse(args)
	if len(routes) == 0 {
		fail("serve: at least one -route")
	}
	if err := proxy.WriteState(*state, proxy.Latency{}); err != nil {
		fail("serve: " + err.Error())
	}
	if err := proxy.WriteMode(*modeState, proxy.ModeForward); err != nil {
		fail("serve: " + err.Error())
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	p := proxy.New(time.Now().UnixNano())
	go p.Watch(ctx, *state, 50*time.Millisecond)
	go p.WatchMode(ctx, *modeState, 50*time.Millisecond)
	errs := make(chan error, len(routes))
	for _, s := range routes {
		r, err := proxy.ParseRoute(s)
		if err != nil {
			fail("serve: " + err.Error())
		}
		ln, err := net.Listen("tcp", r.Listen)
		if err != nil {
			fail("serve: " + err.Error())
		}
		go func() { errs <- p.Serve(ctx, ln, r.Upstream) }()
	}
	select {
	case <-ctx.Done():
	case err := <-errs:
		if err != nil {
			fail("serve: " + err.Error())
		}
	}
}

func set(args []string) {
	fs := flag.NewFlagSet("set", flag.ExitOnError)
	ms := fs.Int("latency-ms", 0, "latency per direction")
	jit := fs.Int("jitter-ms", 0, "maximum random extra latency")
	state := fs.String("state", proxy.StatePath, "latency state file")
	_ = fs.Parse(args)
	l, err := proxy.ParseState(proxy.FormatState(proxy.Latency{Ms: *ms, JitterMs: *jit}))
	if err != nil {
		fail("set: " + err.Error())
	}
	// Returns only once the serving proxy applied the latency (RL-FR-19).
	if err := proxy.SetAndWait(*state, l, 5*time.Second); err != nil {
		fail("set: " + err.Error())
	}
}

// mode holds (stall) or releases (forward) all forwarded traffic; it returns only once the serving
// proxy applied the mode (RL-FR-19, RL-FR-35).
func mode(args []string) {
	fs := flag.NewFlagSet("mode", flag.ExitOnError)
	state := fs.String("state", proxy.ModePath, "forwarding mode state file")
	_ = fs.Parse(args)
	if fs.NArg() != 1 || (fs.Arg(0) != proxy.ModeStall && fs.Arg(0) != proxy.ModeForward) {
		fail("mode: want stall or forward")
	}
	if err := proxy.SetModeAndWait(*state, fs.Arg(0), 5*time.Second); err != nil {
		fail("mode: " + err.Error())
	}
}

func ready(args []string) {
	fs := flag.NewFlagSet("ready", flag.ExitOnError)
	var ports multi
	fs.Var(&ports, "port", "listen port to probe (repeatable)")
	_ = fs.Parse(args)
	for _, p := range ports {
		c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", p), time.Second)
		if err != nil {
			fail("ready: " + err.Error())
		}
		c.Close()
	}
}
