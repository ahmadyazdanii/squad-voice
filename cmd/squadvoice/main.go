// Command squadvoice is the SquadVoice voice chat application.
package main

import (
	"flag"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/app"

	"squadvoice/internal/client"
	"squadvoice/internal/config"
	"squadvoice/internal/engine"
	"squadvoice/internal/resume"
	"squadvoice/internal/sched"
	"squadvoice/internal/tray"
	"squadvoice/internal/ui"
	"squadvoice/internal/update"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

const windowTitle = "SquadVoice"

// shutdownBudget bounds how long closing may take (Bye packets, UPnP unmap).
const shutdownBudget = 3 * time.Second

func main() {
	dataFlag := flag.String("data", "", "use this folder for settings and identity (allows several instances)")
	portFlag := flag.Int("port", 0, "UDP port to host on (default 7788)")
	selfTest := flag.Bool("update-selftest", false, "print the version and exit (used to check a downloaded update)")
	updatedFrom := flag.String("updated-from", "", "set by the updater: the version this one replaced")
	resumeTok := flag.String("resume", "", "set by the updater: token of the resume file of the room to restore")
	flag.Parse()
	if *selfTest {
		// Before anything else: no window, socket or file.
		os.Exit(runSelfTest(os.Stdout, version))
	}

	dir := *dataFlag
	if dir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			fatal(err)
		}
		dir = filepath.Join(base, "SquadVoice")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		fatal(err)
	}
	logCrashes(dir)

	// Instances with -data get their own tray window class, so they never
	// collide with (or get mistaken for) the normal instance.
	trayKey := ""
	if *dataFlag != "" {
		abs, _ := filepath.Abs(dir)
		h := fnv.New32a()
		h.Write([]byte(strings.ToLower(abs)))
		trayKey = fmt.Sprintf("%08x", h.Sum32())
	}
	class := tray.ClassFor(trayKey)
	if *dataFlag == "" {
		release, first := singleInstance()
		if !first && *updatedFrom != "" {
			// The old version is still closing: wait for it to let go.
			for i := 0; i < 100 && !first; i++ {
				time.Sleep(200 * time.Millisecond)
				release, first = singleInstance()
			}
		}
		if !first {
			// Another instance runs, maybe hidden in the tray: ask it to show itself.
			if !tray.PostCommand(class, tray.MsgOpen) {
				focusExisting(windowTitle)
			}
			return
		}
		defer release()
	}
	setDPIAware()
	engine.TuneRuntime()

	cfg := config.Open(filepath.Join(dir, "config.json"))
	if *portFlag != 0 {
		cfg.Update(func(s *config.Settings) { s.Port = *portFlag })
	}
	eng, err := engine.New(engine.Options{DataDir: dir, Config: cfg, RoomCreation: true})
	if err != nil {
		fatal(err)
	}

	a := &application{dir: dir, cfg: cfg, eng: eng, openReq: make(chan struct{}, 1), seen: map[engine.RequestRef]bool{}}
	a.startUpdater(*dataFlag != "")
	if *updatedFrom != "" && *resumeTok != "" {
		// This start is the restart of an update during a call: put the room back.
		go func() {
			defer recoverToLog(dir)
			_, _ = eng.ResumeAfterUpdate(*resumeTok)
		}()
	} else {
		resume.Remove(dir) // never leave a resume file for a later start
	}
	a.tr, err = tray.New(class, tray.Callbacks{
		Open:       a.open,
		Command:    a.command,
		Message:    a.message,
		EndSession: func() { a.quitWith(false) },
	})
	if err != nil {
		a.tr = nil // no tray: closing the window will quit
	}
	a.gui = ui.New(ui.Options{
		Backend: eng, Config: cfg, Title: windowTitle, OnMinimized: a.trimMemory,
		OnChange: a.onChange, TrayAvailable: a.tr.Available, Version: version, OnOpenRequest: a.open,
		Update: a.updControl(),
	})

	go func() {
		defer recoverToLog(dir)
		for {
			if a.gui.RunWindow() == ui.ResultQuit {
				a.quit()
			}
			a.windowClosedToTray()
			<-a.openReq
		}
	}()
	app.Main()
}

