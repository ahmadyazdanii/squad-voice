package relaywire

import "encoding/binary"

// Messages of a manage session (docs/14, 14.5): the owner's session with a relay
// that creates, deletes and lists rooms and is no member of any. They travel on
// that kind of session only, and it carries nothing else.
//
// Requests are sent over UDP until they are answered. Each may be done again:
// creating a room that exists answers with its key, deleting a deleted one
// answers OK, and listing changes nothing. The request ID, which every answer
// repeats, only ties an answer to its request; the relay keeps none.
const (
	MsgCreateRoom byte = 0x30
	MsgDeleteRoom byte = 0x31
	MsgListRooms  byte = 0x32

	MsgRoomCreated byte = 0x33
	MsgRoomAck     byte = 0x34
	MsgRoomList    byte = 0x35
)

// IsManageRequest reports whether t is a type an owner sends on a manage session.
func IsManageRequest(t byte) bool { return t >= MsgCreateRoom && t <= MsgListRooms }

// Codes of a RoomAck.
const (
	RoomOK       byte = 0 // a delete that is done
	RoomNotFound byte = 1 // no such room, and none of that ID was deleted
	RoomBadID    byte = 2 // zero, the first room's, or a deleted room's ID
	RoomTooMany  byte = 3 // the relay holds no more rooms
	RoomCapacity byte = 4 // a room holds 2 to 16 people
	RoomFirst    byte = 5 // the first room cannot be deleted
	RoomStorage  byte = 6 // the relay could not save it
	lastRoomCode      = RoomStorage
)

// Limits of the room list.
const (
	// MaxRooms is the most rooms a relay holds (relay.MaxRoomsLimit).
	MaxRooms = 32
	// MaxRoomPage is the most rooms in one RoomList: what fits a datagram.
	MaxRoomPage = 22
	// maxRoomPeople bounds the member and waiting counts of an entry.
	maxRoomPeople = 16
)

// Lengths of the fixed-size messages.
const (
	CreateRoomLen  = 1 + 4 + 8 + 1
	DeleteRoomLen  = 1 + 4 + 8
	ListRoomsLen   = 1 + 4 + 1
	RoomCreatedLen = 1 + 4 + 32
	RoomAckLen     = 1 + 4 + 1
	roomListFixed  = 1 + 4 + 4 + 1 + 1 + 1
	roomEntryLen   = 8 + 32 + 1 + 1 + 1 + 4 + 4
)

// requestID reads the request ID of a message of type t and length n. It is never
// zero.
func requestID(b []byte, t byte, n int) (uint32, bool) {
	if len(b) != n || b[0] != t {
		return 0, false
	}
	req := binary.BigEndian.Uint32(b[1:])
	return req, req != 0
}

func appendHead(dst []byte, t byte, req uint32) []byte {
	return binary.BigEndian.AppendUint32(append(dst, t), req)
}

// CreateRoom asks for a room with this ID. Capacity 0 means the largest; the
// relay, not the parser, judges ID and capacity, so that it can say what is wrong.
//
//	type(1)=0x30 | request(4) | room(8) | capacity(1)
type CreateRoom struct {
	Request  uint32
	Room     [8]byte
	Capacity uint8
}

// AppendCreateRoom appends the message.
func AppendCreateRoom(dst []byte, m CreateRoom) []byte {
	dst = appendHead(dst, MsgCreateRoom, m.Request)
	dst = append(dst, m.Room[:]...)
	return append(dst, m.Capacity)
}

// ParseCreateRoom parses a CreateRoom.
func ParseCreateRoom(b []byte) (CreateRoom, error) {
	req, ok := requestID(b, MsgCreateRoom, CreateRoomLen)
	if !ok {
		return CreateRoom{}, ErrMalformed
	}
	m := CreateRoom{Request: req, Capacity: b[13]}
	copy(m.Room[:], b[5:13])
	return m, nil
}

// DeleteRoom asks to remove a room for good: type(1)=0x31 | request(4) | room(8).
type DeleteRoom struct {
	Request uint32
	Room    [8]byte
}

// AppendDeleteRoom appends the message.
func AppendDeleteRoom(dst []byte, m DeleteRoom) []byte {
	return append(appendHead(dst, MsgDeleteRoom, m.Request), m.Room[:]...)
}

// ParseDeleteRoom parses a DeleteRoom.
func ParseDeleteRoom(b []byte) (DeleteRoom, error) {
	req, ok := requestID(b, MsgDeleteRoom, DeleteRoomLen)
	if !ok {
		return DeleteRoom{}, ErrMalformed
	}
	m := DeleteRoom{Request: req}
	copy(m.Room[:], b[5:])
	return m, nil
}

// ListRooms asks for one page of the room list, which starts at room Offset (0 or
// MaxRoomPage): type(1)=0x32 | request(4) | offset(1).
type ListRooms struct {
	Request uint32
	Offset  uint8
}

func validOffset(o uint8) bool { return o < MaxRooms && o%MaxRoomPage == 0 }

// AppendListRooms appends the message.
func AppendListRooms(dst []byte, m ListRooms) []byte {
	return append(appendHead(dst, MsgListRooms, m.Request), m.Offset)
}

