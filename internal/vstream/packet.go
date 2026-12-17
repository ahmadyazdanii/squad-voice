package vstream

// Transport limits shared by the packetizer and the assembler.
const (
	// MaxChunk is the largest number of payload bytes in one packet. It equals
	// proto.MaxVideoChunk (the sealed, signed fragment must fit one datagram;
	// vstream does not import proto, a test in internal/client checks it).
	MaxChunk = 1064
	// MaxFrags is the largest number of fragments in one frame.
	MaxFrags = 1024
	// MaxFrameBytes is the largest encoded frame that can be packetized.
	MaxFrameBytes = MaxChunk * MaxFrags
	// HistorySize is the number of sent packets kept for retransmission.
	HistorySize = 1024
)

// Packet flag bits, identical to the wire flags byte.
const (
	// FlagKeyframe marks every fragment of an IDR frame.
	FlagKeyframe uint8 = 1 << 0
	// FlagRetransmit marks a packet that is a repeat of an earlier one.
	FlagRetransmit uint8 = 1 << 1
)

// Packet is one video datagram: the wire header fields plus the payload.
type Packet struct {
	// Stream is the stream epoch chosen by the sharer.
	Stream uint8
	// Seq is the per-stream packet sequence number (wraps).
	Seq uint16
	// Frame is the per-stream frame number (wraps).
	Frame uint16
	// Frag is the index of this fragment within its frame.
	Frag uint16
	// Frags is the number of fragments of the frame (1..MaxFrags).
	Frags uint16
	// Flags holds FlagKeyframe and FlagRetransmit.
	Flags uint8
	// TS is the sharer capture time in milliseconds (mod 2^32).
	TS uint32
	// Data is 1..MaxChunk bytes of the Annex-B access unit.
	Data []byte
}

// Keyframe reports whether the packet belongs to a keyframe.
func (p *Packet) Keyframe() bool { return p.Flags&FlagKeyframe != 0 }

// Retransmit reports whether the packet is a retransmission.
func (p *Packet) Retransmit() bool { return p.Flags&FlagRetransmit != 0 }

// Valid reports whether the header fields and payload size are within the
// protocol bounds. Packets that are not valid must be dropped.
func (p *Packet) Valid() bool {
	return p.Frags >= 1 && p.Frags <= MaxFrags &&
		p.Frag < p.Frags &&
		len(p.Data) >= 1 && len(p.Data) <= MaxChunk
}
