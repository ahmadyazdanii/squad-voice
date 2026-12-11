package dsp

// CaptureChain runs the capture side: input gain -> high-pass -> noise
// suppressor -> level measurement -> AGC -> gate decision. The gate level is
// measured before the AGC so the threshold is relative to the microphone
// signal and does not move with AGC gain.
type CaptureChain struct {
	InputGainDB   float64
	NoiseSuppress bool
	AutoGain      bool

	HP   *HighPass
	NS   *NoiseSuppressor
	AGC  *AGC
	Gate *Gate
	// LevelDB is the pre-AGC level of the last processed frame, for meters.
	LevelDB float64

	gainLin   float32
	gainDBCur float64
	nsWasOn   bool
}

func NewCaptureChain() *CaptureChain {
	return &CaptureChain{HP: NewHighPass80(), NS: NewNoiseSuppressor(), AGC: NewAGC(), Gate: NewGate(), gainLin: 1, NoiseSuppress: true, AutoGain: true}
}

// Process runs the chain in place on one 960-sample frame. send and last come
// from the gate; when send is false the frame must not be encoded.
func (c *CaptureChain) Process(frame []float32, pttHeld bool) (send, last bool) {
	if c.InputGainDB != c.gainDBCur {
		c.gainDBCur = c.InputGainDB
		c.gainLin = DBToLinear(c.InputGainDB)
	}
	ApplyGain(frame, c.gainLin)
	c.HP.Process(frame)
	if c.NoiseSuppress {
		if !c.nsWasOn {
			c.NS.Reset()
		}
		c.NS.Process(frame)
	}
	c.nsWasOn = c.NoiseSuppress
	c.LevelDB = RMSdBFS(frame)
	if c.AutoGain {
		c.AGC.Process(frame)
	}
	return c.Gate.Update(c.LevelDB, pttHeld)
}
