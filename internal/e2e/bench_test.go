package e2e

import "testing"

func benchSeal(b *testing.B, stream StreamType, class Class, size int) {
	k, _ := NewSenderKey(class, 1, 1)
	s := NewSealer(k, testSign)
	hdr := make([]byte, 12)
	pt := make([]byte, size)
	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.SealPacket(stream, hdr, pt); err != nil {
			b.Fatal(err)
		}
	}
}

func benchOpen(b *testing.B, stream StreamType, class Class, size int) {
	k, _ := NewSenderKey(class, 1, 1)
	s := NewSealer(k, testSign)
	r := NewKeyring(nil)
	r.Add(1, k, testPub)
	hdr := make([]byte, 12)
	pt := make([]byte, size)
	// Pre-seal packets so only Open is timed; the window then sees ascending counters.
	pkts := make([][]byte, b.N)
	for i := range pkts {
		pkts[i], _ = s.SealPacket(stream, hdr, pt)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.OpenPacket(1, stream, 1, hdr, pkts[i]); err != nil {
			b.Fatal(err)
		}
	}
}

// Seal means encrypt and sign; Open means verify, decrypt and record. A voice
// packet seals 100 bytes; a video fragment seals 11 inner bytes and 1064 of data.
func BenchmarkSealVoice100(b *testing.B)  { benchSeal(b, StreamVoice, ClassRoom, 100) }
func BenchmarkOpenVoice100(b *testing.B)  { benchOpen(b, StreamVoice, ClassRoom, 100) }
func BenchmarkSealVideo1075(b *testing.B) { benchSeal(b, StreamShareVideo, ClassShare, 1075) }
func BenchmarkOpenVideo1075(b *testing.B) { benchOpen(b, StreamShareVideo, ClassShare, 1075) }
