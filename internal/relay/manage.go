package relay

import (
	"errors"
	"os"

	"squadvoice/internal/relaywire"
	"squadvoice/internal/server"
)

// The requests of the owner's manage session (docs/14, 14.5). The first room's
// forwarder has checked who sends them and hands them over on a goroutine that
// holds no lock of a room, one at a time.

// Manage implements server.RoomManager.
func (rs *roomSet) Manage(owner [32]byte, req []byte) []byte {
	switch req[0] {
	case relaywire.MsgCreateRoom:
		m, err := relaywire.ParseCreateRoom(req)
		if err != nil {
			return nil
		}
		key, err := rs.create(&owner, m.Room, int(m.Capacity))
		if err != nil {
			return rs.refusal(m.Request, err)
		}
		return relaywire.AppendRoomCreated(nil, relaywire.RoomCreated{Request: m.Request, Key: key})
	case relaywire.MsgDeleteRoom:
		m, err := relaywire.ParseDeleteRoom(req)
		if err != nil {
			return nil
		}
		err = rs.delete(&owner, m.Room)
		switch {
		case errors.Is(err, errDeleted):
			err = nil
		case err != nil && rs.isRetired(m.Room) && !rs.has(m.Room):
			// The room is gone and only erasing its files failed, which the next
			// start does. A repeated request would be answered OK anyway.
			rs.log.Error("a deleted room's files are not erased yet", "err", cause(err))
			err = nil
		}
		if err != nil {
			return rs.refusal(m.Request, err)
		}
		return relaywire.AppendRoomAck(nil, relaywire.RoomAck{Request: m.Request, Code: relaywire.RoomOK})
	case relaywire.MsgListRooms:
		m, err := relaywire.ParseListRooms(req)
		if err != nil {
			return nil
		}
		return rs.page(&owner, m)
	}
	return nil
}

func (rs *roomSet) page(owner *[32]byte, m relaywire.ListRooms) []byte {
	list, generation := rs.info(owner)
	if len(list) == 0 {
		return nil
	}
	out := relaywire.RoomList{Request: m.Request, Generation: generation, Total: uint8(len(list)), Offset: m.Offset}
	from := min(int(m.Offset), len(list))
	for _, r := range list[from:min(from+relaywire.MaxRoomPage, len(list))] {
		out.Rooms = append(out.Rooms, relaywire.RoomEntry{ID: r.ID, Key: r.Key, First: r.First,
			Members: uint8(min(r.Members, server.MaxUsers)), Waiting: uint8(min(r.Waiting, server.MaxWaiting)),
			RegistryVersion: r.RegistryVersion, RulesVersion: r.RulesVersion})
	}
	return relaywire.AppendRoomList(nil, out)
}

// refusal is the answer to a request that failed; nil when the one who asked is
// no owner any more, or the relay is stopping.
func (rs *roomSet) refusal(request uint32, err error) []byte {
	var code byte
	switch {
	case errors.Is(err, ErrNoOwner), errors.Is(err, errRelayStopping):
		return nil
	case errors.Is(err, ErrNoRoom):
		code = relaywire.RoomNotFound
	case errors.Is(err, ErrRoomID):
		code = relaywire.RoomBadID
	case errors.Is(err, ErrTooManyRooms):
		code = relaywire.RoomTooMany
	case errors.Is(err, ErrRoomCapacity):
		code = relaywire.RoomCapacity
	case errors.Is(err, ErrFirstRoom):
		code = relaywire.RoomFirst
	default:
		code = relaywire.RoomStorage
		rs.log.Error("a room request failed", "err", cause(err))
	}
	return relaywire.AppendRoomAck(nil, relaywire.RoomAck{Request: request, Code: code})
}

// cause is err without the paths in it: a room's directory is named in no log.
func cause(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Op + ": " + pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Op + ": " + le.Err.Error()
	}
	return "the change could not be saved"
}

func (rs *roomSet) isRetired(id [8]byte) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, r := range rs.retired {
		if r == id {
			return true
		}
	}
	return false
}

func (rs *roomSet) has(id [8]byte) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	for _, r := range rs.list {
		if r.id == id {
			return true
		}
	}
	return false
}
