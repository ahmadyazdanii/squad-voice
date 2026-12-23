package relaywire

import (
	"bytes"
	"slices"
	"testing"
)

func TestWaitingListFormats(t *testing.T) {
	req := AppendListWaiting(nil, 0x01020304)
	if want := []byte{0x36, 1, 2, 3, 4}; !bytes.Equal(req, want) {
		t.Fatalf("request: %x", req)
	}
	if n, err := ParseListWaiting(req); err != nil || n != 0x01020304 {
		t.Fatalf("request: %v %v", n, err)
	}
	m := WaitingList{Request: 7, Revision: 9, Flags: WaitingOwnerHere,
		Waiting: []WaitingEntry{{ID: 5, UID: 3, Key: key32(8), AgeSec: 0x0102}}}
	b := AppendWaitingList(nil, m)
	key := key32(8)
	want := slices.Concat([]byte{0x37, 0, 0, 0, 7, 0, 0, 0, 9, 1, 1, 0, 0, 0, 5, 3}, key[:], []byte{1, 2})
	if !bytes.Equal(b, want) {
		t.Fatalf("list: %x", b)
	}
	got, err := ParseWaitingList(b)
	if err != nil || got.Request != 7 || got.Revision != 9 || got.Flags != 1 || !slices.Equal(got.Waiting, m.Waiting) {
		t.Fatalf("list: %+v %v", got, err)
	}
	// A notice of an empty list.
	if got, err := ParseWaitingList(AppendWaitingList(nil, WaitingList{Revision: 2})); err != nil || len(got.Waiting) != 0 || got.Request != 0 {
		t.Fatalf("notice: %+v %v", got, err)
	}
	// The largest list fits a datagram of the protocol.
	full := AppendWaitingList(nil, WaitingList{Waiting: make([]WaitingEntry, MaxWaitingList+1)})
	if len(full) != 11+MaxWaitingList*39 || len(full) > 1200 {
		t.Fatalf("%d bytes", len(full))
	}
}

func TestWaitingListParsersAreStrict(t *testing.T) {
	good := AppendWaitingList(nil, WaitingList{Waiting: []WaitingEntry{{ID: 1, UID: 1, Key: key32(1)}}})
	set := func(at int, v byte) []byte {
		b := bytes.Clone(good)
		b[at] = v
		return b
	}
	for name, b := range map[string][]byte{
		"unknown flags": set(9, 2),
		"17 entries":    set(10, 17),
		"a wrong count": set(10, 2),
		"another type":  set(0, MsgRoomList),
		"one byte more": append(bytes.Clone(good), 0),
		"one byte less": good[:len(good)-1],
		"header only":   good[:10],
		"nothing":       nil,
	} {
		if _, err := ParseWaitingList(b); err == nil {
			t.Errorf("list with %s parsed", name)
		}
	}
	for name, b := range map[string][]byte{
		"request 0": AppendListWaiting(nil, 0), "a byte more": append(AppendListWaiting(nil, 1), 0),
		"a byte less": AppendListWaiting(nil, 1)[:4], "nothing": nil,
	} {
		if _, err := ParseListWaiting(b); err == nil {
			t.Errorf("request with %s parsed", name)
		}
	}
}

// Every parser accepts only what it would write itself, and never panics.
func FuzzApproveMessages(f *testing.F) {
	for _, s := range [][]byte{
		AppendListWaiting(nil, 1),
		AppendWaitingList(nil, WaitingList{Request: 1, Revision: 1}),
		AppendWaitingList(nil, WaitingList{Flags: WaitingOwnerHere, Waiting: []WaitingEntry{{ID: 1, UID: 255, Key: key32(1)}}}),
		nil, {0x36}, {0x37, 0, 0, 0, 0, 0, 0, 0, 0, 1, 16}, {0x38},
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if n, err := ParseListWaiting(b); err == nil && !bytes.Equal(AppendListWaiting(nil, n), b) {
			t.Fatal("list request not canonical")
		}
		if m, err := ParseWaitingList(b); err == nil && !bytes.Equal(AppendWaitingList(nil, m), b) {
			t.Fatal("waiting list not canonical")
		}
	})
}
