package vstream

import (
	"bytes"
	"testing"
)

func TestPacketizeFragments(t *testing.T) {
	tests := []struct {
		name      string
		size      int
		key       bool
		wantFrags int
		wantLast  int
	}{
		{"one byte", 1, false, 1, 1},
		{"exact chunk", MaxChunk, true, 1, MaxChunk},
		{"chunk plus one", MaxChunk + 1, false, 2, 1},
		{"three chunks", 3 * MaxChunk, true, 3, MaxChunk},
		{"max frame", MaxFrameBytes, true, MaxFrags, MaxChunk},
		{"big odd", 50000, false, 46, 50000 - 45*MaxChunk},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewPacketizer(7)
			au := payload(1, tt.size)
			pk, err := p.Packetize(nil, au, tt.key, 1234)
			if err != nil {
				t.Fatal(err)
			}
			if len(pk) != tt.wantFrags {
				t.Fatalf("got %d packets, want %d", len(pk), tt.wantFrags)
			}
			var joined []byte
			for i, q := range pk {
				if q.Stream != 7 || q.Seq != uint16(i) || q.Frame != 0 || int(q.Frag) != i ||
					int(q.Frags) != tt.wantFrags || q.TS != 1234 || q.Keyframe() != tt.key || q.Retransmit() {
					t.Fatalf("bad header at %d: %+v", i, q)
				}
				if !q.Valid() {
					t.Fatalf("packet %d invalid", i)
				}
				joined = append(joined, q.Data...)
			}
			if len(pk[len(pk)-1].Data) != tt.wantLast {
				t.Fatalf("last chunk %d, want %d", len(pk[len(pk)-1].Data), tt.wantLast)
			}
			if !bytes.Equal(joined, au) {
				t.Fatal("payload mismatch")
			}
		})
	}
}

func TestPacketizeErrors(t *testing.T) {
	p := NewPacketizer(0)
	if _, err := p.Packetize(nil, nil, false, 0); err != ErrEmptyFrame {
		t.Fatalf("empty: %v", err)
	}
	if _, err := p.Packetize(nil, make([]byte, MaxFrameBytes+1), false, 0); err != ErrFrameTooLarge {
		t.Fatalf("large: %v", err)
	}
	if p.seq != 0 || p.frame != 0 {
		t.Fatal("failed packetize must not consume numbers")
	}
}

func TestPacketizeCountersAndWrap(t *testing.T) {
	p := NewPacketizer(1)
	p.seq, p.frame = 65534, 65535
	pk, _ := p.Packetize(nil, make([]byte, 3*MaxChunk), false, 0)
	wantSeq := []uint16{65534, 65535, 0}
	for i, q := range pk {
		if q.Seq != wantSeq[i] || q.Frame != 65535 {
			t.Fatalf("packet %d: seq %d frame %d", i, q.Seq, q.Frame)
		}
	}
	pk, _ = p.Packetize(nil, []byte{1}, false, 0)
	if pk[0].Seq != 1 || pk[0].Frame != 0 {
		t.Fatalf("after wrap: seq %d frame %d", pk[0].Seq, pk[0].Frame)
	}
}

func TestRetransmit(t *testing.T) {
	p := NewPacketizer(3)
	var all []Packet
	for i := 0; i < 5; i++ {
		all = append(all, sendFrame(t, p, 2500, i == 0, uint32(i))...)
	}
	got := p.Retransmit(nil, []uint16{0, 7, 14, 200})
	if len(got) != 3 {
		t.Fatalf("got %d retransmits, want 3 (unknown ignored)", len(got))
	}
	for i, seq := range []uint16{0, 7, 14} {
		r, o := got[i], all[seq]
		if r.Seq != seq || !r.Retransmit() || r.Flags&^FlagRetransmit != o.Flags || !bytes.Equal(r.Data, o.Data) ||
			r.Frame != o.Frame || r.Frag != o.Frag || r.Frags != o.Frags || r.TS != o.TS {
			t.Fatalf("retransmit of %d wrong: %+v vs %+v", seq, r, o)
		}
	}
	// Copies must not alias the history or the caller's buffer.
	got[0].Data[0] ^= 0xff
	if again := p.Retransmit(nil, []uint16{0}); !bytes.Equal(again[0].Data, all[0].Data) {
		t.Fatal("retransmit aliases history")
	}
}

func TestRetransmitHistoryRing(t *testing.T) {
	p := NewPacketizer(0)
	for i := 0; i < HistorySize+10; i++ {
		sendFrame(t, p, 10, false, 0)
	}
	if got := p.Retransmit(nil, []uint16{5}); len(got) != 0 {
		t.Fatal("overwritten packet must not be returned")
	}
	if got := p.Retransmit(nil, []uint16{10, HistorySize + 9}); len(got) != 2 {
		t.Fatalf("recent packets missing: %d", len(got))
	}
	p.Restart(9)
	if got := p.Retransmit(nil, []uint16{10}); len(got) != 0 {
		t.Fatal("restart must clear history")
	}
	if p.Stream() != 9 {
		t.Fatal("stream not updated")
	}
}

func TestPacketizeKeepsInputAliasedAndHistoryIndependent(t *testing.T) {
	p := NewPacketizer(0)
	au := payload(3, 2000)
	pk, _ := p.Packetize(nil, au, false, 0)
	if &pk[0].Data[0] != &au[0] {
		t.Fatal("Data should alias the input")
	}
	orig := bytes.Clone(au)
	au[0] ^= 0xff
	r := p.Retransmit(nil, []uint16{0})
	if !bytes.Equal(r[0].Data, orig[:MaxChunk]) {
		t.Fatal("history must hold its own copy")
	}
}
