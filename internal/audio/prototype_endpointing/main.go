// PROTOTYPE — throwaway TUI shell. See README.md.
//
// Run with: make proto-endpoint
//
// Opens the microphone, streams raw PCM through two endpointers at once, and
// shows what each one decides. When the driving endpointer closes an utterance
// it cuts the WAV, optionally transcribes it, and optionally pastes it — so the
// end-to-end auto-paste latency is something you can feel, not just read.
package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/zo-ll/lkj/internal/config"
	"github.com/zo-ll/lkj/internal/output"
	"github.com/zo-ll/lkj/internal/stt"
)

const (
	sampleRate = 16000
	frameMS    = 20
	frameLen   = sampleRate / 1000 * frameMS

	prerollMS = 300 // audio kept before onset so the first word survives
	tailMS    = 250 // audio kept after speech stops so the last word survives
)

type event struct {
	at    time.Time
	lines []string
}

type transcriptResult struct {
	text    string
	err     error
	took    time.Duration
	pasteOK *bool
}

type app struct {
	adaptive *Endpointer
	fixed    *Endpointer
	driving  Strategy

	lastObs      Observation
	lastFixedObs Observation
	// fixedFiredAtMS is when the shadow endpointer closed, in the driver's
	// timebase, or -1 if it has not closed this utterance.
	fixedFiredAtMS int

	pcm         []int16
	pcmOffsetMS int

	transcribe bool
	paste      bool

	transcriber stt.Transcriber
	pasteSink   output.Sink
	pasteErr    error

	events  []event
	pending int
}

func main() {
	cfg, err := config.Load("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	frames, mic, err := openMic(ctx, cfg.RecordDevice)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open microphone: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		if mic.Process != nil {
			_ = mic.Process.Kill()
		}
	}()

	adaptiveParams := DefaultParams()
	fixedParams := DefaultParams()
	fixedParams.Strategy = Fixed
	fixedParams.HangoverMS = 1000 // ffmpeg silencedetect's usual d= value

	a := &app{
		adaptive:       New(adaptiveParams),
		fixed:          New(fixedParams),
		driving:        Adaptive,
		fixedFiredAtMS: -1,
		transcribe:     true,
		transcriber: stt.WhisperCPP{
			Bin:       cfg.WhisperBin,
			ModelPath: cfg.ModelPath,
			Language:  cfg.Language,
			Threads:   cfg.Threads,
		},
	}
	a.log("listening — say something")

	restore := rawMode()
	defer restore()
	keys := readKeys()
	results := make(chan transcriptResult, 4)
	redraw := time.NewTicker(100 * time.Millisecond)
	defer redraw.Stop()

	a.render()
	for {
		select {
		case frame, ok := <-frames:
			if !ok {
				restore()
				fmt.Println("\nmicrophone stream ended")
				return
			}
			a.pushFrame(frame, results)
		case key := <-keys:
			if key == 'q' || key == 3 {
				restore()
				fmt.Println()
				return
			}
			a.handleKey(key)
			a.render()
		case res := <-results:
			a.pending--
			a.logResult(res)
			a.render()
		case <-redraw.C:
			a.render()
		}
	}
}

// pushFrame is the whole prototype question in one function: feed both
// endpointers, and when the driver closes, act on it.
func (a *app) pushFrame(frame []int16, results chan<- transcriptResult) {
	a.pcm = append(a.pcm, frame...)

	adaptiveObs := a.adaptive.Push(frame)
	fixedObs := a.fixed.Push(frame)

	if fixedObs.Fired && a.fixedFiredAtMS < 0 {
		a.fixedFiredAtMS = a.fixed.EndOffsetMS()
	}

	driver, shadow := adaptiveObs, fixedObs
	driverEP := a.adaptive
	if a.driving == Fixed {
		driver, shadow = fixedObs, adaptiveObs
		driverEP = a.fixed
	}
	a.lastObs, a.lastFixedObs = adaptiveObs, fixedObs
	_ = shadow

	if !driver.Fired {
		return
	}

	endMS := driverEP.EndOffsetMS()
	if driver.SpeechMS > 0 {
		segment := a.cut(driver.OnsetAtMS, endMS)
		a.logUtterance(driver, endMS, len(segment))
		if a.transcribe && len(segment) > 0 {
			a.pending++
			go a.runTranscript(segment, results)
		}
	} else {
		a.log(fmt.Sprintf("closed with no speech (%s)", driver.Reason))
	}
	a.rearm()
}

