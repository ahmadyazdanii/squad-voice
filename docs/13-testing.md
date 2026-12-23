# 13. Testing

This chapter is the testing rule set for SquadVoice. It replaces the old integration tests, which ran real sockets, real goroutines and wall-clock waits. The build and test commands are in [06-development.md](06-development.md).

## 13.1 Why

The old integration tests had these properties:

- They ran real UDP sockets on loopback, real goroutines and real wall-clock waits ("eventually, within 10 s").
- Protocol timers were shrunk for speed (silence timeout 1.5 s, handshake 0.9 s). The tests did not run the product's timings.
- Randomness was not seeded.
- Many assertions depended on time windows.
- Many tests ran in parallel on a 2-4 core CI runner.

The result was failures that depended on scheduling, not on the code. Raising a timeout made the failure go away but did not remove its cause. This chapter replaces that approach.

## 13.2 Test tiers

Every test belongs to exactly one tier. The tier decides what the test may use.

1. **Unit tests.** Pure functions and components that take the time as an argument. Most server, client and relay logic already takes `now`: `server.expire(now)`, the `handshakeLimiter`, `videoPacer.drain(now)`, `Server.relayTick(now)`, the client member's `pump(now)`, and `jitter.Buffer.Push(..., arrival)`. These tests use no goroutines and no sleeps. They pass explicit times.
2. **Deterministic integration tests.** The real `Server`, `Session`, relay and `Engine` run inside a `testing/synctest` bubble over `memnet`. Rules:
   - Time is virtual. It advances only when every goroutine in the bubble is durably blocked.
   - Use the product's default timings. Do not shrink timeouts. A zero-value `Timings{}` means the product defaults.
   - Assert exact virtual times. Example: a silent guest is removed 10 s after its last datagram.
   - Each test takes well under 1 s of real time.
3. **Real-socket smoke tests.** A small number of tests. They run on the real OS network with product timings and generous timeouts. They do not call `t.Parallel`. Their only job is to prove the OS layer: `udpsock` buffers, `CONNRESET`, oversize reads, and loopback.
4. **Real-device tests.** Guarded by an environment variable and never run in CI. Example: `internal/aec/realroom` runs only with `SQUADVOICE_REALROOM=1`.

## 13.3 The network seam

The product talks to the network only through `udpsock`:

- `udpsock.PacketConn` is the socket interface: read and write datagrams, `LocalAddrPort`, `SetReadDeadline`, `Close`.
- `udpsock.Network` opens sockets with `Listen(network, addr)`.
- `udpsock.RealNetwork{}` is the operating system's network. `udpsock.Or(n)` returns `n`, or `RealNetwork{}` when `n` is nil.
- `udpsock.Socket(c)` returns the OS socket behind a `PacketConn`. It is used only for Windows QoS. QoS is therefore available only on real sockets, never on `memnet`.

A nil `Network` always means the real network, so production code does not change. Tests pass an in-memory network through these fields:

