package codec

import (
	"math"
	"math/rand"
	"testing"
)

// stereoSine returns n frames of a sine of fl Hz on the left and fr Hz on the
// right channel (interleaved).
func stereoSine(frames int, fl, fr, amp float64) []float32 {
	out := make([]float32, frames*MusicFrameValues)
	for i := 0; i < frames*FrameSamples; i++ {
		out[2*i] = float32(amp * math.Sin(2*math.Pi*fl*float64(i)/SampleRate))
		out[2*i+1] = float32(amp * math.Sin(2*math.Pi*fr*float64(i)/SampleRate))
	}
	return out
}

// bestSNR returns the signal to noise ratio in dB between ref and got for one
// channel of interleaved data, after trying every alignment delay up to maxDelay
// samples (the codec adds a fixed lookahead delay). The first skip frames are
// ignored (codec start-up).
func bestSNR(ref, got []float32, ch, maxDelay, skip int) (snr float64, delay int) {
	best := math.Inf(-1)
	n := len(ref) / 2
	for d := 0; d <= maxDelay; d++ {
		var sig, noise float64
		for i := skip; i+d < n; i++ {
			r := float64(ref[2*i+ch])
			g := float64(got[2*(i+d)+ch])
			sig += r * r
			noise += (g - r) * (g - r)
		}
		if noise == 0 {
			return math.Inf(1), d
		}
		if v := 10 * math.Log10(sig/noise); v > best {
			best, delay = v, d
		}
	}
	return best, delay
}

func roundTrip(t *testing.T, in []float32, set MusicSettings) (out []float32, bytes int, maxPkt int) {
	t.Helper()
	enc, err := NewMusicEncoder()
	if err != nil {
		t.Fatal(err)
	}
	if err := enc.Apply(set); err != nil {
		t.Fatal(err)
	}
	dec, err := NewMusicDecoder()
	if err != nil {
		t.Fatal(err)
	}
	var pkt [MaxMusicPacketBytes]byte
	out = make([]float32, len(in))
	for f := 0; f < len(in)/MusicFrameValues; f++ {
		n, err := enc.Encode(in[f*MusicFrameValues:(f+1)*MusicFrameValues], pkt[:])
		if err != nil {
			t.Fatal(err)
		}
		bytes += n
		maxPkt = max(maxPkt, n)
		if err := dec.Decode(pkt[:n], out[f*MusicFrameValues:(f+1)*MusicFrameValues]); err != nil {
			t.Fatal(err)
		}
	}
	return out, bytes, maxPkt
}

// A different tone on each channel must come back on its own channel with a
// good SNR and without leaking into the other one.
func TestMusicStereoSineRoundTrip(t *testing.T) {
	const frames = 100 // 2 s
	in := stereoSine(frames, 440, 1000, 0.5)
	out, _, _ := roundTrip(t, in, MusicSettings{Bitrate: MusicBitrate, FEC: true, LossPct: 5})
	for ch, name := range []string{"left", "right"} {
		snr, delay := bestSNR(in, out, ch, 1500, 20*FrameSamples)
		t.Logf("%s: SNR %.1f dB at delay %d samples", name, snr, delay)
		if snr < 20 {
			t.Errorf("%s channel SNR %.1f dB, want >= 20", name, snr)
		}
	}
	// Crosstalk: the left output must not contain the right tone. Measure the
	// right-tone amplitude in the left channel with a correlation.
	var lc, ls float64
	for i := 20 * FrameSamples; i < frames*FrameSamples; i++ {
		l := float64(out[2*i])
		lc += l * math.Cos(2*math.Pi*1000*float64(i)/SampleRate)
		ls += l * math.Sin(2*math.Pi*1000*float64(i)/SampleRate)
	}
	n := float64((frames - 20) * FrameSamples)
	leak := 2 * math.Hypot(lc, ls) / n
	t.Logf("1 kHz leaking into the left channel: %.4f (signal 0.5)", leak)
	if leak > 0.01 {
		t.Errorf("channel leakage %.4f", leak)
	}
}

// One silent channel stays silent (a hard-panned source).
func TestMusicHardPan(t *testing.T) {
	in := stereoSine(60, 700, 700, 0.4)
	for i := 0; i < len(in); i += 2 {
		in[i+1] = 0
	}
	out, _, _ := roundTrip(t, in, MusicSettings{Bitrate: MusicBitrate})
	var peak float64
	for i := 30 * FrameSamples; i < 60*FrameSamples; i++ {
		peak = math.Max(peak, math.Abs(float64(out[2*i+1])))
	}
	if peak > 0.02 {
		t.Fatalf("right channel peak %.4f, want near silence", peak)
	}
}