// cut slices the utterance out of the rolling buffer, padded on both sides.
func (a *app) cut(onsetMS, endMS int) []int16 {
	start := msToSamples(onsetMS - prerollMS + a.pcmOffsetMS)
	end := msToSamples(endMS + tailMS + a.pcmOffsetMS)
	if start < 0 {
		start = 0
	}
	if end > len(a.pcm) {
		end = len(a.pcm)
	}
	if start >= end {
		return nil
	}
	return append([]int16(nil), a.pcm[start:end]...)
}

func (a *app) rearm() {
	a.adaptive.Rearm()
	a.fixed.Rearm()
	a.fixedFiredAtMS = -1
	keep := msToSamples(prerollMS)
	if len(a.pcm) > keep {
		a.pcm = append([]int16(nil), a.pcm[len(a.pcm)-keep:]...)
	}
	a.pcmOffsetMS = samplesToMS(len(a.pcm))
}

func (a *app) runTranscript(segment []int16, results chan<- transcriptResult) {
	started := time.Now()
	path, err := writeWAV(segment)
	if err != nil {
		results <- transcriptResult{err: err}
		return
	}
	defer os.Remove(path)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	text, err := a.transcriber.Transcribe(ctx, path)
	res := transcriptResult{text: strings.TrimSpace(text), err: err, took: time.Since(started)}
	if err == nil && res.text != "" && a.paste && a.pasteSink != nil {
		ok := a.pasteSink.Send(ctx, res.text) == nil
		res.pasteOK = &ok
	}
	results <- res
}

func (a *app) handleKey(key byte) {
	ap := a.adaptive.Params()
	fp := a.fixed.Params()
	defer func() {
		a.adaptive.SetParams(ap)
		a.fixed.SetParams(fp)
	}()

	switch key {
	case ' ':
		a.rearm()
		a.log("rearmed by hand")
	case 's':
		if a.driving == Adaptive {
			a.driving = Fixed
		} else {
			a.driving = Adaptive
		}
		a.rearm()
		a.log(fmt.Sprintf("%s is driving now", a.driving))
	case 'h':
		ap.HangoverMS = clampInt(ap.HangoverMS-100, 100, 5000)
		fp.HangoverMS = clampInt(fp.HangoverMS-100, 100, 5000)
	case 'H':
		ap.HangoverMS = clampInt(ap.HangoverMS+100, 100, 5000)
		fp.HangoverMS = clampInt(fp.HangoverMS+100, 100, 5000)
	case 'm':
		ap.MarginDB--
	case 'M':
		ap.MarginDB++
	case 'g':
		ap.GateDB--
	case 'G':
		ap.GateDB++
	case 'f':
		fp.ThresholdDB--
	case 'F':
		fp.ThresholdDB++
	case 'o':
		ap.OnsetMS = clampInt(ap.OnsetMS-20, 20, 1000)
		fp.OnsetMS = ap.OnsetMS
	case 'O':
		ap.OnsetMS = clampInt(ap.OnsetMS+20, 20, 1000)
		fp.OnsetMS = ap.OnsetMS
	case 'n':
		ap.MinSpeechMS = clampInt(ap.MinSpeechMS-100, 0, 5000)
		fp.MinSpeechMS = ap.MinSpeechMS
	case 'N':
		ap.MinSpeechMS = clampInt(ap.MinSpeechMS+100, 0, 5000)
		fp.MinSpeechMS = ap.MinSpeechMS
	case 't':
		a.transcribe = !a.transcribe
	case 'p':
		a.togglePaste()
	}
}

func (a *app) togglePaste() {
	if a.paste {
		a.paste = false
		return
	}
	if a.pasteSink == nil {
		sink, err := output.NewPaste()
		if err != nil {
			a.pasteErr = err
			a.log("paste unavailable: " + err.Error())
			return
		}
		a.pasteSink = sink
		a.pasteErr = nil
	}
	a.paste = true
	a.transcribe = true
}

// ---- rendering ----