| Component | Field |
|-----------|-------|
| Server | `server.Config.Network` |
| Client | `client.Config.Network` |
| Relay control | `relayctl.DialConfig.Network` |
| Relay | `relay.RunOptions.Network` |
| Port mapping | `nat.Gateway.Network` (STUN and PCP packets; UPnP is HTTP and is faked at its `http.Client`) |
| Engine | `engine.Options.ClientNetwork` (the engine's server hook sets `server.Config.Network`) |

Do not add package-level variables or build tags to swap the network.

## 13.4 memnet

`internal/memnet` is a deterministic in-memory UDP network. It implements `udpsock.Network`.

- **Hosts and addresses.** `memnet.New(seed)` returns a network. `Network.Host(ip)` returns a `Host` with one IP address. A socket of a host binds to that address, to the unspecified address, or to loopback. A datagram sent to `127.0.0.1` reaches a socket on the sender's own host. `Network.Listen` is the default host 10.0.0.1.
- **Blocking reads.** A blocked read waits on a channel. It is durable, so `synctest` sees it as blocked.
- **Deadlines.** `SetReadDeadline` uses `time.AfterFunc`, which is a bubble timer.
- **Close.** A blocked reader returns `net.ErrClosed`.
- **Receive cap.** A socket holds at most `memnet.RecvQueueBytes` (1 MiB). Datagrams beyond that are dropped, as the OS does. `memnet.MaxDatagram` is 65507 bytes.
- **Link rules.** `SetLink(from, to, memnet.Link{...})` sets a rule for one direction. `SetDefaultLink` sets the rule for every other pair. `Link` has:
  - `Loss`: drop probability.
  - `Latency` and `Jitter`: a fixed delay plus a uniform random delay in `[0, Jitter)`. Jitter reorders datagrams.
  - `Blackout`: drop everything.
- **Seeding.** All random choices (loss, jitter) come from one generator seeded by `memnet.New(seed)`. The same seed gives the same run.
- **Observer.** `Network.Observe(f)` calls `f` for every datagram sent, with time, addresses, a copy of the payload and whether it was dropped. Tests use it to count packets and read exact send times.
- **Not simulated.** IPv6 (`udp6` fails with an error). ICMP and `CONNRESET`. Those belong to the real-socket smoke tier.

## 13.5 Rules for every test

1. No `time.Sleep` for synchronisation in unit or integration tests. Inside a bubble, `time.Sleep` advances virtual time. It is allowed only to advance time on purpose ("let the guest be silent for 11 s"). Wait for a condition with `synctest.Wait()` or by checking state after an advance.
2. No wall-clock deadlines. Do not write "eventually within 10 s" with real time. Use virtual time and exact assertions.
3. Seed every random source that affects behaviour. Example: `dsp.NewGateSeeded(seed)`, `memnet.New(seed)`.
4. Assert on counts and exact virtual times, not on rates measured over wall time.
5. No real disk fsync loops inside a bubble. Make intervals configurable. Example: `relaytest.Options.Watch` and `relaytest.Options.StatusEvery` default to real-time values and are set long in bubble tests.
6. No goroutines started outside the bubble that the bubble waits on. Every goroutine the test waits for must start inside the bubble.
7. Every new or changed test must pass `go test -count=50` before merge. Integration-tier tests must pass `-count=200`.
8. Never "fix" a flaky test by raising a timeout. Find the cause. If the cause is in the test, fix the test. If it is in the code, fix the code.

## 13.6 CI

Target state. The CI work is a separate change.

- Tests run in parallel shards. One aggregate check named `test` reports the result.
- Docs-only changes skip the test shards.
- A nightly job (`.github/workflows/nightly.yml`) runs the packages that have moved to virtual time 50 times with `-shuffle=on`, on Windows and Linux, and 3 times with the race detector on Linux. Add a package to it when its migration is done.
- Real-socket smoke tests (build tag `smoke`, named `TestSmoke*`) run in their own shard, one package at a time. The shard finds the packages by the build tag. Done.

## 13.7 Migration plan

Each phase is its own pull request with green CI.

0. **Foundation.** The network seam, `memnet`, and the first bubble tests for server, relay and engine. (This change.)
1. **Server.** Move the server integration tests to bubbles. Extract unit tests for the pacer, link loss and limiter assertions. (Done.)
2. **Client.** Same treatment. (Done.)
3. **Relay and relayctl.** Same treatment. (Done. `relayctl` has no tests of its own.)
4. **Engine.** Same treatment. (Done.)
5. **Components.** The places that were not fake: `share`, the music player, the audio runner, `nat`, `update`, `config`, `ui`, the `screen` capture limiter, the free running `aec` estimator and the `dsp` gates. (Done. Exceptions: tests of Windows devices and the OS, and the loopback HTTP and ICMP tests of `nat`, `update` and `udpsock`, stay on real time.)
6. **Smoke suite and CI.** A separate real-time job, a nightly flake hunter, and Linux `-race` on the relay job (CGO enabled for tests only).

After each phase, delete the real-socket tests that it supersedes.

## 13.8 How to write a bubble test

The model is `internal/server/bubble_test.go`. The shape is:

```go
func TestSilentGuestExpires(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		nw := memnet.New(1)                                   // seeded network
		guestNet := nw.Host(netip.MustParseAddr("10.0.0.2"))  // one host per device

		h := newHost(t, hostOpts{nw: nw, listen: "10.0.0.1:7788",
			tm: func(tm *Timings) { *tm = Timings{} }})       // product timings
		g := newPeerNet(t, "Guest", kp(t), func(tm *client.Timings) { *tm = client.Timings{} }, guestNet)
		h.join(t, g, false)

		g.CloseWithoutBye()                                   // goes silent
		synctest.Wait()                                       // all goroutines blocked
		time.Sleep(h.srv.tm.SilenceTimeout + h.srv.tm.Tick)   // advance virtual time
		if n := len(h.srv.Users()); n != 1 {
			t.Fatalf("users = %d, want 1 after the guest expired", n)
		}
	})
}
```

Notes:

- `newHost`, `newPeerNet`, `kp` and `hostOpts` are helpers in `internal/server/helpers_test.go`. Use them. Do not write new ones unless needed.
- The example advances time with `time.Sleep`, which is allowed here because it is an explicit advance, not a wait for a condition.
- For an exact check, record the last datagram with `nw.Observe` and assert the expiry time against it, as `bubble_test.go` does.
- Do not use `time.Since` against real time in a bubble. Read `time.Now()` inside the bubble, which is virtual.
- Keep the real-time limit check at the end of the test only if the test is known to be fast. It is a guard against a test that accidentally waits on real I/O.
