// Command squadvoice-relay is the private relay server of SquadVoice rooms
// (docs/12-relay.md). It is released for Linux only.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"squadvoice/internal/relay"
)

// version is set by the release build (-ldflags "-X main.version=...").
var version = "dev"

func main() {
	// The relay is built and supported for Linux. Other systems are refused so
	// nobody runs an untested build; development tests call internal/relay.
	if runtime.GOOS != "linux" && os.Getenv("SQUADVOICE_RELAY_ANY_OS") != "1" && !(len(os.Args) > 1 && os.Args[1] == "version") {
		fmt.Fprintln(os.Stderr, "squadvoice-relay supports Linux only")
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code := relay.Main(ctx, os.Args[1:], os.Stdout, os.Stderr, version)
	stop()
	os.Exit(code)
}
