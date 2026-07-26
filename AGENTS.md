# Agent handoff: lkj

## Current direction

`lkj` is a Go rewrite of an old Python prototype.

Project identity:

> Tiny local voice input bridge for any agent/tool/runtime.

Core flow:

```text
trigger -> record audio -> local STT -> route transcript to sink
```

Important constraints:

- Do not make `lkj` depend on `oi` or any specific agent runtime.
- Do not frame it as Go-agents-only.
- Integration should be protocol-first: HTTP, WebSocket, stdout/stdin, files, subprocess pipes.
- CPU-only support is first-class.
- `whisper.cpp` is the first target backend.
- Frontend must stay separate from core pipeline.

## Current implementation

Language: Go

Module:

```text
github.com/zo-ll/lkj
```

Current files:

```text
cmd/lkj             CLI
internal/audio      audio source interface; WAV and command-backed recorders;
                    adaptive endpointer and streaming PCM capture
internal/config     JSON config loader
internal/stt        Transcriber interface; whisper.cpp subprocess backend
internal/output     Sink interface; stdout/file/HTTP/clipboard/type sinks and notifications
internal/pipeline   source -> transcriber -> sink orchestration
internal/daemon     local socket daemon and toggle state machine
```

Working command shape:

```bash
go build -o bin/lkj ./cmd/lkj

bin/lkj once \
  --file sample.wav \
  --model /path/to/ggml-base.en.bin \
  --whisper-bin /path/to/whisper-cli \
  --out stdout
```

`once --seconds` records through ffmpeg, arecord, or SoX. `once --auto` records
one utterance and stops when the speaker stops. `start` launches the background
daemon; `toggle` opens an utterance, which auto-stop closes on its own (a second
toggle still closes it early).

Auto-stop streams raw PCM from the recorder instead of letting it write a WAV,
so `internal/audio.Endpointer` can watch frame energy as it arrives. The
speech line is adaptive (noise floor + margin, floored by a gate) because a
fixed threshold never detects silence in a room noisier than the threshold.
`internal/audio/prototype_endpointing` is a throwaway tuning TUI for it.

## Toolchain floor

Build with a current Go release. `lkj` has no third-party modules, so its only
dependency surface is the Go standard library, and a stale toolchain is the
project's most likely source of known vulnerabilities. An audit on 2026-07-26
found three reachable stdlib advisories (GO-2026-5856, GO-2026-5039,
GO-2026-5037) in a build made with Go 1.26.3; all are fixed by 1.26.4/1.26.5.

`go.mod` deliberately does not pin a `toolchain` directive: naming a release
that does not exist on a contributor's machine turns a warning into a hard
build failure. CI runs `govulncheck` on `stable` instead, and `make vulncheck`
runs the same check locally.

## Verified commands

Before handoff, this worked:

```bash
go test ./...
go build -o bin/lkj ./cmd/lkj
./bin/lkj version
./bin/lkj doctor
```

## Docs to read first

1. `README.md` - project identity and usage.
2. `ROADMAP.md` - milestones.
3. `docs/frontend.md` - frontend/hotkey/UI considerations.
4. GitHub issues - current work queue.

## Current GitHub issues

Known issues created:

- #2 Define STT backend abstraction
- #3 Add whisper.cpp backend
- #4 Define output target abstraction
- #5 Add HTTP webhook output for agent integrations
- #6 Plan cross-platform desktop support
- #7 Implement Go microphone recording
- #8 Design generic agent integration contracts
- #9 Design frontend modes and trigger architecture
- #10 Implement listen mode with push-to-talk semantics
- #11 Evaluate frontend wrapper options

Some early issues (#2-#5) overlap with scaffold work and may need closing/updating after review.

## Best next tasks

Recommended next task:

1. Tune auto-stop against real speech with `make proto-endpoint`, then fold the
   numbers into `audio.DefaultEndpointParams` and delete the prototype.
2. Improve device listing and input diagnostics.
3. Improve whisper.cpp structured output parsing.
4. Add tests for CLI error and setup paths.

Alternative next task:

1. Improve `whisper.cpp` backend output parsing.
2. Document installing/building whisper.cpp.
3. Add model path discovery/config helpers.

Frontend task later:

1. Implement `lkj listen`.
2. Add hotkey abstraction.
3. Support hold-to-talk and toggle-to-talk.
4. Keep platform-specific hotkey code isolated.

## Trust boundary

Subprocess helpers resolved through `PATH` are trusted code: replacing one
grants microphone and transcript access. This is inherent to the
subprocess-helper design and is the price of a zero-dependency module. Keep
untrusted values out of shells — pass them as separate arguments, and put
transcript text after `--`. Prefer configured absolute paths for helpers.

## Design notes

Keep these layers separate:

```text
frontend trigger layer
core record/transcribe/route pipeline
output sink layer
```

Do not bake GUI, tray, hotkeys, or any one agent protocol into the core.

The core should be usable from:

- CLI
- daemon/listen mode
- local HTTP server
- future web UI
- future native wrapper
- arbitrary external agents/tools

## Frontend stance

Likely UX direction:

- CLI first.
- Daemon + global hotkey for daily use.
- Local server API for agents/tools.
- Local web UI for first visual frontend.
- Tauri/Wails/Fyne decision later.

Recommended hotkey behavior:

- one press to start, auto-stop to finish (implemented).
- hold-to-talk default if feasible.
- toggle-to-talk as option.
- cancel current recording action.

## Avoid

- Reintroducing Python stack as primary implementation.
- Making Parakeet/NVIDIA required.
- Making `oi` a dependency.
- Making only Go agents first-class.
- Starting with GUI before core recording/STT/sink pipeline works.