type application struct {
	dir     string
	cfg     *config.Store
	eng     *engine.Engine
	gui     *ui.App
	tr      *tray.Tray
	openReq chan struct{}

	quitOnce sync.Once

	mu        sync.Mutex
	seen      map[engine.RequestRef]bool
	prevPhase engine.Phase
	prevEnd   client.Reason

	inRoom atomic.Bool // connected (or reconnecting) in a room

	updater    *update.Updater
	exePath    string
	afterLeave atomic.Bool // install the update when the user leaves the room
	installMu  sync.Mutex
	wasInRoom  bool
}

// trimMemory is called when the window is minimized. Paging out the working
// set makes the next packets and audio callbacks take page faults, which is
// the wrong trade while a voice call is running next to a game, so it only
// happens when we are not in a room.
func (a *application) trimMemory() {
	if a.inRoom.Load() {
		return
	}
	trimMemory()
}

// open shows the window: raise it if it exists, otherwise create a new one.
func (a *application) open() {
	if a.gui.WindowOpen() {
		a.gui.Raise()
		return
	}
	select {
	case a.openReq <- struct{}{}:
	default:
	}
}

func (a *application) command(id int) {
	s := a.eng.Snapshot()
	switch id {
	case tray.CmdMute:
		a.eng.SetMuted(!s.Muted)
	case tray.CmdDeafen:
		a.eng.SetDeafened(!s.Deafened)
	case tray.CmdLeave:
		go a.eng.Leave() // may wait for the relay; this is the tray's thread
	case tray.CmdStopShare:
		a.eng.StopShare()
	case tray.CmdStopMusic:
		a.eng.StopMusic()
	case tray.CmdUpdate:
		go a.installNow()
	case tray.CmdQuit:
		a.quit()
	}
}

// message handles commands posted to the tray window by other processes.
func (a *application) message(cmd int) {
	switch cmd {
	case tray.MsgQuit:
		a.quit()
	case tray.MsgStats:
		a.dumpStats()
	}
}

// dumpStats writes process counters for leak checks.
func (a *application) dumpStats() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	txt := fmt.Sprintf("goroutines=%d heapAlloc=%d windowOpen=%v trayAvailable=%v\n",
		runtime.NumGoroutine(), m.HeapAlloc, a.gui.WindowOpen(), a.tr.Available())
	_ = os.WriteFile(filepath.Join(a.dir, "stats.txt"), []byte(txt), 0o600)
}

// quit saves settings, leaves the room, removes the tray icon, and exits,
// giving up on slow steps after the budget so the process always ends.
func (a *application) quit() { a.quitWith(true) }

// quitWith is quit; closeTray is false when called on the tray thread itself
// (logoff), which cannot wait for its own shutdown.
func (a *application) quitWith(closeTray bool) {
	a.quitFlow(closeTray, a.eng.Close)
}

// quitFlow is quitWith with the way the engine is closed: Close, or
// CloseForUpdate when the room is handed to the new version.
func (a *application) quitFlow(closeTray bool, closeEngine func()) {
	a.quitOnce.Do(func() {
		// Settings first: a slow network step (UPnP unmap) must not lose them.
		_ = a.cfg.Flush()
		a.swapOnQuit()
		done := make(chan struct{})
		go func() {
			closeEngine()
			_ = a.cfg.Close()
			if closeTray {
				a.tr.Close()
			}
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(shutdownBudget):
			_ = a.cfg.Flush()
		}
		os.Exit(0)
	})
	select {} // another goroutine is exiting the process
}

// windowClosedToTray runs after the window was closed but the app lives on.
func (a *application) windowClosedToTray() {
	_ = a.cfg.Flush()
	if a.cfg.Get().TrayHintShown {
		return
	}
	a.cfg.Update(func(s *config.Settings) { s.TrayHintShown = true })
	a.tr.Balloon("SquadVoice", "SquadVoice is still running. Right-click the icon to quit.")
}