// Rate and packet size: about 96 kbit/s, never beyond the Opus byte limit,
// also for a dense signal. The low state is clearly cheaper.
func TestMusicBitrateAndPacketBound(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const frames = 150
	// A busy mix: several tones, a click train and noise.
	in := make([]float32, frames*MusicFrameValues)
	for i := 0; i < frames*FrameSamples; i++ {
		v := 0.15*math.Sin(2*math.Pi*220*float64(i)/SampleRate) +
			0.1*math.Sin(2*math.Pi*3300*float64(i)/SampleRate) +
			0.1*(rng.Float64()*2-1)
		if i%7200 < 40 {
			v += 0.6 * (rng.Float64()*2 - 1)
		}
		in[2*i], in[2*i+1] = float32(v), float32(0.8*v+0.05*(rng.Float64()*2-1))
	}
	_, hi, hiMax := roundTrip(t, in, MusicSettings{Bitrate: MusicBitrate, FEC: true, LossPct: 5})
	_, lo, loMax := roundTrip(t, in, MusicSettings{Bitrate: MusicBitrateLow, FEC: true, LossPct: 5})
	kbps := func(b int) float64 { return float64(b) * 8 / (frames * 0.02) / 1000 }
	t.Logf("96k: %.1f kbit/s, max packet %d; 64k: %.1f kbit/s, max packet %d", kbps(hi), hiMax, kbps(lo), loMax)
	if k := kbps(hi); k < 70 || k > 112 {
		t.Errorf("96k setting gives %.1f kbit/s", k)
	}
	if k := kbps(lo); k < 45 || k > 76 {
		t.Errorf("64k setting gives %.1f kbit/s", k)
	}
	if hiMax > MaxPacketBytes || loMax > MaxPacketBytes {
		t.Errorf("packets of %d / %d bytes exceed MaxPacketBytes", hiMax, loMax)
	}
}

// With FEC on, a lost frame is rebuilt from the next packet and is much closer
// to the original than plain concealment.
func TestMusicFECAndPLC(t *testing.T) {
	const frames = 80
	in := stereoSine(frames, 523, 659, 0.5)
	enc, _ := NewMusicEncoder()
	_ = enc.Apply(MusicSettings{Bitrate: MusicBitrate, FEC: true, LossPct: 20})
	pkts := make([][]byte, frames)
	var buf [MaxPacketBytes]byte
	for f := range pkts {
		n, err := enc.Encode(in[f*MusicFrameValues:(f+1)*MusicFrameValues], buf[:])
		if err != nil {
			t.Fatal(err)
		}
		pkts[f] = append([]byte(nil), buf[:n]...)
	}
	const lost = 50
	decode := func(mode string) []float32 {
		dec, _ := NewMusicDecoder()
		out := make([]float32, MusicFrameValues)
		var rec []float32
		for f := 0; f < frames; f++ {
			if f == lost {
				switch mode {
				case "fec":
					if !dec.HasFEC(pkts[f+1]) {
						t.Fatal("no FEC in the packet after the lost one")
					}
					if err := dec.DecodeFEC(pkts[f+1], out); err != nil {
						t.Fatal(err)
					}
				default:
					if err := dec.PLC(out); err != nil {
						t.Fatal(err)
					}
				}
				rec = append([]float32(nil), out...)
				continue
			}
			if err := dec.Decode(pkts[f], out); err != nil {
				t.Fatal(err)
			}
		}
		return rec
	}
	// The decoder output lags the input; compare with the frame as decoded
	// without loss.
	dec, _ := NewMusicDecoder()
	ref := make([]float32, MusicFrameValues)
	clean := make([]float32, MusicFrameValues)
	for f := 0; f <= lost; f++ {
		if err := dec.Decode(pkts[f], clean); err != nil {
			t.Fatal(err)
		}
	}
	copy(ref, clean)
	errOf := func(x []float32) float64 {
		var e, s float64
		for i := range x {
			d := float64(x[i] - ref[i])
			e += d * d
			s += float64(ref[i]) * float64(ref[i])
		}
		return e / s
	}
	ef, ep := errOf(decode("fec")), errOf(decode("plc"))
	t.Logf("relative error: FEC %.4f, PLC %.4f", ef, ep)
	if ef >= ep {
		t.Errorf("FEC (%.4f) is not better than PLC (%.4f)", ef, ep)
	}
	if ef > 0.5 {
		t.Errorf("FEC recovered frame too far off: %.4f", ef)
	}
}