// ParseListRooms parses a ListRooms.
func ParseListRooms(b []byte) (ListRooms, error) {
	req, ok := requestID(b, MsgListRooms, ListRoomsLen)
	if !ok || !validOffset(b[5]) {
		return ListRooms{}, ErrMalformed
	}
	return ListRooms{Request: req, Offset: b[5]}, nil
}

// RoomCreated answers a CreateRoom that succeeded with the room's public key:
// type(1)=0x33 | request(4) | key(32).
type RoomCreated struct {
	Request uint32
	Key     [32]byte
}

// AppendRoomCreated appends the message.
func AppendRoomCreated(dst []byte, m RoomCreated) []byte {
	return append(appendHead(dst, MsgRoomCreated, m.Request), m.Key[:]...)
}

// ParseRoomCreated parses a RoomCreated. The key may not be zero.
func ParseRoomCreated(b []byte) (RoomCreated, error) {
	req, ok := requestID(b, MsgRoomCreated, RoomCreatedLen)
	if !ok {
		return RoomCreated{}, ErrMalformed
	}
	m := RoomCreated{Request: req}
	copy(m.Key[:], b[5:])
	if m.Key == ([32]byte{}) {
		return RoomCreated{}, ErrMalformed
	}
	return m, nil
}

// RoomAck answers a DeleteRoom, and any request that failed:
// type(1)=0x34 | request(4) | code(1).
type RoomAck struct {
	Request uint32
	Code    byte
}

// AppendRoomAck appends the message.
func AppendRoomAck(dst []byte, m RoomAck) []byte {
	return append(appendHead(dst, MsgRoomAck, m.Request), m.Code)
}

// ParseRoomAck parses a RoomAck.
func ParseRoomAck(b []byte) (RoomAck, error) {
	req, ok := requestID(b, MsgRoomAck, RoomAckLen)
	if !ok || b[5] > lastRoomCode {
		return RoomAck{}, ErrMalformed
	}
	return RoomAck{Request: req, Code: b[5]}, nil
}

// RoomEntry is one room in a RoomList. It holds no name: the relay has none.
type RoomEntry struct {
	ID              [8]byte
	Key             [32]byte
	First           bool
	Members         uint8
	Waiting         uint8
	RegistryVersion uint32
	RulesVersion    uint32
}

// RoomList is one page of the room list. Generation changes whenever a room is
// created or deleted: pages belong to one list only if they have the same
// Generation and Total. The first room is the first entry of the first page.
//
//	type(1)=0x35 | request(4) | generation(4) | total(1) | offset(1) | count(1) |
//	count x { id(8) | key(32) | flags(1: 1 first) | members(1) | waiting(1) |
//	          registry version(4) | rules version(4) }
type RoomList struct {
	Request    uint32
	Generation uint32
	Total      uint8 // 1 to MaxRooms
	Offset     uint8 // 0 or MaxRoomPage
	Rooms      []RoomEntry
}

// pageLen is how many entries the page at offset of a list of total rooms has.
func pageLen(total, offset int) int { return max(min(total-offset, MaxRoomPage), 0) }

// AppendRoomList appends the message. Rooms must be the page that Total and
// Offset describe.
func AppendRoomList(dst []byte, m RoomList) []byte {
	dst = appendHead(dst, MsgRoomList, m.Request)
	dst = binary.BigEndian.AppendUint32(dst, m.Generation)
	dst = append(dst, m.Total, m.Offset, byte(len(m.Rooms)))
	for _, e := range m.Rooms {
		dst = append(dst, e.ID[:]...)
		dst = append(dst, e.Key[:]...)
		first := byte(0)
		if e.First {
			first = 1
		}
		dst = append(dst, first, e.Members, e.Waiting)
		dst = binary.BigEndian.AppendUint32(dst, e.RegistryVersion)
		dst = binary.BigEndian.AppendUint32(dst, e.RulesVersion)
	}
	return dst
}

// ParseRoomList parses a RoomList.
func ParseRoomList(b []byte) (RoomList, error) {
	var m RoomList
	if len(b) < roomListFixed || b[0] != MsgRoomList {
		return m, ErrMalformed
	}
	m.Request = binary.BigEndian.Uint32(b[1:])
	m.Generation = binary.BigEndian.Uint32(b[5:])
	m.Total, m.Offset = b[9], b[10]
	n := int(b[11])
	if m.Request == 0 || m.Total < 1 || m.Total > MaxRooms || !validOffset(m.Offset) ||
		n != pageLen(int(m.Total), int(m.Offset)) || len(b) != roomListFixed+n*roomEntryLen {
		return RoomList{}, ErrMalformed
	}
	m.Rooms = make([]RoomEntry, n)
	p := b[roomListFixed:]
	for i := range m.Rooms {
		e := &m.Rooms[i]
		copy(e.ID[:], p)
		copy(e.Key[:], p[8:40])
		first := int(m.Offset)+i == 0
		e.First, e.Members, e.Waiting = p[40] == 1, p[41], p[42]
		e.RegistryVersion = binary.BigEndian.Uint32(p[43:])
		e.RulesVersion = binary.BigEndian.Uint32(p[47:])
		if p[40] > 1 || e.First != first || e.Members > maxRoomPeople || e.Waiting > maxRoomPeople ||
			e.ID == ([8]byte{}) || e.Key == ([32]byte{}) {
			return RoomList{}, ErrMalformed
		}
		p = p[roomEntryLen:]
	}
	return m, nil
}
