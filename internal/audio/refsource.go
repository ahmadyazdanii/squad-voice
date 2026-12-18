package audio

import "time"

// refSource turns what a loopback capture delivers into the reference stream
// the echo canceller needs: continuous 48 kHz mono, gap free. WASAPI loopback
// delivers nothing while nothing plays, so the silent stretches are filled
// with digital zeros at the pace of the wall clock; when sound resumes the
// first packet's device timestamp says where it belongs on the timeline, so
// that the zeros end exactly where the sound begins (to within the timestamp
// accuracy) and the position of sound relative to the microphone is not
// disturbed by how long the silence was.
//
// refSource is platform independent; the Windows loopback session drives it.
type refSource struct {
	emit func([]float32)

	produced int64 // samples emitted since start
	// End of the last packet: its device time (100 ns units) and the number
	// produced when it ended.
	haveEnd bool
	endQPC  int64
	endProd int64

	lastData  time.Time // wall time the last packet was handled
	synthSent int64     // zeros emitted for the current gap
	gapped    bool      // zeros were synthesized since the last packet
	zeros     [FrameSamples]float32
}

const (
	// refIdleAfter is how long without a packet before zeros are made.
	refIdleAfter = 30 * time.Millisecond
	// refIdleLag keeps the synthesized zeros this far behind the wall clock, so
	// that a packet that has been waiting for the thread is not covered by
	// zeros already.
	refIdleLag = 10 * time.Millisecond
	// refMaxGap bounds a correction by device timestamps (samples).
	refMaxGap = 10 * SampleRate
)

// start begins a stream at wall time now, device time qpc (100 ns units, 0 if
// unknown).
func (s *refSource) start(now time.Time, qpc int64) {
	s.produced, s.synthSent, s.gapped = 0, 0, false
	s.lastData = now
	s.haveEnd, s.endQPC, s.endProd = qpc > 0, qpc, 0
}

func (s *refSource) emitZeros(n int64) {
	for n > 0 {
		k := min(n, FrameSamples)
		s.emit(s.zeros[:k])
		s.produced += k
		n -= k
	}
}

// packet handles one packet of mono samples recorded from device time qpc
// (100 ns units; 0 when unknown). discont is the device's discontinuity flag.
// samples is not retained or modified.
func (s *refSource) packet(now time.Time, qpc int64, samples []float32, discont bool) {
	total := len(samples)
	if (s.gapped || discont) && qpc > 0 && s.haveEnd && qpc >= s.endQPC {
		expected := s.endProd + (qpc-s.endQPC)*SampleRate/10_000_000
		gap := expected - s.produced
		switch {
		case gap > refMaxGap || gap < -refMaxGap:
			// not credible; carry on without a correction
		case gap > 0:
			s.emitZeros(gap)
		case gap < 0:
			// Zeros were made for time this packet covers: its first samples
			// belong to them, so they go.
			samples = samples[min(int(-gap), len(samples)):]
		}
	}
	for len(samples) > 0 {
		k := min(len(samples), FrameSamples)
		s.emit(samples[:k])
		s.produced += int64(k)
		samples = samples[k:]
	}
	s.lastData, s.synthSent, s.gapped = now, 0, false
	if qpc > 0 {
		s.haveEnd = true
		s.endProd = s.produced
		s.endQPC = qpc + int64(total)*10_000_000/SampleRate
	}
}

// idle is called when a wait for packets ended without one. After refIdleAfter
// without data it makes zeros up to the wall clock (less refIdleLag).
func (s *refSource) idle(now time.Time) {
	since := now.Sub(s.lastData)
	if since < refIdleAfter {
		return
	}
	want := int64((since - refIdleLag).Seconds() * SampleRate)
	if n := want - s.synthSent; n > 0 {
		s.emitZeros(n)
		s.synthSent += n
		s.gapped = true
	}
}
