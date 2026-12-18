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
  -> echo cancellation (when active; see 3.3.2)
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

### 3.3.2 Echo cancellation

Set in **Settings > Microphone > Echo cancellation**: **Auto** (default), **On** or **Off**. Config key `echoMode` with the values `"auto"`, `"on"` or `"off"`. A file without the key reads as `"auto"`.

- **Auto**: active unless the output device is headphones or a headset, as Windows reports its form factor. If the query fails, the device counts as speakers.
- **On**: always active.
- **Off**: never active. The capture path is then the same as before: no loopback stream is opened and no canceller runs.
- The status line under the setting shows what happens now: **Active (speakers)** (Auto, output not worn), **Active** (On, or Auto when the output kind cannot be read), **Off (headphones)** or **Off (headset)** (Auto), or **Off**.
- The setting applies at once. A change of the output device resets the canceller.

How it works:

- **Reference.** A WASAPI loopback of the output device the app plays to (the selected device, or the default device, which is followed when it changes). It holds everything the PC plays: other members, music, shared screen sound and the game itself. So game sound from the speakers is also removed from your voice. The loopback audio is processed on this PC only. It is never stored or sent.
- **Silence.** WASAPI delivers nothing while the output is silent, so the reference is filled with zeros at the pace of the wall clock. Device timestamps are used only after a gap or a discontinuity.
- **Pairing.** Each 20 ms microphone frame is paired with the reference of the same time by a ring (`audio.RefPairer`). The ring keeps a 20 ms margin. Slow clock differences are taken out by dropping or repeating single samples. Underruns and overruns are counted.
- **Canceller** (`internal/aec`, a design after the Speex MDF algorithm; see THIRD_PARTY_LICENSES.txt). It works in 10 ms blocks with a 200 ms filter tail, using a foreground and a background filter. A residual echo suppressor removes what the filter left, with a floor of -35 dB. The delay is estimated with GCC-PHAT over 0 to 500 ms, on a worker goroutine. The drift between the capture and output clocks is tracked up to ±400 ppm.
- **Output guard.** The canceller can only take sound out of the microphone signal. In every frequency bin the output is never louder than the microphone, and a block is never louder than its microphone block. So a wrong filter cannot put a copy of what the PC plays into the voice that is sent. In a test with a silent microphone and a loud reference the output was exactly silent. An unrelated reference leaked at about -57 dB.
- **Latency.** While active the canceller adds a fixed **10 ms** to the capture path.
- **CPU.** About 0.3 ms per 20 ms frame on an i7-13620H.
- **Result.** Tested echo reduction in simulated rooms was about 27 to 31 dB. Convergence takes about **4 s** of far-end speech.

Limits:

- It needs a few seconds to adapt after someone starts talking, so the first words of an echo may get through.
- Heavily distorting speakers are only partly covered.
- Room echo longer than the 200 ms tail is not removed.
- With headphones, keep the setting on **Auto** or **Off**.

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

### 3.7.2 Loopback capture

- Used only by echo cancellation (3.3.2), and only while it is active.
- Shared mode, loopback of the output (render) endpoint. Event driven where the device accepts it; otherwise it is polled every 10 ms.
- Stream flags: `AUTOCONVERTPCM` and `SRC_DEFAULT_QUALITY`, 48 kHz. Stereo is averaged to mono.
- The output device is the selected one, or the default one when set to **Default**, and changes of the default are followed.
- On device loss the loopback is reopened every **500 ms**, like the other streams.

## 3.8 Latency budget

Expected mouth-to-ear latency: about **100-130 ms** plus network latency. While echo cancellation is active it adds **10 ms** (3.3.2).

## 3.9 Out of scope

- Echo cancellation of the share sound or of the music player. Echo cancellation (3.3.2) covers the microphone only.
