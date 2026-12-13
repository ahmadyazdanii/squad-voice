package e2e

import "testing"

func benchSeal(b *testing.B, stream StreamType, class Class, size int) {
	k, _ := NewSenderKey(class, 1, 1)
	s := NewSealer(k)
	hdr := make([]byte, 12)
	pt := make([]byte, size)
	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := s.Seal(stream, hdr, pt); err != nil {
			b.Fatal(err)
		}
	}
}

func benchOpen(b *testing.B, stream StreamType, class Class, size int) {
	k, _ := NewSenderKey(class, 1, 1)
	s := NewSealer(k)
	r := NewKeyring(nil)
	r.Add(1, k)
	hdr := make([]byte, 12)
	pt := make([]byte, size)
	// Pre-seal packets so only Open is timed; the window then sees ascending counters.
	cts := make([][]byte, b.N)
	ctrs := make([]uint64, b.N)
	for i := range cts {
		ctrs[i], cts[i], _ = s.Seal(stream, hdr, pt)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.Open(1, stream, 1, 1, ctrs[i], hdr, cts[i]); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSealVoice100(b *testing.B)  { benchSeal(b, StreamVoice, ClassRoom, 100) }
func BenchmarkOpenVoice100(b *testing.B)  { benchOpen(b, StreamVoice, ClassRoom, 100) }
func BenchmarkSealVideo1100(b *testing.B) { benchSeal(b, StreamShareVideo, ClassShare, 1100) }
func BenchmarkOpenVideo1100(b *testing.B) { benchOpen(b, StreamShareVideo, ClassShare, 1100) }
