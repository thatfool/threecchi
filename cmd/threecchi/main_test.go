package main

import (
	"flag"
	"os"
	"strings"
	"testing"

	"codeberg.org/snokatt/threecchi/internal/version"
)

// withArgs swaps os.Args and a fresh flag set for one call, since runServer
// defines flags on the global flag.CommandLine.
func withArgs(args ...string) func() {
	oldArgs, oldFlag := os.Args, flag.CommandLine
	os.Args = append([]string{"threecchi"}, args...)
	flag.CommandLine = flag.NewFlagSet("threecchi", flag.ExitOnError)
	return func() { os.Args, flag.CommandLine = oldArgs, oldFlag }
}

func TestRunServerVersion(t *testing.T) {
	defer withArgs("-version")()
	out := capture(t, runServer)
	if !strings.Contains(out, "threecchi "+version.Version) {
		t.Errorf("runServer -version = %q", out)
	}
}

func TestDebugExitBeforeServe(t *testing.T) {
	defer withArgs("debug-test-server-start", "-data", t.TempDir(), "-anonymous", "-fake-sse")()
	out := capture(t, runServer)
	if !strings.Contains(out, "exiting, as requested") {
		t.Errorf("runServer -debug-exit-before-server = %q", out)
	}
}

// TestMainDispatch exercises main's subcommand routing without binding a port:
// both management commands return, the version flag returns early.
func TestMainDispatch(t *testing.T) {
	dir := t.TempDir()

	out := capture(t, func() { defer withArgs("key", "list", "-data", dir)(); main() })
	if !strings.Contains(out, "no api keys") {
		t.Errorf("main key list = %q", out)
	}

	out = capture(t, func() { defer withArgs("config", "list", "-data", dir)(); main() })
	if !strings.Contains(out, "region = us-east-1") {
		t.Errorf("main config list = %q", out)
	}

	out = capture(t, func() { defer withArgs("-version")(); main() })
	if !strings.Contains(out, "threecchi "+version.Version) {
		t.Errorf("main -version = %q", out)
	}
}
