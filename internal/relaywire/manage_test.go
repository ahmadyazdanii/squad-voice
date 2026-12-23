package relaywire

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
)

func id8(b byte) (id [8]byte) {
	for i := range id {
		id[i] = b
	}
	return id
}

func key32(b byte) (k [32]byte) {
	for i := range k {
		k[i] = b
	}
	return k
}

// The formats of docs/02 2.13.5, byte for byte.
func TestManageFormats(t *testing.T) {
	list := RoomList{Request: 1, Generation: 2, Total: 2, Rooms: []RoomEntry{
		{ID: id8(0x11), Key: key32(0x22), First: true, Members: 3, Waiting: 1, RegistryVersion: 4, RulesVersion: 5},
		{ID: id8(0x33), Key: key32(0x44)},
	}}
	r := func(b string, n int) string { return strings.Repeat(b, n) }
	for name, c := range map[string]struct {
		got  []byte
		want string
	}{
		"create":  {AppendCreateRoom(nil, CreateRoom{Request: 0x01020304, Room: id8(0xaa), Capacity: 16}), "30" + "01020304" + r("aa", 8) + "10"},
		"delete":  {AppendDeleteRoom(nil, DeleteRoom{Request: 2, Room: id8(0xbb)}), "31" + "00000002" + r("bb", 8)},
		"list":    {AppendListRooms(nil, ListRooms{Request: 3, Offset: 22}), "32" + "00000003" + "16"},
		"created": {AppendRoomCreated(nil, RoomCreated{Request: 4, Key: key32(0xcc)}), "33" + "00000004" + r("cc", 32)},
		"ack":     {AppendRoomAck(nil, RoomAck{Request: 5, Code: RoomStorage}), "34" + "00000005" + "06"},
		"rooms": {AppendRoomList(nil, list), "35" + "00000001" + "00000002" + "02" + "00" + "02" +
			r("11", 8) + r("22", 32) + "01" + "03" + "01" + "00000004" + "00000005" +
			r("33", 8) + r("44", 32) + "00" + "00" + "00" + "00000000" + "00000000"},
	} {
		if h := hex.EncodeToString(c.got); h != c.want {
			t.Errorf("%s:\n got %s\nwant %s", name, h, c.want)
		}
	}
	if got, err := ParseRoomList(AppendRoomList(nil, list)); err != nil || !reflect.DeepEqual(got, list) {
		t.Fatalf("round trip: %v", err)
	}
}

// The largest page fits a datagram and MaxRooms take two.
func TestManageListFits(t *testing.T) {
	full := RoomList{Request: 1, Total: MaxRooms, Rooms: make([]RoomEntry, MaxRoomPage)}
	for i := range full.Rooms {
		full.Rooms[i] = RoomEntry{ID: id8(1), Key: key32(1), First: i == 0}
	}
	b := AppendRoomList(nil, full)
	const maxPlaintext = 1175 // proto.MaxPlaintext
	if len(b) > maxPlaintext || len(b)+roomEntryLen <= maxPlaintext || MaxRooms > 2*MaxRoomPage {
		t.Fatalf("%d bytes for %d rooms", len(b), MaxRoomPage)
	}
	if _, err := ParseRoomList(b); err != nil {
		t.Fatal(err)
	}
}

func TestManageParsersAreStrict(t *testing.T) {
	entry := RoomEntry{ID: id8(1), Key: key32(1), First: true}
	good := AppendRoomList(nil, RoomList{Request: 1, Total: 1, Rooms: []RoomEntry{entry}})
	set := func(at int, v byte) []byte {
		b := bytes.Clone(good)
		b[at] = v
		return b
	}
	for name, b := range map[string][]byte{
		"no rooms":        set(9, 0),
		"33 rooms":        set(9, 33),
		"a short page":    set(9, 2),
		"an odd offset":   set(10, 1),
		"a second page":   set(10, 22),
		"a wrong count":   set(11, 2),
		"unknown flags":   set(12+40, 3),
		"no first room":   set(12+40, 0),
		"17 members":      set(12+41, 17),
		"17 waiting":      set(12+42, 17),
		"request 0":       set(4, 0),
		"one byte more":   append(bytes.Clone(good), 0),
		"one byte less":   good[:len(good)-1],
		"header only":     good[:12],
		"shorter still":   good[:5],
		"nothing":         nil,
		"a second entry":  AppendRoomList(nil, RoomList{Request: 1, Total: 2, Rooms: []RoomEntry{entry, entry}}),
		"a zero room key": AppendRoomList(nil, RoomList{Request: 1, Total: 1, Rooms: []RoomEntry{{ID: id8(1), First: true}}}),
	} {
		if _, err := ParseRoomList(b); err == nil {
			t.Errorf("list with %s parsed", name)
		}
	}
	if _, err := ParseCreateRoom(AppendCreateRoom(nil, CreateRoom{})); err == nil {
		t.Error("request 0 parsed")
	}
	if _, err := ParseListRooms(AppendListRooms(nil, ListRooms{Request: 1, Offset: 44})); err == nil {
		t.Error("offset 44 parsed")
	}
	if _, err := ParseRoomAck(AppendRoomAck(nil, RoomAck{Request: 1, Code: RoomStorage + 1})); err == nil {
		t.Error("an unknown code parsed")
	}
	if _, err := ParseRoomCreated(AppendRoomCreated(nil, RoomCreated{Request: 1})); err == nil {
		t.Error("a zero key parsed")
	}
}

// Every parser accepts only what it would write itself, and never panics.
func FuzzManageMessages(f *testing.F) {
	for _, s := range [][]byte{
		AppendCreateRoom(nil, CreateRoom{Request: 1, Room: id8(1), Capacity: 2}),
		AppendDeleteRoom(nil, DeleteRoom{Request: 1, Room: id8(1)}),
		AppendListRooms(nil, ListRooms{Request: 1}),
		AppendRoomCreated(nil, RoomCreated{Request: 1, Key: key32(1)}),
		AppendRoomAck(nil, RoomAck{Request: 1}),
		AppendRoomList(nil, RoomList{Request: 1, Total: 1, Rooms: []RoomEntry{{ID: id8(1), Key: key32(1), First: true}}}),
		AppendRoomList(nil, RoomList{Request: 1, Total: 30, Offset: 22}),
		nil, {0x30}, {0x35, 0, 0, 0, 1, 0, 0, 0, 0, 255, 0, 255},
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := ParseCreateRoom(b); err == nil && !bytes.Equal(AppendCreateRoom(nil, m), b) {
			t.Fatal("create not canonical")
		}
		if m, err := ParseDeleteRoom(b); err == nil && !bytes.Equal(AppendDeleteRoom(nil, m), b) {
			t.Fatal("delete not canonical")
		}
		if m, err := ParseListRooms(b); err == nil && !bytes.Equal(AppendListRooms(nil, m), b) {
			t.Fatal("list not canonical")
		}
		if m, err := ParseRoomCreated(b); err == nil && !bytes.Equal(AppendRoomCreated(nil, m), b) {
			t.Fatal("created not canonical")
		}
		if m, err := ParseRoomAck(b); err == nil && !bytes.Equal(AppendRoomAck(nil, m), b) {
			t.Fatal("ack not canonical")
		}
		if m, err := ParseRoomList(b); err == nil && !bytes.Equal(AppendRoomList(nil, m), b) {
			t.Fatal("rooms not canonical")
		}
	})
}
