package codec

import (
	"math"
	"math/rand"
	"testing"
)

// speechLike produces a voiced, formant-ish signal with amplitude modulation
// and some noise, deterministic per seed.
func speechLike(n int, seed int64) []float32 {
	r := rand.New(rand.NewSource(seed))
	out := make([]float32, n)
	f0 := 140.0
	for i := range out {
		t := float64(i) / SampleRate
		env := 0.5 + 0.5*math.Sin(2*math.Pi*3*t)
		var s float64
		for h := 1; h <= 20; h++ {
			f := f0 * float64(h)
			g := math.Exp(-math.Pow((f-700)/400, 2)) + 0.6*math.Exp(-math.Pow((f-1500)/500, 2)) + 0.2*math.Exp(-math.Pow((f-2600)/600, 2))
			s += g / float64(h) * math.Sin(2*math.Pi*f*t)
		}
		out[i] = float32(0.25*env*s + 0.003*r.NormFloat64())
	}
	return out
}

func rmsErr(a, b []float32) float64 {
	var s, e float64
	for i := range a {
		d := float64(a[i] - b[i])
		e += d * d
		s += float64(a[i]) * float64(a[i])
	}
	return math.Sqrt(e / (s + 1e-12))
}

func TestCBRPacketSize(t *testing.T) {
	enc, err := NewEncoder()
	if err != nil {
		t.Fatal(err)
	}
	sig := speechLike(FrameSamples*200, 1)
	dst := make([]byte, MaxPacketBytes)
	lbrr := 0
	for i := 0; i < 200; i++ {
		n, err := enc.Encode(sig[i*FrameSamples:(i+1)*FrameSamples], dst)
		if err != nil {
			t.Fatal(err)
		}
		if n != PacketBytes {
			t.Fatalf("frame %d: packet %d bytes, want %d", i, n, PacketBytes)
		}
		if HasFEC(dst[:n]) {
			lbrr++
		}
	}
	t.Logf("packets with LBRR: %d/200 (first byte mode TOC=%#x)", lbrr, dst[0])
}

func TestCBRSilenceAndNoise(t *testing.T) {
	enc, _ := NewEncoder()
	dst := make([]byte, MaxPacketBytes)
	r := rand.New(rand.NewSource(2))
	noise := make([]float32, FrameSamples)
	for i := 0; i < 100; i++ {
		for j := range noise {
			noise[j] = float32(r.NormFloat64() * 0.1)
		}
		n, _ := enc.Encode(noise, dst)
		if n != PacketBytes {
			t.Fatalf("noise packet %d bytes", n)
		}
	}
	n, _ := enc.Encode(make([]float32, FrameSamples), dst)
	if n != PacketBytes {
		t.Fatalf("silence packet %d bytes", n)
	}
}

func TestRoundTrip(t *testing.T) {
	enc, _ := NewEncoder()
	dec, _ := NewDecoder()
	sig := speechLike(FrameSamples*50, 3)
	dst := make([]byte, MaxPacketBytes)
	out := make([]float32, FrameSamples)
	var energy float64
	for i := 0; i < 50; i++ {
		n, _ := enc.Encode(sig[i*FrameSamples:(i+1)*FrameSamples], dst)
		if err := dec.Decode(dst[:n], out); err != nil {
			t.Fatal(err)
		}
		if i >= 10 {
			for _, v := range out {
				energy += float64(v * v)
			}
		}
	}
	if energy < 1 {
		t.Fatalf("decoded signal is silent, energy %g", energy)
	}
}

func TestFrameSizeErrors(t *testing.T) {
	enc, _ := NewEncoder()
	dec, _ := NewDecoder()
	if _, err := enc.Encode(make([]float32, 100), make([]byte, 400)); err == nil {
		t.Fatal("want error")
	}
	if err := dec.Decode([]byte{1, 2}, make([]float32, 10)); err == nil {
		t.Fatal("want error")
	}
}

