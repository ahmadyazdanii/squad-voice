package relay

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"squadvoice/internal/e2e"
	"squadvoice/internal/proto"
)

const usage = `squadvoice-relay: a private relay for SquadVoice rooms

Usage:
  squadvoice-relay init --public HOST[:PORT][,HOST...] [--port 7788] [--data DIR]
  squadvoice-relay run [--data DIR] [--listen :7788] [--max-members 16] [--max-mbps N] [--max-rooms 8] [--log-ips]
  squadvoice-relay address [--data DIR]
  squadvoice-relay reset-owner [--data DIR]
  squadvoice-relay status [--data DIR]
  squadvoice-relay version

The data directory defaults to /var/lib/squadvoice-relay.
`

// DefaultDataDir is where a relay keeps its state unless told otherwise.
const DefaultDataDir = "/var/lib/squadvoice-relay"

// Main runs the command line. It returns the process exit code. ctx ends the
// `run` command (the program cancels it on SIGINT and SIGTERM).
func Main(ctx context.Context, args []string, stdout, stderr io.Writer, version string) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("squadvoice-relay "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("data", DefaultDataDir, "data directory")
	fail := func(err error) int {
		fmt.Fprintln(stderr, "squadvoice-relay:", err)
		return 1
	}
	switch cmd {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "squadvoice-relay %s (protocol %d)\n", version, proto.Version)
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return 0
	case "init":
		public := fs.String("public", "", "public address members reach the relay at: HOST[:PORT], comma separated")
		port := fs.Int("port", DefaultPort, "UDP port to listen on")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		res, err := Init(InitOptions{Dir: *dir, Public: *public, Port: *port})
		if err != nil {
			return fail(err)
		}
		fmt.Fprintf(stdout, "Relay address (give it to the owner's app):\n  %s\n\n", res.Address)
		printClaim(stdout, res)
		fmt.Fprintf(stdout, "\nOpen UDP port %d in the firewall, then start the relay with `squadvoice-relay run`.\n", *port)
		return 0
	case "run":
		listen := fs.String("listen", "", "listen address (default :PORT saved by init)")
		maxMembers := fs.Int("max-members", 0, "most members in the room (default and highest 16)")
		maxMbps := fs.Float64("max-mbps", 0, "cap on the total send bandwidth in Mbit/s (default: none)")
		maxRooms := fs.Int("max-rooms", DefaultMaxRooms, "most rooms the owner can have, the first included (1 to 32)")
		logIPs := fs.Bool("log-ips", false, "put client addresses in the log")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		log := slog.New(slog.NewTextHandler(stderr, nil))
		err := Run(ctx, RunOptions{Dir: *dir, Listen: *listen, MaxMembers: *maxMembers, MaxMbps: *maxMbps, MaxRooms: *maxRooms, LogIPs: *logIPs,
			Version: version, Logger: log})
		if err != nil {
			return fail(err)
		}
		return 0
	case "address":
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		st, err := OpenDirReadOnly(*dir)
		if err != nil {
			return fail(err)
		}
		k, err := st.LoadKey()
		if err != nil {
			return fail(err)
		}
		cfg, err := st.LoadConfig(k.Public)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, cfg.Address)
		return 0
	case "reset-owner":
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		start := time.Now()
		res, err := ResetOwner(*dir, start)
		if err != nil {
			return fail(err)
		}
		fmt.Fprintln(stdout, "The owner is forgotten on disk: the old device can no longer manage this relay,")
		fmt.Fprintln(stdout, "and its remembered members, invites and guest passes are gone.")
		out, rs := WaitForReset(*dir, start, ResetWait)
		switch out {
		case ResetConfirmed:
			fmt.Fprintf(stdout, "The running relay (pid %d) has confirmed that it has no owner and has closed its room.\n", rs.PID)
		case ResetNoRelay:
			fmt.Fprintln(stdout, "No running relay was found; the next start of the relay reads the new state.")
		case ResetUnconfirmed:
			fmt.Fprintf(stderr, "WARNING: the running relay (pid %d) did not confirm within %s that it has no owner.\n", rs.PID, ResetWait)
			fmt.Fprintln(stderr, "The old owner may still be in control of the room until the service is restarted.")
			fmt.Fprintln(stderr, "Restart it (for example `systemctl restart squadvoice-relay`), then claim the relay again.")
		}
		fmt.Fprintln(stdout, "Claim the relay again with:")
		fmt.Fprintln(stdout)
		printClaim(stdout, res)
		if out == ResetUnconfirmed {
			return 3
		}
		return 0
	case "status":
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		return printStatus(stdout, *dir, version)
	}
	fmt.Fprintf(stderr, "squadvoice-relay: unknown command %q\n\n%s", cmd, usage)
	return 2
}

