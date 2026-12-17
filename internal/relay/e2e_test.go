package relay_test

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"squadvoice/internal/client"
	"squadvoice/internal/invite"
	"squadvoice/internal/proto"
	"squadvoice/internal/relay/relaytest"
	"squadvoice/internal/relayctl"
	"squadvoice/internal/relaywire"
)

func cliTimings() client.Timings {
	return client.Timings{
		HandshakeTimeout: 900 * time.Millisecond, HandshakeRetransmit: 100 * time.Millisecond,
		PingInterval: 100 * time.Millisecond, SilenceTimeout: 800 * time.Millisecond,
		BackoffStart: 30 * time.Millisecond, BackoffMax: 150 * time.Millisecond,
		ReconnectGiveUp: 3 * time.Second,
	}
}

// tapLog keeps every payload the relay's forwarder can see.
type tapLog struct {
	mu    sync.Mutex
	all   [][]byte
	types map[byte]int
}

func (l *tapLog) tap(toServer bool, uid uint8, p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.types == nil {
		l.types = map[byte]int{}
	}
	if len(p) > 0 {
		l.types[p[0]]++
	}
	l.all = append(l.all, append([]byte(nil), p...))
}

// A real owner (the end-to-end host client with the relay's control channel on
// the same session) and a real member talk through the relay. What the relay's
// forwarder sees holds no name and no voice content.
func TestRelayCarriesAnEndToEndRoomBlindly(t *testing.T) {
	t.Parallel()
	var tl tapLog
	r := relaytest.New(t, relaytest.Options{Tap: tl.tap})
	owner := relaytest.NewOwner(t)
	r.Claim(owner).Close() // the claim session says goodbye; the owner app reconnects as itself
	relaytest.Eventually(t, 3*time.Second, "owner away", func() bool { return !r.Srv().RelayInfo().OwnerHere })

	const ownerName, aliceName = "OwnerSecretName", "AliceSecretName"
	marker := bytes.Repeat([]byte("PLAINTEXT-VOICE-MARKER-"), 6)

	var ctl *relayctl.Controller
	var ownerCli *client.Session
	var ownerHeard, aliceHeard atomic.Int32
	keyOf := func(uid uint8) ([32]byte, bool) {
		if ctl == nil {
			return [32]byte{}, false
		}
		for _, m := range ctl.Snapshot().Members {
			if m.UID == uid {
				return m.Key, true
			}
		}
		return [32]byte{}, false
	}
	ownerCli = client.New(client.Config{Key: owner.Key, Sign: owner.Sign, Name: ownerName, Timings: cliTimings(), Bind4: "127.0.0.1:0",
		Host:      &client.HostConfig{Room: owner.Room, Epochs: &client.MemEpochs{}, KeyOf: keyOf},
		OnControl: func(pl []byte) { ctl.Handle(pl) },
		OnVoice: func(u uint8, _ uint16, _ byte, opus []byte) {
			if bytes.Equal(opus, marker) {
				ownerHeard.Add(1)
			}
		}})
	t.Cleanup(ownerCli.Close)
	ctl = relayctl.New(ownerCli.SendControl)
	if err := ownerCli.ConnectDirect(r.Addr.Key, r.Run.Addr); err != nil {
		t.Fatal(err)
	}
	relaytest.Eventually(t, 5*time.Second, "owner connected", func() bool { return ownerCli.State() == client.StateConnected })

	ctx := context.Background()
	inv, err := ctl.CreateInvite(ctx, &r.Addr, owner.ID, owner.Room, invite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	mk, _ := proto.GenerateKeypair()
	alice := client.New(client.Config{Key: mk, Name: aliceName, Timings: cliTimings(), Bind4: "127.0.0.1:0",
		OnVoice: func(u uint8, _ uint16, _ byte, opus []byte) {
			if bytes.Equal(opus, marker) {
				aliceHeard.Add(1)
			}
		}})
	t.Cleanup(alice.Close)
	if err := alice.ConnectInvite(inv.Code); err != nil {
		t.Fatal(err)
	}

	// the owner learns who waits from the relay (transport key and user ID) and the
	// name from the member's own join request over the pairwise channel
	var join client.JoinInfo
	relaytest.Eventually(t, 8*time.Second, "join request", func() bool {
		for _, j := range ownerCli.Joins() {
			if j.Name == aliceName {
				join = j
				return true
			}
		}
		return false
	})
	var waitID uint32
	relaytest.Eventually(t, 5*time.Second, "waiting entry", func() bool {
		for _, w := range ctl.Snapshot().Waiting {
			if w.UID == join.UID && w.Key == join.Identity.X25519 {
				waitID = w.ID
				return true
			}
		}
		return false
	})
	pass, _, err := relayctl.NewGuestPass(owner.Sign, owner.Room, join.Identity, join.Name, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := ctl.AllowOnce(ctx, waitID, pass); err != nil {
		t.Fatal(err)
	}
	relaytest.Eventually(t, 8*time.Second, "alice connected", func() bool { return alice.State() == client.StateConnected })

	// voice both ways, once the keys have travelled
	relaytest.Eventually(t, 15*time.Second, "voice both ways", func() bool {
		_ = alice.SendVoice(uint16(time.Now().UnixNano()), 0, marker)
		_ = ownerCli.SendVoice(uint16(time.Now().UnixNano()), 0, marker)
		return ownerHeard.Load() > 0 && aliceHeard.Load() > 0
	})

	// the relay saw both voice and pairwise traffic, and none of it is readable
	tl.mu.Lock()
	defer tl.mu.Unlock()
	if tl.types[proto.MsgVoiceC2S] == 0 || tl.types[proto.MsgVoiceS2C] == 0 || tl.types[proto.MsgPairC2S] == 0 {
		t.Fatalf("the tap saw too little: %v", tl.types)
	}
	for i, p := range tl.all {
		for _, secret := range [][]byte{[]byte(ownerName), []byte(aliceName), []byte("SecretName"), []byte("PLAINTEXT-VOICE"), marker[:12]} {
			// The guest pass is the owner's own signed document and carries the name
			// the owner approved (members show it while the owner is away), so the
			// relay sees that one name, in the Decide that holds the pass.
			if p[0] == relaywire.MsgDecide && bytes.Contains([]byte(aliceName), secret) {
				continue
			}
			if bytes.Contains(p, secret) {
				t.Fatalf("payload %d (type %#x) shows %q to the relay", i, p[0], secret)
			}
		}
	}
	// the relay's own state names nobody: its member list holds keys and user IDs only
	for _, m := range ctl.Snapshot().Members {
		if m.Key == ([32]byte{}) {
			t.Fatal("member without key")
		}
	}
}

// The relay program never uses the end-to-end package for anything but the
// owner's public documents: it holds no content key, and no file of the
// forwarder or the relay's own code opens, seals or generates one.
func TestRelayUsesNoContentKeyCode(t *testing.T) {
	allowed := map[string]bool{
		"PublicIdentity": true, "RoomID": true, "ParseSignedRegistry": true, "ParseSignedRules": true, "VerifyGuestPass": true,
		"VerifyBinding": true, "NewRegistryTracker": true, "NewRulesTracker": true, "MaxSignedRegistry": true, "SignedRulesLen": true,
		"MinSignedGuestPassLen": true, "MaxSignedGuestPassLen": true, "MaxEndedPasses": true, "ErrWrongRoom": true, "ErrVersionStale": true, "RegistryTracker": true,
		"RulesTracker": true, "Registry": true, "Rules": true,
	}
	dirs := []string{".", "../server", "../relayctl", "../relaywire"}
	fset := token.NewFileSet()
	for _, d := range dirs {
		files, _ := filepath.Glob(filepath.Join(d, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			af, err := parser.ParseFile(fset, f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, im := range af.Imports {
				p := strings.Trim(im.Path.Value, `"`)
				if p == "squadvoice/internal/client" || p == "squadvoice/internal/engine" || p == "squadvoice/internal/audio" {
					t.Errorf("%s imports %s", f, p)
				}
				if p == "squadvoice/internal/e2e" && (d == "../server" || d == "../relaywire") {
					t.Errorf("%s imports the end-to-end package", f)
				}
			}
			ast.Inspect(af, func(n ast.Node) bool {
				if se, ok := n.(*ast.SelectorExpr); ok {
					if id, ok := se.X.(*ast.Ident); ok && id.Name == "e2e" && !allowed[se.Sel.Name] && !strings.Contains(f, "relayctl") {
						t.Errorf("%s uses e2e.%s", f, se.Sel.Name)
					}
				}
				return true
			})
		}
	}
}