func TestDecodeGarbageNoPanic(t *testing.T) {
	dec, _ := NewDecoder()
	out := make([]float32, FrameSamples)
	r := rand.New(rand.NewSource(4))
	pkt := make([]byte, 100)
	fails := 0
	for i := 0; i < 5000; i++ {
		r.Read(pkt)
		l := 1 + r.Intn(len(pkt))
		if dec.Decode(pkt[:l], out) != nil {
			fails++
		}
		_ = dec.DecodeFEC(pkt[:l], out)
	}
	// After garbage the decoder must still work.
	enc, _ := NewEncoder()
	dst := make([]byte, MaxPacketBytes)
	n, _ := enc.Encode(speechLike(FrameSamples, 5), dst)
	if err := dec.Decode(dst[:n], out); err != nil {
		t.Fatal(err)
	}
	t.Logf("garbage decode errors: %d/5000", fails)
}

func TestPLC(t *testing.T) {
	enc, _ := NewEncoder()
	dec, _ := NewDecoder()
	dst := make([]byte, MaxPacketBytes)
	out := make([]float32, FrameSamples)
	sig := speechLike(FrameSamples*30, 6)
	for i := 0; i < 30; i++ {
		n, _ := enc.Encode(sig[i*FrameSamples:(i+1)*FrameSamples], dst)
		_ = dec.Decode(dst[:n], out)
	}
	for i := 0; i < 8; i++ {
		if err := dec.PLC(out); err != nil {
			t.Fatal(err)
		}
	}
}

// TestFECRecovery drops every 10th frame and compares recovery by FEC against
// plain PLC. It reports the finding; it fails only if neither path works.
func TestFECRecovery(t *testing.T) {
	const frames = 400
	sig := speechLike(FrameSamples*frames, 7)
	enc, _ := NewEncoder()
	pkts := make([][]byte, frames)
	dst := make([]byte, MaxPacketBytes)
	withLBRR := 0
	for i := 0; i < frames; i++ {
		n, _ := enc.Encode(sig[i*FrameSamples:(i+1)*FrameSamples], dst)
		pkts[i] = append([]byte(nil), dst[:n]...)
		if HasFEC(pkts[i]) {
			withLBRR++
		}
	}
	run := func(useFEC bool) (errSum float64, cnt int) {
		dec, _ := NewDecoder()
		out := make([]float32, FrameSamples)
		for i := 0; i < frames; i++ {
			if i%10 == 5 && i+1 < frames {
				if useFEC {
					_ = dec.DecodeFEC(pkts[i+1], out)
				} else {
					_ = dec.PLC(out)
				}
				// Compare against the codec-delayed reference by energy
				// correlation: use a lag-free RMS of the difference to the
				// undamaged decode.
				ref := refDecode(pkts, i)
				errSum += rmsErr(ref, out)
				cnt++
				continue
			}
			if err := dec.Decode(pkts[i], out); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	fecErr, c := run(true)
	plcErr, _ := run(false)
	t.Logf("packets with LBRR: %d/%d; mean rel. error at lost frames: FEC %.3f, PLC %.3f (n=%d)", withLBRR, frames, fecErr/float64(c), plcErr/float64(c), c)
	if math.IsNaN(fecErr) || math.IsNaN(plcErr) {
		t.Fatal("NaN")
	}
	if withLBRR > frames/2 && fecErr >= plcErr {
		t.Fatalf("LBRR present but FEC (%.3f) is no better than PLC (%.3f)", fecErr/float64(c), plcErr/float64(c))
	}
}

// refDecode decodes packets 0..i without loss and returns frame i.
func refDecode(pkts [][]byte, i int) []float32 {
	dec, _ := NewDecoder()
	out := make([]float32, FrameSamples)
	for k := 0; k <= i; k++ {
		_ = dec.Decode(pkts[k], out)
	}
	return out
}

func BenchmarkEncode(b *testing.B) {
	enc, _ := NewEncoder()
	sig := speechLike(FrameSamples*50, 8)
	dst := make([]byte, MaxPacketBytes)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		k := i % 50
		_, _ = enc.Encode(sig[k*FrameSamples:(k+1)*FrameSamples], dst)
	}
}

func BenchmarkDecode(b *testing.B) {
	enc, _ := NewEncoder()
	dec, _ := NewDecoder()
	sig := speechLike(FrameSamples*50, 9)
	pkts := make([][]byte, 50)
	dst := make([]byte, MaxPacketBytes)
	for i := range pkts {
		n, _ := enc.Encode(sig[i*FrameSamples:(i+1)*FrameSamples], dst)
		pkts[i] = append([]byte(nil), dst[:n]...)
	}
	out := make([]float32, FrameSamples)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = dec.Decode(pkts[i%50], out)
	}
}
