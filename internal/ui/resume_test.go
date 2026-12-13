package ui

import (
	"strings"
	"testing"

	"squadvoice/internal/engine"
)

// After an update restart the engine asks for short messages; the share and
// music ones are shown together, not one over the other.
func TestResumeHubShowsAndJoinsMessages(t *testing.T) {
	fb := &fakeBackend{}
	a := newShotApp(fb)
	fb.resumeEv = []engine.ResumeEvent{{Kind: engine.ResumeToast, Text: "Music resumed"}}
	a.resumeHub()
	if got := a.currentToast(); got != "Music resumed" {
		t.Fatalf("toast %q", got)
	}
	fb.resumeEv = []engine.ResumeEvent{{Kind: engine.ResumeToast, Text: "Screen share resumed"}}
	a.resumeHub()
	got := a.currentToast()
	if !strings.Contains(got, "Music resumed") || !strings.Contains(got, "Screen share resumed") {
		t.Fatalf("toast %q", got)
	}
	// Taken once: nothing is shown twice.
	a.resumeHub()
	if a.currentToast() != got {
		t.Fatal("toast changed without an event")
	}
}
