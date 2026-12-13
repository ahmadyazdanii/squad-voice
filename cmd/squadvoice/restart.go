package main

import (
	"fmt"
	"io"
	"os/exec"
	"strings"

	"squadvoice/internal/update"
)

// runSelfTest is the hidden --update-selftest mode: print the version and
// exit 0. It runs before anything else (no window, no socket, no file) so the
// updater can check a downloaded program safely.
func runSelfTest(w io.Writer, version string) int {
	fmt.Fprint(w, update.SelfTestLine(version))
	return 0
}

// stripFlags removes the named flags (and their values, in either the
// "-name value" or "-name=value" form, with one or two dashes) from args.
func stripFlags(args []string, names ...string) []string {
	drop := func(a string) (hit, hasValue bool) {
		t := strings.TrimLeft(a, "-")
		if len(a)-len(t) == 0 || len(a)-len(t) > 2 {
			return false, false
		}
		for _, n := range names {
			if t == n {
				return true, n == "update-selftest" // a switch: no value follows
			}
			if strings.HasPrefix(t, n+"=") {
				return true, true
			}
		}
		return false, false
	}
	var out []string
	for i := 0; i < len(args); i++ {
		if hit, inline := drop(args[i]); hit {
			if !inline && i+1 < len(args) {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// restartArgs are the arguments of the new process: the old ones (so --data
// and --port carry over), without any update flags, plus the update flags.
func restartArgs(old []string, oldVersion, resumeToken string) []string {
	args := stripFlags(old, "updated-from", "resume", "update-selftest")
	args = append(args, "--updated-from", oldVersion)
	if resumeToken != "" {
		args = append(args, "--resume", resumeToken)
	}
	return args
}

// openReleasePage opens the project's release page in the browser. Only
// addresses under the release page are accepted.
func openReleasePage(url string) {
	if url != update.ReleasesURL && !strings.HasPrefix(url, update.ReleasesURL+"/") {
		return
	}
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}
