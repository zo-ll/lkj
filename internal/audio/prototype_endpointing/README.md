# PROTOTYPE: end-of-speech detection (endpointing)

Throwaway. Not wired into `lkj`. Delete or graduate it.

```bash
make proto-endpoint
```

## The question

`lkj` today needs two presses of the toggle shortcut: one to start recording,
one to stop. The goal is one press (or eventually none) — recording ends by
itself when you stop talking, and the transcript pastes automatically.

That turns one number into the whole UX: **how long a pause means "I'm done"
rather than "I'm thinking"?** Too short and it cuts you off mid-sentence; too
long and auto-paste feels broken. No amount of reasoning on paper settles it —
it depends on this microphone, this room, and how this person talks.

So this prototype answers: **can a plain energy-based endpointer close an
utterance at the right moment, and what are the right numbers?**

## What it compares

Two strategies run simultaneously on the same audio, so every decision is a
side-by-side:

| Strategy | Speech line | Notes |
| --- | --- | --- |
| `adaptive` | learned noise floor + margin dB, never below a gate | Follows the room. Survives a fan spinning up or a noisy café. |
| `fixed` | one absolute dBFS line | Exactly the semantics of `ffmpeg -af silencedetect=n=<line>:d=<hangover>`, reimplemented in-process so both strategies can be compared frame-for-frame on one recording. |

One of them *drives* (cuts audio, transcribes, pastes); the other shadows it and
reports how differently it would have cut. Press `s` to swap.

The state machine (`endpointer.go`) is the portable part: pure, no I/O, no deps.
Its knobs:

- **hangover** — silence needed to close an utterance. The main dial.
- **onset** — speech needed to open one. Stops a door slam starting a recording.
- **min speech** — utterance must contain this much speech before hangover can
  close it. Stops a cough triggering a paste.
- **margin / gate** (adaptive) or **fixed line** — where speech starts.
- **max duration** — hard cap, not tunable from the TUI.

Two details worth watching, both in `main.go`:

- **preroll** (300ms) — audio kept from *before* onset, so the first word isn't
  clipped. Onset detection is inherently late.
- **tail** (250ms) — audio kept after speech stops, so the last word isn't
  clipped. The rest of the hangover silence is thrown away, which keeps whisper
  from hallucinating over dead air.

## Not prototyped here

- **WebRTC VAD** (cgo bindings) — frame-level speech/non-speech classifier,
  far more robust to non-speech noise than energy alone, ~free on CPU. Costs a
  cgo dependency, which breaks the pure-Go build.
- **Silero VAD** (ONNX) — best accuracy available, needs onnxruntime. Heavy for
  a tool whose whole pitch is "tiny".
- **Streaming whisper partials** — semantic endpointing ("that sounded like a
  finished sentence"). Real, and much slower.

Try energy first. If it's good enough for a quiet desk, the deps aren't worth it.

## Verdict

**Adaptive shipped**, in `internal/audio/endpoint.go`, with the defaults below.
The prototype stays for tuning against real speech, which has not happened yet
— these numbers were validated against synthetic audio and one real end-to-end
run, not against a person talking.

| Knob | Default |
| --- | --- |
| silence (hangover) | 900ms |
| onset | 120ms |
| min speech | 300ms |
| margin above floor | 9dB |
| gate | -55dB |
| max utterance | 60s |

Why adaptive over fixed/`silencedetect`: a fixed line fails outright when the
room's noise floor is louder than the threshold, because no frame is ever quiet
enough to count as silence and recording runs to the duration cap. Adaptive
degrades instead of breaking.

Two bugs this prototype's tests caught, both now fixed in the real code:

1. The noise floor needs a **ceiling** (-35dB), not just a basement. Speech
   starting on the very first frame otherwise initialises the floor at speech
   level, putting the speech line above the speech, and the first utterance is
   missed entirely.
2. While waiting for onset, the sample buffer must retain **preroll + onset
   window**, not just preroll. Trimming to the preroll alone eats 100ms of the
   very audio the preroll exists to protect.

Still open: energy tells loud from quiet, not speech from noise. If keyboard
clatter above the gate turns out to trigger onset in practice, the next rung is
WebRTC VAD or Silero.