// onChange keeps the tray tooltip and menu current and, while the window is
// hidden, raises balloons for events that need attention. Balloons never carry
// invite codes, addresses or safety codes.
func (a *application) onChange() {
	s := a.eng.Snapshot()
	inRoom := s.Phase == engine.PhaseConnected || s.Phase == engine.PhaseReconnecting
	a.inRoom.Store(inRoom)
	a.afterLeaveCheck(inRoom)
	if inRoom {
		sched.Boost() // stay on time while a game uses the CPU
	} else {
		sched.Restore()
	}
	a.tr.SetState(tray.State{
		InRoom: inRoom, Connecting: s.Phase == engine.PhaseConnecting,
		Reconnecting: s.Phase == engine.PhaseReconnecting,
		Waiting:      s.Phase == engine.PhaseWaiting, Muted: s.Muted, Deafened: s.Deafened,
		ServerMuted: inRoom && s.Self.ServerMuted,
		// Talking changes arrive as engine notifications (coalesced); the tray
		// debounces them before it touches the icon.
		Talking: inRoom && s.Talking,
		People:  len(s.Users), Sharing: inRoom && s.MyShare.Active,
		PlayingMusic: inRoom && s.Music.MyMusic(),
		UpdateReady:  a.updateReady(),
	})

	hidden := !a.gui.WindowOpen()
	requests := a.eng.Requests()
	a.mu.Lock()
	asks := newRequests(a.seen, requests)
	var balloons []string
	if s.Phase == engine.PhaseReconnecting && a.prevPhase == engine.PhaseConnected {
		balloons = append(balloons, "Connection lost. Reconnecting...")
	}
	if s.EndReason != client.ReasonNone && s.EndReason != a.prevEnd {
		balloons = append(balloons, s.EndText)
	}
	a.prevPhase, a.prevEnd = s.Phase, s.EndReason
	a.mu.Unlock()
	if !hidden {
		balloons = nil
	}
	if !a.gui.WindowVisible() {
		balloons = append(asks, balloons...) // somebody waits for an answer
	}
	for _, b := range balloons {
		a.tr.Balloon("SquadVoice", b)
	}
}

// newRequests are the balloon texts for the people who did not wait at the last
// call, in any of the owner's rooms, and remembers in seen who waits now. A text
// names the room, never the safety code.
func newRequests(seen map[engine.RequestRef]bool, requests []engine.JoinRequest) []string {
	now := map[engine.RequestRef]bool{}
	var out []string
	for _, r := range requests {
		now[r.Ref] = true
		if seen[r.Ref] {
			continue
		}
		seen[r.Ref] = true
		text := r.Name + " wants to join"
		if r.RoomName != "" {
			text += " " + r.RoomName
		}
		out = append(out, text)
	}
	for ref := range seen {
		if !now[ref] {
			delete(seen, ref) // a relay that restarted counts from the start again
		}
	}
	return out
}

// logCrashes sends fatal Go runtime errors (all goroutines) to crash.log. The
// log holds stack traces only; the program never puts secrets in them.
func logCrashes(dir string) {
	f, err := os.OpenFile(filepath.Join(dir, "crash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "--- %s start\n", time.Now().Format(time.RFC3339))
	_ = debug.SetCrashOutput(f, debug.CrashOptions{})
}

// recoverToLog records a recovered panic, then exits.
func recoverToLog(dir string) {
	if r := recover(); r != nil {
		f, err := os.OpenFile(filepath.Join(dir, "crash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			fmt.Fprintf(f, "--- %s panic: %v\n%s\n", time.Now().Format(time.RFC3339), r, debug.Stack())
			f.Close()
		}
		os.Exit(2)
	}
}

func fatal(err error) {
	msgBox(windowTitle, "SquadVoice could not start: "+err.Error())
	os.Exit(1)
}
