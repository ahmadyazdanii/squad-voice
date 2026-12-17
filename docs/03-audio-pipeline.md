# 3. Audio Pipeline

## 3.1 Format

- Sample rate: 48 kHz
- Channels: mono, float32 internally
- Frame: 20 ms = 960 samples

## 3.2 Codec

- Opus, VoIP application
- **Opus CBR** at the selected voice quality: Low 20 kbps, Medium 28 kbps (default), High 40 kbps. Packets are 50, 70 or 100 bytes per 20 ms frame. CBR is used so packet sizes do not reveal speech patterns (RFC 6562).
- Complexity 10.
- In-band FEC is adaptive. It is off while no user reports packet loss. It turns on when our own uplink loss, or the loss reported for any other user, reaches 2%, and then the bitrate is 24, 32 or 40 kbps for Low, Medium or High. It turns off again after 30 s below 1% loss.
- Loss hint: the reported received loss, clamped to 6-20%.
- Packet sizes never follow speech. A size change only reveals network conditions.

## 3.3 Capture chain

```
WASAPI capture
  -> input gain
  -> high-pass filter, 80 Hz
  -> noise suppression (Off, Standard, or AI; see 3.3.1)
  -> AGC (toggle)
  -> gate (voice activation or push-to-talk)
  -> Opus encoder
  -> seal and sign (AES-256-GCM with the room sender key, Ed25519 with the device key)
  -> network
```

- A muted or gated frame is not encoded and no packet is sent.

### 3.3.1 Noise suppression modes

Set in **Settings > Microphone > Noise removal**. The default is AI.

- **Off**: no noise suppression.
- **Standard**: the spectral suppressor (maximum 12 dB attenuation). Good for steady noise such as a fan. Adds **5 ms** delay.
- **AI** (default): RNNoise v0.1.1, a pure Go port in `internal/rnnoise` with embedded weights and no cgo. It runs locally, so no audio leaves the PC for it. It also removes keyboard and other sudden noise. Adds **10 ms** delay. Cost is about 0.3 ms CPU per 20 ms frame on an i7-13620H.
- When steady background noise is loud (noise floor above about -40 dBFS), the Standard suppressor also runs in front of the network, for a total of **15 ms** delay.
- If the AI stage is too slow or fails, the mode falls back to Standard for **10 s**.
- Config key: `noiseMode` with the values `"off"`, `"standard"` or `"ai"`. An older `noiseSuppression=false` is read as `"off"`.
- Limit: the first second in very loud steady noise may be sent.

## 3.4 Gate

### 3.4.1 Voice activation

- Threshold: dBFS. Automatic sensitivity (default on) sets it from the measured background noise: the noise floor over about 4 s plus about 12 dB, limited to -60 to -30 dBFS. Dragging the marker switches to manual; the manual default is **-45 dBFS**.
- The gate opens when the level is above the threshold.
- In AI noise suppression mode, the gate also needs:
  - a voice probability of at least **0.5**, or **160 ms** of continuous sound above the threshold, and
  - an input at least **9 dB** above the steady noise floor.
  Clicks and steady noise therefore do not open it.
- Up to **two** held-back frames are sent first, so the beginnings of words are not cut.
- The gate closes at **6 dB below** the threshold.
- Hang time: **300 ms** plus a random exponential overhang, per RFC 6562:
  - overhang half-life: **200 ms**
  - total hang time capped at **1 s**

### 3.4.2 Push-to-talk

- Release delay: **150 ms**. The overhang in 3.4.1 does not apply.
- The AI conditions in 3.4.1 do not apply. Push-to-talk is unaffected.

### 3.4.3 Talkspurt end

When a talkspurt ends, the last encoded frame is sent with the last-frame flag set (bit 0 of the flags byte, see [02-protocol.md](02-protocol.md)).

## 3.5 Playback chain

```
network
  -> verify and open (sender's device key, then the room sender key)
  -> per-user jitter buffer
  -> Opus decoder
  -> user volume (0-200%)
  -> mix of all users
  -> master volume
  -> soft limiter
  -> WASAPI render (stereo; mono signal duplicated to both channels)
```

Opus decoding is wrapped in `recover`. A decoder failure drops the affected frame.

## 3.6 Jitter buffer

- Indexed by sequence number (`seq`, u16). Comparisons are wraparound-aware.
- Target depth: adaptive, between **40 ms** and **160 ms**.
- Initial target: **40 ms**.
- Target is computed from measured arrival jitter, in the style of RFC 3550.
- A late packet or an underrun inside a talkspurt raises the target by one 20 ms frame. This happens at most once per second, up to the 160 ms maximum. Without such events the target decays by one frame every 30 s.
- Target changes are applied only between talkspurts.
- A clean link stays at 40 ms.

### 3.6.1 Missing frame handling

1. If the next packet is present, decode the missing frame using Opus FEC.
2. Otherwise, use packet loss concealment (PLC) for at most **5 consecutive frames**, with fade-out.
3. After 5 consecutive frames, output silence.

### 3.6.2 Clock drift

- If the buffer depth stays above `target + 2 frames` for **1 s**, drop one frame.

## 3.7 WASAPI

- Shared mode, event driven.
- Stream flags: `AUTOCONVERTPCM` and `SRC_DEFAULT_QUALITY`, so any device works at 48 kHz.
- Device role: **eConsole**. No communications category is set, so Windows does not duck game volume.
- Audio threads: locked OS thread, with MMCSS task "Pro Audio".

### 3.7.1 Device selection and loss

- Input and output devices can be selected separately.
- When a device is set to **Default**, default device changes are followed.
- On device loss, the device is reopened every **500 ms**.

## 3.8 Latency budget

Expected mouth-to-ear latency: about **100-130 ms** plus network latency.

## 3.9 Out of scope

- Echo cancellation. Headphones are assumed.