func printClaim(w io.Writer, res *InitResult) {
	fmt.Fprintf(w, "Claim code (single use, valid until %s, 10 minutes):\n  %s\n",
		res.Expires.Local().Format("15:04:05"), res.ClaimCode)
}

// printStatus prints what an operator needs and no secret: no keys, no claim
// code, no invite secrets, no addresses of members.
func printStatus(w io.Writer, dir, version string) int {
	st, err := OpenDirReadOnly(dir)
	if err != nil {
		fmt.Fprintln(w, "status: cannot open the data directory:", err)
		return 1
	}
	fmt.Fprintf(w, "version: %s (protocol %d)\n", version, proto.Version)
	state, err := st.LoadReadOnly() // status never changes a file
	if err != nil {
		if errors.Is(err, ErrNotInitialized) {
			fmt.Fprintln(w, "initialised: no")
			return 1
		}
		fmt.Fprintln(w, "initialised: yes")
		fmt.Fprintln(w, "state: DAMAGED, the relay will not start:", err)
		return 1
	}
	fmt.Fprintln(w, "initialised: yes")
	fmt.Fprintf(w, "port: %d\n", state.Config.Port)
	now := time.Now()
	if state.Owner != nil {
		fmt.Fprintf(w, "owner: set (claimed %s)\n", state.Owner.Claimed.Local().Format("2006-01-02 15:04"))
	} else {
		fmt.Fprintln(w, "owner: not set")
		if state.Claim != nil && now.Before(state.Claim.Expires) {
			fmt.Fprintf(w, "claim code: pending until %s\n", state.Claim.Expires.Local().Format("15:04:05"))
		} else {
			fmt.Fprintln(w, "claim code: none valid (run `reset-owner` for a new one)")
		}
	}
	if state.Owner != nil {
		oid := OwnerIdentity(state.Owner)
		if r, err := e2e.ParseSignedRegistry(state.Registry, oid); err == nil {
			fmt.Fprintf(w, "registry: version %d, %d remembered members\n", r.Version, len(r.Entries))
		} else {
			fmt.Fprintln(w, "registry: none")
		}
		if r, err := e2e.ParseSignedRules(state.Rules, oid); err == nil {
			fmt.Fprintf(w, "rules: version %d\n", r.Version)
		} else {
			fmt.Fprintln(w, "rules: none")
		}
	}
	invites, active, ended := len(state.Invites), len(state.Passes.Active), len(state.Passes.Ended)
	if n := len(state.Rooms); n > 0 {
		fmt.Fprintf(w, "rooms: %d (the registry and rules above are the first room's)\n", n+1)
		for _, r := range state.Rooms {
			invites, active, ended = invites+len(r.Invites), active+len(r.Passes.Active), ended+len(r.Passes.Ended)
		}
	}
	fmt.Fprintf(w, "invites: %d active\n", invites)
	fmt.Fprintf(w, "guest passes: %d active, %d ended\n", active, ended)
	if rs, ok := st.readStatus(now); ok {
		fmt.Fprintf(w, "running: yes (pid %d, up %s, version %s)\n", rs.PID, now.Sub(time.Unix(rs.Started, 0)).Round(time.Second), rs.RelayVersion)
		fmt.Fprintf(w, "room: %d members, %d waiting, owner connected: %v\n", rs.Members, rs.Waiting, rs.OwnerHere)
	} else {
		fmt.Fprintln(w, "running: no")
	}
	return 0
}