const (
	bold  = "\x1b[1m"
	dim   = "\x1b[2m"
	reset = "\x1b[0m"
)

func (a *app) render() {
	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[H")

	fmt.Fprintf(&b, "%slkj endpointing prototype%s   %swhen has someone stopped talking?%s\r\n\r\n",
		bold, reset, dim, reset)

	obs := a.lastObs
	fmt.Fprintf(&b, "  %slevel%s %7.1f dB  %s\r\n", bold, reset, obs.DB, meter(obs.DB, obs.ThresholdDB))
	fmt.Fprintf(&b, "  %sfloor%s %7.1f dB  %sspeech line %.1f dB (adaptive) / %.1f dB (fixed)%s\r\n\r\n",
		bold, reset, obs.FloorDB, dim, a.lastObs.ThresholdDB, a.lastFixedObs.ThresholdDB, reset)

	b.WriteString(a.detectorLine("adaptive", a.adaptive, a.lastObs))
	b.WriteString(a.detectorLine("fixed   ", a.fixed, a.lastFixedObs))
	b.WriteString("\r\n")

	ap := a.adaptive.Params()
	fp := a.fixed.Params()
	fmt.Fprintf(&b, "  %stuning%s   hangover %dms   margin %.0fdB   gate %.0fdB   fixed line %.0fdB\r\n",
		bold, reset, ap.HangoverMS, ap.MarginDB, ap.GateDB, fp.ThresholdDB)
	fmt.Fprintf(&b, "           onset %dms   min speech %dms\r\n", ap.OnsetMS, ap.MinSpeechMS)
	fmt.Fprintf(&b, "  %sactions%s  transcribe %s   paste %s%s\r\n\r\n",
		bold, reset, onOff(a.transcribe), onOff(a.paste), pendingNote(a.pending))

	fmt.Fprintf(&b, "  %sevents%s\r\n", bold, reset)
	for _, e := range a.events {
		for i, line := range e.lines {
			stamp := e.at.Format("15:04:05")
			if i > 0 {
				stamp = "        "
			}
			fmt.Fprintf(&b, "  %s%s%s  %s\r\n", dim, stamp, reset, line)
		}
	}
	b.WriteString("\r\n")

	fmt.Fprintf(&b, "  %s[q]%s quit  %s[space]%s rearm  %s[s]%s swap driver  %s[t]%s transcribe  %s[p]%s paste\r\n",
		bold, reset, bold, reset, bold, reset, bold, reset, bold, reset)
	fmt.Fprintf(&b, "  %s[h/H]%s hangover  %s[m/M]%s margin  %s[g/G]%s gate  %s[f/F]%s fixed line  %s[o/O]%s onset  %s[n/N]%s min speech\r\n",
		bold, reset, bold, reset, bold, reset, bold, reset, bold, reset, bold, reset)

	fmt.Print(b.String())
}

func (a *app) detectorLine(name string, ep *Endpointer, obs Observation) string {
	marker := " "
	if (name[0] == 'a') == (a.driving == Adaptive) {
		marker = "*"
	}
	silence := fmt.Sprintf("%d/%dms", obs.TrailingMS, ep.Params().HangoverMS)
	if obs.Phase != Speaking {
		silence = dim + "—" + reset
	}
	return fmt.Sprintf("  %s%s %s%s  phase %-9s speech %5dms  silence %s\r\n",
		bold, marker, name, reset, obs.Phase, obs.SpeechMS, silence)
}

func meter(db, threshold float64) string {
	const width = 34
	pos := func(v float64) int {
		return clampInt(int((v+70)/70*width), 0, width)
	}
	level := pos(db)
	line := pos(threshold)
	var b strings.Builder
	for i := 0; i < width; i++ {
		switch {
		case i == line:
			b.WriteString("|")
		case i < level:
			b.WriteString("=")
		default:
			b.WriteString(" ")
		}
	}
	return "[" + b.String() + "]"
}

func (a *app) log(line string) {
	a.events = append(a.events, event{at: time.Now(), lines: []string{line}})
	a.trimEvents()
}

func (a *app) logUtterance(obs Observation, endMS, samples int) {
	lines := []string{fmt.Sprintf("closed: %.1fs speech, cut %.1fs of audio (%s)",
		float64(obs.SpeechMS)/1000, float64(samples)/sampleRate, obs.Reason)}
	switch {
	case a.fixedFiredAtMS < 0:
		lines = append(lines, dim+"the other strategy had not fired yet"+reset)
	default:
		delta := a.fixedFiredAtMS - endMS
		other := "fixed"
		if a.driving == Fixed {
			other = "adaptive"
		}
		lines = append(lines, fmt.Sprintf("%s%s would have cut %+dms from here%s", dim, other, delta, reset))
	}
	a.events = append(a.events, event{at: time.Now(), lines: lines})
	a.trimEvents()
}

func (a *app) logResult(res transcriptResult) {
	if res.err != nil {
		a.log("transcribe failed: " + res.err.Error())
		return
	}
	if res.text == "" {
		a.log(fmt.Sprintf("transcribed in %dms: %s(nothing)%s", res.took.Milliseconds(), dim, reset))
		return
	}
	line := fmt.Sprintf("transcribed in %dms: %q", res.took.Milliseconds(), res.text)
	if res.pasteOK != nil {
		if *res.pasteOK {
			line += " → pasted"
		} else {
			line += " → paste failed"
		}
	}
	a.log(line)
}

func (a *app) trimEvents() {
	const keep = 5
	if len(a.events) > keep {
		a.events = a.events[len(a.events)-keep:]
	}
}

// ---- microphone, terminal, WAV ----

func openMic(ctx context.Context, device string) (<-chan []int16, *exec.Cmd, error) {
	if device == "" {
		device = "default"
	}
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "pulse", "-i", device,
		"-ar", fmt.Sprint(sampleRate), "-ac", "1",
		"-f", "s16le", "-")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}

	frames := make(chan []int16, 64)
	go func() {
		defer close(frames)
		reader := bufio.NewReaderSize(stdout, frameLen*2*8)
		raw := make([]byte, frameLen*2)
		for {
			if _, err := io.ReadFull(reader, raw); err != nil {
				return
			}
			frame := make([]int16, frameLen)
			for i := range frame {
				frame[i] = int16(binary.LittleEndian.Uint16(raw[i*2:]))
			}
			frames <- frame
		}
	}()
	return frames, cmd, nil
}

