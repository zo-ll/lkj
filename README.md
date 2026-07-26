# lkj

Tiny local voice input bridge for agents.

`lkj` is being rewritten in Go. The old Python/Linux/Parakeet prototype is kept in git history, but the project direction is now:

```text
microphone or wav -> local STT backend -> transcript -> agent/output sink
```

Designed as a standalone tool: agents can consume its transcripts over generic sinks like stdout, HTTP, WebSocket, or stdin. No specific agent runtime should be required.

## Goals

- CPU-only support as a first-class path.
- Go binary, no Python environment.
- Local speech-to-text by default.
- `whisper.cpp` backend first.
- `ggml-tiny.en.bin` is the recommended first model on memory-constrained machines.
- Protocol-first integration for any agent/tool/runtime.
- CLI/daemon/server before GUI.
- Cross-platform design.

## Current scaffold

Implemented now:

- Go module skeleton.
- CLI entrypoint.
- Config loader.
- STT backend interface.
- `whisper.cpp` subprocess backend.
- Command-backed microphone recording with `ffmpeg`, `arecord`, or SoX `rec`.
- Output sink interface.
- stdout, file, and HTTP sinks.
- Pipeline for `wav -> transcript -> sink`.
- `setup` command for local config.
- `doctor` checks for runtime dependencies.
- Basic silence/music-caption suppression for Whisper hallucinations.
- Background daemon with local `toggle`, `cancel`, `status`, and `stop` controls.
- Adaptive end-of-speech detection, so one toggle records and delivers an utterance.
- Direct paste into the focused application, preserving Unicode and keyboard layouts.
- Clipboard output on Linux, macOS, and Windows.
- Desktop notifications for recording, transcription, clipboard delivery, and errors.
- Portal-backed active-window typing on KDE/GNOME Wayland through `eitype`.
- Optional raw active-window typing on X11 through `/dev/uinput` or `xdotool`.

Not implemented yet:

- push-to-talk hotkeys.
- generic agent adapters.
- bundled whisper.cpp binaries/models.

Microphone recording is implemented through local recorder commands. Prefer `ffmpeg` for cross-platform use, or install a platform fallback:

- `ffmpeg` on Linux/macOS/Windows.
- `arecord` on Linux.
- `rec` from SoX.

## Quick start

Build:

```bash
go build -o bin/lkj ./cmd/lkj
```

Install for the current user:

```bash
make install
```

For focused-app insertion on KDE or GNOME Wayland, install the small
portal-backed typing helper:

```bash
cargo install eitype
```

The first daemon start opens the desktop's Remote Control authorization dialog
before recording begins. Approve it with session restoration enabled; later
starts and utterances reuse that permission.

This installs `lkj` to `~/.local/bin/lkj` by default. Make sure `~/.local/bin` is on `PATH`:

```bash
export PATH="$HOME/.local/bin:$PATH"
lkj version
```

Use a custom install directory:

```bash
LKJ_INSTALL_DIR=/custom/bin make install
```

Uninstall:

```bash
make uninstall
```

Update by pulling the repo and running `make install` again.

Transcribe an existing WAV with `whisper.cpp`:

```bash
bin/lkj once \
  --file sample.wav \
  --model /path/to/ggml-tiny.en.bin \
  --whisper-bin /path/to/whisper-cli \
  --threads 2 \
  --out stdout
```

Write a local config using discovered paths:

```bash
bin/lkj setup
```

Check dependencies and config:

```bash
bin/lkj doctor
```

Optionally test microphone capture during doctor:

```bash
bin/lkj doctor --record-test 2
```

Record microphone audio first, then transcribe it:

```bash
bin/lkj once --seconds 5
```

Record one utterance, ending when you stop talking:

```bash
bin/lkj once --auto
```

## Voice input daemon

The daemon records from the configured device, transcribes locally, and inserts
the result into the focused application. You can start it explicitly:

```bash
lkj start
lkj status
```

Toggle once to start recording. Recording ends by itself when you stop
talking, and the transcript goes straight to the sink:

