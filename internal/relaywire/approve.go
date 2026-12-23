package relaywire

import "encoding/binary"

// Messages of a manage session that lets the owner approve people who wait in a
// room the owner is not in (docs/14, 14.5). They are answered on the manage
// session of every room. Beside them, such a session carries MsgDecide,
// MsgPushDoc and their Acks, and the pairwise messages (proto.MsgPairC2S,
// proto.MsgPairS2C) to and from waiting people.
const (
	MsgListWaiting byte = 0x36 // owner to relay: send the waiting list
	MsgWaitingList byte = 0x37 // relay to owner: the answer, or a notice of a change
	MsgManageClose byte = 0x38 // owner to relay: this manage session ends now
)

// WaitingOwnerHere is the WaitingList flag that says the owner is in the room
// with an ordinary session: the manage session cannot reach waiting people then.
const WaitingOwnerHere byte = 1

// Lengths.
const (
	ListWaitingLen   = 1 + 4
	waitingListFixed = 1 + 4 + 4 + 1 + 1
)

// AppendListWaiting appends a request for the waiting list:
// type(1)=0x36 | request(4). The request number may not be 0.
func AppendListWaiting(dst []byte, request uint32) []byte {
	return appendHead(dst, MsgListWaiting, request)
}

// ParseListWaiting parses a ListWaiting.
func ParseListWaiting(b []byte) (request uint32, err error) {
	req, ok := requestID(b, MsgListWaiting, ListWaitingLen)
	if !ok {
		return 0, ErrMalformed
	}
	return req, nil
}

// WaitingList is who waits in the room. Request is the number of the ListWaiting
// it answers, or 0 for a notice the relay sends by itself when the list changed.
// Revision goes up with every change of the list, so that a late datagram is not
// taken for news; it starts again when the relay does.
//
//	type(1)=0x37 | request(4) | revision(4) | flags(1) | count(1) |
//	count x { id(4) | uid(1) | key(32) | age seconds(2) }
type WaitingList struct {
	Request  uint32
	Revision uint32
	Flags    byte
	Waiting  []WaitingEntry
}

// AppendWaitingList appends the message (at most MaxWaitingList entries).
func AppendWaitingList(dst []byte, m WaitingList) []byte {
	if len(m.Waiting) > MaxWaitingList {
		m.Waiting = m.Waiting[:MaxWaitingList]
	}
	dst = appendHead(dst, MsgWaitingList, m.Request)
	dst = binary.BigEndian.AppendUint32(dst, m.Revision)
	dst = append(dst, m.Flags, byte(len(m.Waiting)))
	for _, e := range m.Waiting {
		dst = binary.BigEndian.AppendUint32(dst, e.ID)
		dst = append(dst, e.UID)
		dst = append(dst, e.Key[:]...)
		dst = binary.BigEndian.AppendUint16(dst, e.AgeSec)
	}
	return dst
}

// ParseWaitingList parses a WaitingList.
func ParseWaitingList(b []byte) (WaitingList, error) {
	var m WaitingList
	if len(b) < waitingListFixed || b[0] != MsgWaitingList {
		return m, ErrMalformed
	}
	m.Request = binary.BigEndian.Uint32(b[1:])
	m.Revision = binary.BigEndian.Uint32(b[5:])
	m.Flags = b[9]
	n := int(b[10])
	if m.Flags > WaitingOwnerHere || n > MaxWaitingList || len(b) != waitingListFixed+n*waitingEntryLen {
		return WaitingList{}, ErrMalformed
	}
	m.Waiting = make([]WaitingEntry, n)
	p := b[waitingListFixed:]
	for i := range m.Waiting {
		e := &m.Waiting[i]
		e.ID = binary.BigEndian.Uint32(p)
		e.UID = p[4]
		copy(e.Key[:], p[5:37])
		e.AgeSec = binary.BigEndian.Uint16(p[37:])
		p = p[waitingEntryLen:]
	}
	return m, nil
}