func rawMode() func() {
	run := func(args ...string) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = os.Stdin
		_ = cmd.Run()
	}
	run("-icanon", "-echo", "min", "1")
	return func() {
		run("sane")
		fmt.Print("\x1b[0m")
	}
}

func readKeys() <-chan byte {
	keys := make(chan byte, 8)
	go func() {
		buf := make([]byte, 1)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(keys)
				return
			}
			if n > 0 {
				keys <- buf[0]
			}
		}
	}()
	return keys
}

func writeWAV(samples []int16) (string, error) {
	f, err := os.CreateTemp("", "lkj-proto-*.wav")
	if err != nil {
		return "", err
	}
	path := f.Name()
	dataLen := len(samples) * 2
	header := []any{
		[]byte("RIFF"), uint32(36 + dataLen), []byte("WAVEfmt "),
		uint32(16), uint16(1), uint16(1), uint32(sampleRate),
		uint32(sampleRate * 2), uint16(2), uint16(16),
		[]byte("data"), uint32(dataLen),
	}
	w := bufio.NewWriter(f)
	for _, field := range header {
		if b, ok := field.([]byte); ok {
			if _, err := w.Write(b); err != nil {
				f.Close()
				return "", err
			}
			continue
		}
		if err := binary.Write(w, binary.LittleEndian, field); err != nil {
			f.Close()
			return "", err
		}
	}
	if err := binary.Write(w, binary.LittleEndian, samples); err != nil {
		f.Close()
		return "", err
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return "", err
	}
	return path, f.Close()
}

func msToSamples(ms int) int { return ms * sampleRate / 1000 }
func samplesToMS(n int) int  { return n * 1000 / sampleRate }
func onOff(v bool) string    { return map[bool]string{true: "ON", false: "off"}[v] }
func pendingNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("   %s(%d transcribing…)%s", dim, n, reset)
}

func clampInt(v, lo, hi int) int {
	return int(math.Min(math.Max(float64(v), float64(lo)), float64(hi)))
}