```bash
lkj toggle
# speak, then pause
```

Toggling again still stops the recording immediately, so a long pause you want
to keep is never a trap.

### Auto-stop

Auto-stop watches the microphone as it records and closes the utterance once
you have been quiet for `auto_stop_silence_ms` (2000ms by default).

Pressing the toggle shortcut ends an utterance immediately, and that is the
intended way to finish: you know you are done, the endpointer has to guess. A
thinking pause and an end-of-sentence pause are the same length, so any window
short enough to feel prompt also cuts you off mid-thought. The window is the
safety net for when you forget, not the primary trigger.

Set `vad_model_path` to use Silero speech detection, which decides whether
audio is *speech* rather than whether it is loud. Frame energy cannot endpoint
on a microphone whose noise floor reaches speech level: on an internal laptop
mic, a quarter of silent frames read as speech at any usable threshold, so an
utterance never closed. Silero found no speech at all in the same audio.

whisper.cpp ships the model, so no extra dependency is needed:

```bash
cd /path/to/whisper.cpp && ./models/download-vad-model.sh silero-v5.1.2
```

```json
"vad_model_path": "/path/to/whisper.cpp/models/ggml-silero-v5.1.2.bin",
"vad_bin": "/path/to/whisper.cpp/build/bin/whisper-vad-speech-segments"
```

Without it, endpointing falls back to frame energy: the speech line sits
`auto_stop_margin_db` above the room's learned noise floor, never dropping
below `auto_stop_gate_db`. `lkj doctor` reports which detector is active.

Short bursts are ignored: a cough clears the onset bar but never accumulates
enough speech to deliver a transcript, and a pause in the middle of a sentence
is shorter than the silence window, so it does not split an utterance. Audio
from just before onset and just after speech stops is kept, so neither the
first nor the last word is clipped.

Tune it in config, or per run:

```bash
lkj listen --silence-ms 1500     # more thinking time
lkj listen --no-auto-stop        # back to two toggles
```

Transcribe a single utterance without the daemon:

```bash
lkj once --auto
```

To find your own numbers, `make proto-endpoint` runs a live tuning TUI against
your microphone. See `internal/audio/prototype_endpointing`.

Cancel the current recording without transcribing, or stop the daemon:

```bash
lkj cancel
lkj stop
```

`lkj listen` runs the same service in the foreground for debugging. Daemon logs
are written to `~/.cache/lkj/daemon.log`, private to your user and capped at
5MB with one generation of history.

The log records when the microphone was live and how long each transcript was,
but **not what was said**. Pass `--log-transcripts` (or set `log_transcripts`)
to include the text while debugging — the log has no expiry, so that records
everything dictated, including anything spoken into a password field. The control socket defaults to
`$XDG_RUNTIME_DIR/lkj.sock`; override it with `--socket` or `LKJ_SOCKET`.

### Bind a global toggle shortcut

On KDE Plasma:

```bash
make install-shortcut
```

This installs a KDE application shortcut for `Ctrl+Alt+B`. You can inspect or
change it under **System Settings → Keyboard → Shortcuts**. The equivalent
manual shortcut command is `~/.local/bin/lkj toggle`.

Press the shortcut and speak. Recording ends when you stop talking; press the
shortcut again to end it sooner. The first press after login starts the daemon
automatically and begins recording. Notifications show each
state change, and the transcript is pasted into the app that still has focus.

Direct insertion is the daemon default. On KDE/GNOME Wayland it uses `eitype`,
the desktop RemoteDesktop portal, and the compositor's active keyboard layout;
it does not overwrite the clipboard. To copy without inserting, start it with
`lkj start --out clipboard`. `lkj doctor` reports whether focused-app insertion
is available.

Raw key-by-key output remains available with `lkj start --out type`. On X11,
the native `/dev/uinput` fallback uses a US key mapping; prefer the default
portal-backed output on Wayland for layout-aware Unicode text.

Send transcript to an agent HTTP endpoint:

```bash
bin/lkj once \
  --file sample.wav \
  --model /path/to/ggml-tiny.en.bin \
  --out http \
  --url http://localhost:8765/input
```

