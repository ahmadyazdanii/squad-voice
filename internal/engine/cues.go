package engine

import (
	"math"

	"squadvoice/internal/audio"
)

// Cue identifies a short notification sound.
type Cue uint8

// Cues.
const (
	CueJoin Cue = iota
	CueLeave
	CueMute
	CueUnmute
	CueRequest
	numCues
)

type note struct {
	hz  float64
	ms  int
	amp float64
}

// synth renders notes in sequence with a short attack and release so the
// sounds do not click.
func synth(notes ...note) []float32 {
	var out []float32
	for _, n := range notes {
		cnt := n.ms * audio.SampleRate / 1000
		fade := audio.SampleRate / 200 // 5 ms
		for i := 0; i < cnt; i++ {
			env := 1.0
			if i < fade {
				env = float64(i) / float64(fade)
			} else if cnt-i < fade*3 {
				env = float64(cnt-i) / float64(fade*3)
			}
			t := float64(i) / audio.SampleRate
			v := math.Sin(2*math.Pi*n.hz*t) + 0.25*math.Sin(4*math.Pi*n.hz*t)
			out = append(out, float32(v*env*n.amp/1.25))
		}
	}
	return out
}

var cueSamples = [numCues][]float32{
	CueJoin:    synth(note{660, 70, 0.22}, note{880, 110, 0.22}),
	CueLeave:   synth(note{880, 70, 0.2}, note{550, 120, 0.2}),
	CueMute:    synth(note{440, 90, 0.2}),
	CueUnmute:  synth(note{700, 90, 0.2}),
	CueRequest: synth(note{784, 90, 0.25}, note{988, 90, 0.25}, note{1319, 160, 0.25}),
}

const maxCues = 4

type cuePlayer struct {
	buf [maxCues][]float32
	pos [maxCues]int
}

func (p *cuePlayer) start(bits uint32) {
	for c := Cue(0); c < numCues; c++ {
		if bits&(1<<c) == 0 {
			continue
		}
		for i := range p.buf {
			if p.buf[i] == nil {
				p.buf[i], p.pos[i] = cueSamples[c], 0
				break
			}
		}
	}
}

// mix adds the playing cues into out.
func (p *cuePlayer) mix(out []float32) {
	for i := range p.buf {
		b := p.buf[i]
		if b == nil {
			continue
		}
		n := copy2add(out, b[p.pos[i]:])
		p.pos[i] += n
		if p.pos[i] >= len(b) {
			p.buf[i] = nil
		}
	}
}

func copy2add(dst, src []float32) int {
	n := min(len(dst), len(src))
	for i := 0; i < n; i++ {
		dst[i] += src[i]
	}
	return n
}