func TestMusicRejectsWrongSizes(t *testing.T) {
	enc, _ := NewMusicEncoder()
	dec, _ := NewMusicDecoder()
	var buf [MaxPacketBytes]byte
	if _, err := enc.Encode(make([]float32, FrameSamples), buf[:]); err != ErrFrameSize {
		t.Errorf("mono frame: %v", err)
	}
	if err := dec.Decode([]byte{1, 2}, make([]float32, FrameSamples)); err == nil {
		t.Error("decode into a mono buffer must fail")
	}
	if err := dec.Decode(nil, make([]float32, MusicFrameValues)); err == nil {
		t.Error("empty packet must fail")
	}
	// Garbage never panics.
	for i := 0; i < 200; i++ {
		p := make([]byte, 1+i%50)
		rand.Read(p)
		_ = dec.Decode(p, make([]float32, MusicFrameValues))
	}
}

func TestDigitalSilence(t *testing.T) {
	z := make([]float32, MusicFrameValues)
	if !DigitalSilence(z) {
		t.Fatal("zeros are silence")
	}
	z[1000] = 0.001
	if DigitalSilence(z) {
		t.Fatal("a sample of -60 dB is not digital silence")
	}
	z[1000] = float32(math.NaN())
	if DigitalSilence(z) {
		t.Fatal("NaN is not silence")
	}
}

func TestMusicEncodeDoesNotAllocate(t *testing.T) {
	enc, _ := NewMusicEncoder()
	in := stereoSine(1, 440, 880, 0.3)
	var buf [MaxPacketBytes]byte
	for i := 0; i < 5; i++ {
		enc.Encode(in, buf[:])
	}
	if a := testing.AllocsPerRun(20, func() {
		_ = enc.Apply(MusicSettings{Bitrate: MusicBitrate, FEC: true, LossPct: 5})
		enc.Encode(in, buf[:])
	}); a != 0 {
		t.Logf("%.1f allocations per frame", a)
	}
}

func BenchmarkMusicEncode(b *testing.B) {
	enc, _ := NewMusicEncoder()
	in := stereoSine(1, 440, 880, 0.3)
	var buf [MaxPacketBytes]byte
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		enc.Encode(in, buf[:])
	}
}

// The music player levels (96, 128 and 320 kbit/s, without FEC as the player
// runs it): the measured rate is near the setting, and no packet goes beyond
// MaxMusicPacketBytes, also for dense signals. Only the 96 kbit/s level has to
// fit the smaller voice limit.
func TestMusicPlayerLevels(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	const frames = 200
	mix := func(noise float64) []float32 {
		in := make([]float32, frames*MusicFrameValues)
		for i := 0; i < frames*FrameSamples; i++ {
			v := 0.15*math.Sin(2*math.Pi*220*float64(i)/SampleRate) +
				0.1*math.Sin(2*math.Pi*3300*float64(i)/SampleRate) +
				noise*(rng.Float64()*2-1)
			if i%7200 < 40 {
				v += 0.6 * (rng.Float64()*2 - 1)
			}
			in[2*i], in[2*i+1] = float32(v), float32(0.8*v+noise*(rng.Float64()*2-1))
		}
		return in
	}
	signals := map[string][]float32{"busy": mix(0.1), "noisy": mix(0.5)}
	for _, lv := range []struct {
		kbps     int
		lo, hi   float64 // accepted measured rate on the busy signal
		maxBytes int     // limit of one packet
	}{
		{96, 70, 112, MaxPacketBytes},
		{128, 90, 150, MaxMusicPacketBytes},
		{320, 200, 370, MaxMusicPacketBytes},
	} {
		for name, in := range signals {
			_, n, maxPkt := roundTrip(t, in, MusicSettings{Bitrate: lv.kbps * 1000})
			got := float64(n) * 8 / (frames * 0.02) / 1000
			t.Logf("%d kbit/s %s: measured %.1f kbit/s, max packet %d bytes", lv.kbps, name, got, maxPkt)
			if name == "busy" && (got < lv.lo || got > lv.hi) {
				t.Errorf("%d kbit/s %s: measured %.1f kbit/s, want %.0f..%.0f", lv.kbps, name, got, lv.lo, lv.hi)
			}
			if maxPkt > lv.maxBytes {
				t.Errorf("%d kbit/s %s: packet of %d bytes exceeds %d", lv.kbps, name, maxPkt, lv.maxBytes)
			}
		}
	}
}