HTTP body:

```json
{"text":"transcribed text"}
```

The request body is transcribed speech, so the sink is strict about where it
sends it: only `http` and `https`, redirects refused so an endpoint cannot have
a transcript re-sent elsewhere, and plaintext only to loopback unless
`http_allow_insecure` is set. Use `http_headers` for credentials rather than
putting them in `http_url`.

## Commands

```bash
lkj version
lkj once --file input.wav --model model.bin --out stdout
lkj once --seconds 5
lkj once --auto
lkj start
lkj toggle
lkj status
lkj cancel
lkj stop
lkj listen
lkj setup
lkj doctor
```

`once --seconds` records microphone audio to a temporary WAV before
transcription. `once --auto` records until you stop talking instead.

## Config

Default path:

```text
~/.config/lkj/config.json
```

Example:

```json
{
  "stt_backend": "whispercpp",
  "whisper_bin": "whisper-cli",
  "model_path": "models/ggml-tiny.en.bin",
  "threads": 2,
  "record_device": "default",
  "output": "stdout",
  "http_url": "http://localhost:8765/input",
  "auto_stop": true,
  "auto_stop_silence_ms": 2000,
  "auto_stop_margin_db": 9,
  "auto_stop_gate_db": -55,
  "auto_stop_max_seconds": 60
}
```

The config is written 0600: `http_url` commonly carries a token. Transcript
files from the `file` sink are created 0600 for the same reason — they contain
transcribed speech.

CLI flags override config.

Auto-stop keys are described under [Auto-stop](#auto-stop). Set `auto_stop` to
`false` to go back to starting and stopping with two toggles.

Use `threads` / `--threads` to limit `whisper.cpp` CPU usage on constrained machines. Start with `ggml-tiny.en.bin` and a low thread count like `2`. Larger models such as `base.en` may be too heavy on memory-constrained systems.

## Security notes

`lkj` handles a live microphone and the text of everything you dictate, so it
is worth being explicit about what it trusts and what it writes down.

**Helpers on `PATH` are trusted code.** Recording, clipboard, notifications,
typing, VAD and speech-to-text all run as subprocesses resolved through `PATH`
(`ffmpeg`, `arecord`, `wl-copy`, `eitype`, `notify-send`, `whisper-cli`,
`whisper-vad-speech-segments`). Anyone who can prepend a directory to the
daemon's `PATH` can substitute one and gain the microphone and your
transcripts. This follows from building on subprocess helpers, which is what
keeps the dependency surface at zero. Prefer absolute paths in the config —
`whisper_bin`, `model_path`, `vad_bin`, `vad_model_path` all accept them — and
make sure any launcher or unit file starts the daemon with a trusted `PATH`.

Untrusted values are never interpolated into a shell. Transcript text, device
names, model paths and URLs are all passed as separate arguments, and the
transcript is passed after `--` so text beginning with a dash cannot be read as
an option.

**What gets written to disk**

| Path | Mode | Contents |
| --- | --- | --- |
| `~/.config/lkj/config.json` | 0600 | may include credentials in `http_url` |
| `~/.cache/lkj/daemon.log` | 0600 | timings and transcript lengths; text only with `--log-transcripts` |
| `$TMPDIR/lkj-*.wav` | 0600 | recorded audio, removed once transcribed |
| file sink output | 0600 | transcribed speech |

## Architecture

```text
cmd/lkj             CLI
internal/config     JSON config
internal/audio      recorder interface, wav source, endpointer, streaming capture
internal/stt        transcriber interface + whisper.cpp backend
internal/output     sinks: stdout/file/http/clipboard/paste/type
internal/pipeline   orchestration
```

Core interfaces:

```go
type Transcriber interface {
    Transcribe(ctx context.Context, wavPath string) (string, error)
}

type Sink interface {
    Send(ctx context.Context, text string) error
}
```

## Roadmap

See [ROADMAP.md](ROADMAP.md).

Frontend/UX notes live in [docs/frontend.md](docs/frontend.md).
