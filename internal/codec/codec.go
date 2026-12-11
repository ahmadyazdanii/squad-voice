// Package codec is a thin wrapper over gopus configured for SquadVoice voice:
// 48 kHz mono, 20 ms frames, VoIP, 40 kbps CBR, in-band FEC.
package codec

import (
	"errors"
	"fmt"

	"github.com/thesyncim/gopus"
)

const (
	SampleRate   = 48000
	FrameSamples = 960 // 20 ms at 48 kHz, mono
	Bitrate      = 40000
	// PacketBytes is the size of every CBR packet (40 kbps * 20 ms / 8).
	PacketBytes = 100
	// MaxPacketBytes is the minimum dst size callers should provide to Encode.
	MaxPacketBytes = 400
)

var (
	ErrFrameSize = errors.New("codec: pcm must hold exactly 960 samples")
	ErrDecoder   = errors.New("codec: decoder failure")
	ErrEncoder   = errors.New("codec: encoder failure")
)

// Encoder is not safe for concurrent use.
type Encoder struct {
	enc *gopus.Encoder
}

func NewEncoder() (*Encoder, error) {
	e, err := gopus.NewEncoder(gopus.EncoderConfig{
		SampleRate:  SampleRate,
		Channels:    1,
		Application: gopus.ApplicationVoIP,
	})
	if err != nil {
		return nil, err
	}
	if err := e.SetFrameSize(FrameSamples); err != nil {
		return nil, err
	}
	if err := e.SetBitrate(Bitrate); err != nil {
		return nil, err
	}
	if err := e.SetBitrateMode(gopus.BitrateModeCBR); err != nil {
		return nil, err
	}
	if err := e.SetComplexity(5); err != nil {
		return nil, err
	}
	if err := e.SetInBandFEC(gopus.InBandFECEnabled); err != nil {
		return nil, err
	}
	if err := e.SetPacketLoss(10); err != nil {
		return nil, err
	}
	if err := e.SetSignal(gopus.SignalVoice); err != nil {
		return nil, err
	}
	return &Encoder{enc: e}, nil
}

// Encode encodes one 960-sample frame into dst and returns the packet length.
// dst should be at least MaxPacketBytes long. It does not allocate.
func (e *Encoder) Encode(pcm []float32, dst []byte) (n int, err error) {
	if len(pcm) != FrameSamples {
		return 0, ErrFrameSize
	}
	defer func() {
		if r := recover(); r != nil {
			e.enc.Reset()
			n, err = 0, fmt.Errorf("%w: panic: %v", ErrEncoder, r)
		}
	}()
	return e.enc.Encode(pcm, dst)
}

// Reset clears the encoder state, e.g. at the start of a talkspurt.
func (e *Encoder) Reset() { e.enc.Reset() }

// Decoder is not safe for concurrent use.
type Decoder struct {
	dec *gopus.Decoder
}

func NewDecoder() (*Decoder, error) {
	d, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(SampleRate, 1))
	if err != nil {
		return nil, err
	}
	return &Decoder{dec: d}, nil
}

func (d *Decoder) run(pkt []byte, pcm []float32, fec bool) (err error) {
	if len(pcm) != FrameSamples {
		return ErrFrameSize
	}
	// A panic inside the decoder (corrupt packet) must not take the process
	// down; state may be inconsistent afterwards, so reset it.
	defer func() {
		if r := recover(); r != nil {
			d.dec.Reset()
			clear(pcm)
			err = fmt.Errorf("%w: panic: %v", ErrDecoder, r)
		}
	}()
	var n int
	if fec {
		n, err = d.dec.DecodeWithFEC(pkt, pcm, true)
	} else {
		n, err = d.dec.Decode(pkt, pcm)
	}
	if err != nil {
		d.dec.Reset()
		clear(pcm)
		return fmt.Errorf("%w: %v", ErrDecoder, err)
	}
	if n != FrameSamples {
		d.dec.Reset()
		clear(pcm)
		return fmt.Errorf("%w: got %d samples", ErrDecoder, n)
	}
	return nil
}

// DecodeFEC recovers the frame that preceded nextPkt (the lost one) from the
// in-band FEC data of nextPkt. If nextPkt carries no LBRR data the decoder
// conceals instead. nextPkt must still be passed to Decode afterwards.
func (d *Decoder) DecodeFEC(nextPkt []byte, pcm []float32) error {
	if len(nextPkt) == 0 {
		return ErrDecoder
	}
	return d.run(nextPkt, pcm, true)
}

// PLC conceals one lost frame without any packet.
func (d *Decoder) PLC(pcm []float32) error {
	return d.run(nil, pcm, false)
}

// Decode decodes pkt into pcm (960 samples).
func (d *Decoder) Decode(pkt []byte, pcm []float32) error {
	if len(pkt) == 0 {
		return ErrDecoder
	}
	return d.run(pkt, pcm, false)
}

// HasFEC reports whether pkt carries in-band FEC (LBRR) data for the frame
// before it. CELT-only packets never do.
func HasFEC(pkt []byte) bool { return gopus.PacketHasLBRR(pkt) }

// Reset clears the decoder state.
func (d *Decoder) Reset() { d.dec.Reset() }

// HasFEC reports whether pkt carries in-band FEC data; it exists so that
// consumers can depend on an interface rather than the package function.
func (d *Decoder) HasFEC(pkt []byte) bool { return HasFEC(pkt) }
