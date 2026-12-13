package main

import (
	"context"
	"errors"
	"os"
	"sync/atomic"
	"time"

	"squadvoice/internal/engine"
	"squadvoice/internal/resume"
	"squadvoice/internal/ui"
	"squadvoice/internal/update"
)

// startUpdater creates the updater and starts its schedule. Instances started
// with -data (for tests) never update: they share the program file with the
// normal instance.
func (a *application) startUpdater(testInstance bool) {
	exe, err := update.ExePath()
	opt := update.Options{
		Version: version, ExePath: exe, Auto: a.cfg.Get().AutoUpdate,
		InRoom: a.inRoom.Load, OnChange: a.eng.Poke,
	}
	switch {
	case err != nil:
		opt.Disabled = "The program's own location could not be found, so updates are turned off."
	case testInstance:
		opt.Disabled = "This is a test instance (started with -data), so updates are turned off."
	}
	a.exePath = exe
	a.updater = update.New(opt)
	if err != nil || testInstance {
		return
	}
	update.CleanStale(exe)
	update.ScheduleOldCleanup(exe)
	go func() {
		defer recoverToLog(a.dir)
		a.updater.Run(context.Background())
	}()
}

func (a *application) updateReady() bool {
	if a.updater == nil {
		return false
	}
	_, ok := a.updater.Ready()
	return ok
}

// updControl is the updater as the window uses it.
func (a *application) updControl() ui.UpdateControl { return updateGlue{a} }

type updateGlue struct{ a *application }

func (g updateGlue) Status() update.Status { return g.a.updater.Status() }
func (g updateGlue) CheckNow() {
	if err := g.a.updater.Check(context.Background()); err != nil && !errors.Is(err, update.ErrBusy) {
		g.a.eng.Poke()
	}
}
func (g updateGlue) SetAuto(on bool) { g.a.updater.SetAuto(on) }
func (g updateGlue) InstallNow()     { g.a.installNow() }
func (g updateGlue) InstallAfterLeave() {
	g.a.afterLeave.Store(true)
	g.a.eng.Poke()
}
func (g updateGlue) AfterLeave() bool    { return g.a.afterLeave.Load() }
func (g updateGlue) OpenPage(url string) { openReleasePage(url) }

// installNow installs the verified update and restarts into it. It runs only
// when the user asked (button, tray item, or "After I leave"). In a room the
// call is carried over: a guest rejoins, a host brings the room back.
func (a *application) installNow() {
	if !a.installMu.TryLock() {
		return
	}
	defer a.installMu.Unlock()
	ready, ok := a.updater.Ready()
	if !ok {
		return
	}
	fail := func(msg string) {
		a.afterLeave.Store(false)
		a.updater.SetInstallError(msg)
	}
	a.updater.SetInstallError("")
	exe := a.exePath
	sw, err := update.Prepare(exe, ready.Path, ready.Manifest)
	if err != nil {
		fail("Could not install the update: " + err.Error())
		return
	}
	token, kind := "", engine.RestartNone
	if a.inRoom.Load() {
		if token, err = resume.NewToken(); err == nil {
			kind, err = a.eng.PrepareRestart(token)
		}
		if err != nil {
			_ = sw.Rollback()
			fail("Could not save the room for the restart, so nothing was changed: " + err.Error())
			return
		}
	}
	if kind == engine.RestartNone {
		token = ""
	}
	cmd, err := update.Launch(exe, restartArgs(os.Args[1:], version, token))
	if err == nil {
		err = update.StillRunningAfter(cmd, 1500*time.Millisecond)
	}
	if err != nil {
		a.eng.CancelRestart()
		if rerr := sw.Rollback(); rerr != nil {
			fail(rerr.Error())
		} else {
			fail("The new version did not start, so nothing was changed.")
		}
		return
	}
	// The new process is up and waits for this one to let go of the single
	// instance lock; hand the room over and leave.
	a.quitFlow(true, a.eng.CloseForUpdate)
}

// afterLeaveCheck runs on every change: when the user chose "After I leave"
// and has now left the room, the update is installed.
func (a *application) afterLeaveCheck(inRoom bool) {
	a.mu.Lock()
	left := a.wasInRoom && !inRoom
	a.wasInRoom = inRoom
	a.mu.Unlock()
	if !left || !a.afterLeave.Load() || !a.updateReady() {
		return
	}
	go func() {
		// A moment of grace: the user may join another room right away.
		time.Sleep(2 * time.Second)
		if a.inRoom.Load() || a.eng.Snapshot().Phase != engine.PhaseIdle || !a.afterLeave.Load() {
			return
		}
		a.installNow()
	}()
}

// swapOnQuit installs a ready update when the user chose "After I leave" and
// then quits: the files are swapped but the app is not started again, so the
// next start runs the new version.
func (a *application) swapOnQuit() {
	if !a.afterLeave.Load() || a.updater == nil {
		return
	}
	if ready, ok := a.updater.Ready(); ok {
		_, _ = update.Prepare(a.exePath, ready.Path, ready.Manifest)
	}
}

var _ atomic.Bool
