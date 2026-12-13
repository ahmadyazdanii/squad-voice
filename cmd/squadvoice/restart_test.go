package main

import (
	"bytes"
	"reflect"
	"testing"

	"squadvoice/internal/update"
)

func TestSelfTestPrintsVersionOnly(t *testing.T) {
	var b bytes.Buffer
	if runSelfTest(&b, "1.4.0") != 0 || b.String() != update.SelfTestLine("1.4.0") {
		t.Fatalf("%q", b.String())
	}
}

func TestStripFlagsAndRestartArgs(t *testing.T) {
	in := []string{"--data", "x", "-port=7799", "--updated-from", "1.0.0", "--resume=abc", "--update-selftest", "-resumed", "y"}
	if got := stripFlags(in, "updated-from", "resume", "update-selftest"); !reflect.DeepEqual(got, []string{"--data", "x", "-port=7799", "-resumed", "y"}) {
		t.Fatalf("%q", got)
	}
	got := restartArgs([]string{"--port", "7788", "--resume", "old"}, "1.3.0", "tok")
	want := []string{"--port", "7788", "--updated-from", "1.3.0", "--resume", "tok"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	if got := restartArgs(nil, "1.3.0", ""); !reflect.DeepEqual(got, []string{"--updated-from", "1.3.0"}) {
		t.Fatalf("%q", got)
	}
}
