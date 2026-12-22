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
- The status line under the setting shows what happens now: **Active (speakers)** (Auto, output not worn), **Active** (On, or Auto when the output kind cannot be read), **Off (headphones)** or **Off (headset)** (Auto), or **Off**. While the canceller runs, a second line shows its figures (see Diagnostics below).
- The setting applies at once. A change of the output device resets the canceller and starts its warm-up.

How it works:

- **Reference.** A WASAPI loopback of the output device the app plays to (the selected device, or the default device, which is followed when it changes). It holds everything the PC plays: other members, music, shared screen sound and the game itself. So game sound from the speakers is also removed from your voice. The loopback audio is processed on this PC only. It is never stored or sent.
- **Silence.** WASAPI delivers nothing while the output is silent, so the reference is filled with zeros at the pace of the wall clock. Device timestamps are used only after a gap or a discontinuity.
- **Pairing.** Each 20 ms microphone frame is paired with the reference of the same time by a ring (`audio.RefPairer`). The ring keeps a 20 ms margin. Slow clock differences are taken out by dropping or repeating single samples. Underruns and overruns are counted.
- **Canceller** (`internal/aec`, a design after the Speex MDF algorithm; see THIRD_PARTY_LICENSES.txt). It works in 10 ms blocks with a 200 ms filter tail, using a foreground and a background filter. The drift between the capture and output clocks is tracked up to ±400 ppm.
- **Delay.** GCC-PHAT over 0 to 500 ms, on a worker goroutine. A full estimate uses the last 1.5 s of audio and runs every 0.24 s. Until a delay is locked, it runs every 0.08 s, and the first estimates use as little as 0.3 s of audio. So the delay locks sooner after a call starts or the output changes.
- **Warm-up (fast start).** When the canceller starts or the output device changes, it is warming up. For the next 60 frames (1.2 s) in which the reference is audible, every frame counts as echo-only (see Echo-aware transmit) until the linear filter has shown an echo (its echo return loss is at least 3 dB). If no delay has been found after 30 frames (0.6 s) of reference activity and the filter has shown nothing, the warm-up ends early: nothing of the reference is in the microphone (a headset with **On**). Muting does not start a warm-up.
- **Level coupling (echo evidence that does not need the filter).** The linear filter can fail to learn the echo path: the pairing of the loopback with the microphone slips under heavy CPU load, the delay moves, or the speaker is far from linear. The echo is then in the microphone, the reference is there, and the filter shows nothing. So the canceller also compares the level of the microphone with the level of the reference, frame by frame over the last 3 s, at every lag from -120 ms to +600 ms. An echo makes the microphone's level follow the reference's (correlation of the dB levels of at least 0.72, or 0.85 until 60 frames of reference activity are in the window; a slope of 0.2 to 1.6 dB per dB; the same lag in both halves of the window). Headphones do not: the microphone does not care what the PC plays, and two unrelated talkers rarely pass the test (in 600 simulated runs of 30 s of unrelated speech, 0.1% of the frames). A coupling counts as echo evidence for the leak model, prolongs the warm-up for up to 1.5 s while it is likely but not yet proven, and, while the filter has shown nothing (below 3 dB), marks frames as echo-only while the far end is audible. The cost: for as long as the filter has shown nothing, talking over the far end is mostly not sent (in the simulation, about 1 frame in 5 of a talker who is quieter than the echo), so the call is half-duplex until the filter learns the path. With a filter that has learned, talking over the far end is sent as before. A coupling that stops is dropped after 1 s. The hold of "far end audible" also lasts for the delay of the path (up to 0.5 s more) after the reference falls silent.
- **Residual echo model ("leak").** The linear filter leaves a residual when the echo is not linear (speakers driven into distortion) or when the filter has not converged. The model learns its size per 400 Hz band as a ratio to the reference power, held over the echo tail. It goes down fast and up slowly, and it is followed while the near end is silent. While near-end speech is present, it rises only slightly. Per frequency bin, the residual power is over-estimated by 4 while only the far end talks, and by 1.2 while the near end also talks. While only the far end is active, a further broadband factor of -30 dB applies to what is left. The leak model and this factor act only after the echo has been shown (3 dB evidence above). So a user on headphones who has set **On** loses nothing.
- **Near-end decision.** Near-end speech is declared when the output holds clearly more than the leak model explains. Two things are not counted: a burst in the reference (power up by 8 times in one 10 ms block, a drum hit, a plosive) keeps the near end from being newly declared for 100 ms, and excess in bins where the output is still correlated with the reference over the last 4 blocks (squared coherence above 0.35) is taken for an echo the filter has not learned yet, such as the first notes of a chord. Far-end music alone is therefore not sent.
- **Output guard.** The canceller can only take sound out of the microphone signal. In every frequency bin the output is never louder than the microphone, and a block is never louder than its microphone block. So a wrong filter cannot put a copy of what the PC plays into the voice that is sent. In a test with a silent microphone and a loud reference the output was exactly silent. An unrelated reference leaked at about -57 dB. The guard is the same with and without the residual model.
- **Echo-aware transmit.** The canceller reports per frame whether the frame holds only echo. That is the case when the far end is audible and no near-end speech is found, during the warm-up, or while the reference is missing (for up to 1 s, 50 frames). For such a frame:
  - voice activation sees no voice, so the gate does not open for it;
  - the AGC applies its current gain without learning it (it still lowers the gain for a peak that would clip);
  - the noise floor is not updated.

  Push-to-talk still sends the frame, as suppressed as the other stages made it.
- **Reference gaps.** When the reference stream is not delivering, the canceller can do nothing about echo, so the frames count as echo-only for up to 1 s (see above) and then count as normal frames.
- **Latency.** While active the canceller adds a fixed **10 ms** to the capture path.
- **CPU.** About 0.34 ms per 20 ms frame on an i7-13620H.

**Diagnostics.** The second line under the setting is shown while the canceller runs. Its figures are published about every 0.5 s. The parts are joined by " · ", for example `Echo reduced by 24 dB · delay 63 ms · reference -23 dB`:

| Part | Meaning |
|---|---|
| `Echo reduced by N dB` | How much quieter the sent signal was than the microphone in the recent frames where only the far end was heard (shown from 1 dB). |
| `No echo heard yet` | No such frames yet, or less than 1 dB of reduction. |
| `delay N ms` | The delay between the reference and the microphone is locked at N ms. |
| `delay not found` | No stable delay yet. |
| `reference N dB` | The level of the reference (shown when above -70 dBFS). |
| `no reference` | The reference stream is not delivering, or it is silent for 200 ms while the app plays sound (the loopback is on another device than the output). The frames then count as echo for up to 1 s and the loopback is reopened on the output's device (at most every 3 s). |
| `N reference gaps` | How often the reference ran short (a count; shown after the first gap). |

Limits:

- It needs a few seconds of far-end speech to adapt, so the first words of an echo may get through.
- Heavily distorting speakers are only partly covered.
- Room echo longer than the 200 ms tail is not removed.
- **Double talk.** While the other person talks over you on distorting speakers, your voice is attenuated more (several dB). Headphones avoid this.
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
