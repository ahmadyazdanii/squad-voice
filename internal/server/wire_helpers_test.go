package server

import (
	"encoding/binary"
	"sync/atomic"

	"squadvoice/internal/proto"
)

// The forwarder never opens a sealed blob: it relays the bytes it is given.
// Tests that drive it with raw clients therefore "seal" with a stand-in that has
// the real length (proto.SealedOverhead bytes in front of the plaintext) and
// recover the plaintext from what comes out the other side. (Real sealing and
// real keys are tested with real sessions, in internal/client.)

var fakeCtr atomic.Uint64

func fakeSeal(pt []byte) []byte {
	b := make([]byte, proto.SealedOverhead, proto.SealedOverhead+len(pt))
	binary.BigEndian.PutUint64(b, fakeCtr.Add(1))
	return append(b, pt...)
}

func fakeOpen(b []byte) []byte {
	if len(b) < proto.SealedOverhead {
		return nil
	}
	return b[proto.SealedOverhead:]
}

func appendVoiceC2S(seq uint16, flags byte, opus []byte) []byte {
	return proto.AppendVoiceC2S(nil, proto.Voice{Epoch: 1, Seq: seq, Flags: flags, Sealed: fakeSeal(opus)})
}

func parseVoiceS2C(p []byte) (uid uint8, seq uint16, flags byte, opus []byte, err error) {
	var v proto.Voice
	uid, v, err = proto.ParseVoiceS2C(p)
	return uid, v.Seq, v.Flags, fakeOpen(v.Sealed), err
}

func appendVideoC2S(h proto.VideoHeader, data []byte) []byte {
	w := proto.VideoWire{KeyEpoch: 1, Stream: h.Stream, Seq: h.Seq, Retransmit: h.Flags&proto.VideoRetransmit != 0,
		Sealed: fakeSeal(proto.AppendVideoInner(nil, h, data))}
	return proto.AppendVideoWireC2S(nil, w)
}

func parseVideoS2C(p []byte) (sharer uint8, h proto.VideoHeader, data []byte, err error) {
	var w proto.VideoWire
	sharer, w, err = proto.ParseVideoWireS2C(p)
	if err != nil {
		return 0, proto.VideoHeader{}, nil, err
	}
	h, data, err = proto.ParseVideoInner(w, fakeOpen(w.Sealed))
	return sharer, h, data, err
}

func appendShareAudioC2S(h proto.ShareAudioHeader, opus []byte) []byte {
	return proto.AppendShareAudioWireC2S(nil, proto.ShareAudioWire{KeyEpoch: 1, Stream: h.Stream, Sealed: fakeSeal(proto.AppendShareAudioInner(nil, h, opus))})
}

func parseShareAudioS2C(p []byte) (sharer uint8, h proto.ShareAudioHeader, opus []byte, err error) {
	var w proto.ShareAudioWire
	sharer, w, err = proto.ParseShareAudioWireS2C(p)
	if err != nil {
		return 0, proto.ShareAudioHeader{}, nil, err
	}
	h, opus, err = proto.ParseShareAudioInner(w, fakeOpen(w.Sealed))
	return sharer, h, opus, err
}

func appendMusicAudioC2S(h proto.MusicAudioHeader, opus []byte) []byte {
	return proto.AppendMusicAudioWireC2S(nil, proto.MusicAudioWire{KeyEpoch: 1, Epoch: h.Epoch, Seq: h.Seq, Sealed: fakeSeal(proto.AppendMusicAudioInner(nil, h, opus))})
}

func parseMusicAudioS2C(p []byte) (player uint8, h proto.MusicAudioHeader, opus []byte, err error) {
	var w proto.MusicAudioWire
	player, w, err = proto.ParseMusicAudioWireS2C(p)
	if err != nil {
		return 0, proto.MusicAudioHeader{}, nil, err
	}
	h, opus, err = proto.ParseMusicAudioInner(w, fakeOpen(w.Sealed))
	return player, h, opus, err
}

func appendMusicState(m proto.MusicState) []byte {
	return proto.AppendMusicStateWire(nil, proto.MusicStateWire{Flags: m.Flags, Epoch: m.Epoch, Quality: m.Quality, KeyEpoch: 1, Sealed: fakeSeal([]byte(m.App))})
}

func parseMusicInfo(p []byte) (proto.MusicInfo, error) {
	w, err := proto.ParseMusicInfoWire(p)
	if err != nil {
		return proto.MusicInfo{}, err
	}
	return proto.MusicInfo{Flags: w.Flags, Player: w.Player, Epoch: w.Epoch, Quality: w.Quality, App: string(fakeOpen(w.Sealed))}, nil
}

func metaWire(m proto.MusicMeta) proto.MusicMetaWire {
	return proto.MusicMetaWire{KeyEpoch: 1, Epoch: m.Epoch, Version: m.Version, Kind: m.Kind, ArtChunks: m.ArtChunks, ArtIdx: m.ArtIdx,
		Sealed: fakeSeal(proto.AppendMetaInner(nil, m))}
}

func appendMusicMeta(m proto.MusicMeta) []byte { return proto.AppendMusicMetaWireC2S(nil, metaWire(m)) }

func parseMusicMetaS2C(p []byte) (proto.MusicMeta, error) {
	_, w, err := proto.ParseMusicMetaWireS2C(p)
	if err != nil {
		return proto.MusicMeta{}, err
	}
	return proto.ParseMetaInner(w, fakeOpen(w.Sealed))
}

// appendMusicMetaKE is appendMusicMeta sealed under key epoch ke.
func appendMusicMetaKE(m proto.MusicMeta, ke uint32) []byte {
	w := metaWire(m)
	w.KeyEpoch = ke
	return proto.AppendMusicMetaWireC2S(nil, w)
}
