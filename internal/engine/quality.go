package engine

import (
	"squadvoice/internal/codec"
	"squadvoice/internal/proto"
	"squadvoice/internal/udpsock"
)

// VoiceWireBytes is what one voice packet of quality q costs on the network
// when sent to a server over IPv4, FEC off: the Opus packet, the seal overhead, the voice message
// header, the transport header and tag, and the IP and UDP headers.
func VoiceWireBytes(q codec.Quality) int {
	opus := codec.PacketSize(q.Bitrate(false))
	// The Opus bytes are sealed: the message carries them plus the seal overhead.
	voiceMsg := len(proto.AppendVoiceC2S(nil, proto.Voice{Sealed: make([]byte, proto.SealedOverhead+opus)}))
	return proto.DataHeaderLen + voiceMsg + proto.TagLen + udpsock.OverheadIPv4
}

// VoiceWireKbps is the network rate in kbit/s of a stream of quality q while
// talking: one packet every 20 ms.
func VoiceWireKbps(q codec.Quality) float64 {
	return float64(VoiceWireBytes(q)) * 8 * 50 / 1000
}
