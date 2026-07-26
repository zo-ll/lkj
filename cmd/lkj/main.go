package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/zo-ll/lkj/internal/audio"
	"github.com/zo-ll/lkj/internal/config"
	"github.com/zo-ll/lkj/internal/daemon"
	"github.com/zo-ll/lkj/internal/output"
	"github.com/zo-ll/lkj/internal/pipeline"
	"github.com/zo-ll/lkj/internal/stt"
)

const version = "0.1.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return nil
	}

	switch args[0] {
	case "version":
		fmt.Println(version)
		return nil
	case "doctor":
		return doctor(args[1:])
	case "setup":
		return setup(args[1:])
	case "once":
		return once(args[1:])
	case "listen":
		return listen(args[1:])
	case "start":
		return daemonStart(args[1:])
	case "toggle", "status", "stop", "cancel":
		return daemonCommand(args[0], args[1:])
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func usage() {
	fmt.Print(`lkj - tiny local voice input bridge for agents

Usage:
  lkj version
  lkj doctor [--config path] [--record-test seconds]
  lkj setup [--config path]
  lkj once --file input.wav --model model.bin [options]
  lkj once --seconds 5 --model model.bin [options]
  lkj once --auto --model model.bin [options]
  lkj listen [--out paste] [options]
  lkj start [listen options]
  lkj toggle [--socket path]
  lkj status [--socket path]
  lkj cancel [--socket path]
  lkj stop [--socket path]

Options for once:
  --config path        config file path
  --file path          input wav file
  --seconds n          record microphone for n seconds
  --auto               record until you stop talking
  --silence-ms n       pause that ends an utterance (default 2000)
  --device name        recorder input device
  --backend name       stt backend (whispercpp)
  --whisper-bin path   whisper.cpp CLI binary
  --model path         whisper.cpp ggml model path
  --language code      optional language code
  --threads n          whisper.cpp worker threads
  --out name           output sink: stdout, paste, clipboard, type, http, file
  --url url            HTTP sink URL
  --file-out path      file sink path

Options for listen and start:
  all of the above, plus
  --socket path        daemon socket path
  --no-auto-stop       record until the toggle shortcut is pressed again
  --log-transcripts    record every transcript in the daemon log (off by default)
`)
}

func listen(args []string) error {
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path")
	socket := fs.String("socket", daemon.DefaultSocket(), "daemon socket path")
	device := fs.String("device", "", "recorder input device")
	backend := fs.String("backend", "", "stt backend")
	whisperBin := fs.String("whisper-bin", "", "whisper.cpp binary")
	model := fs.String("model", "", "model path")
	language := fs.String("language", "", "language code")
	threads := fs.Int("threads", 0, "whisper.cpp worker threads")
	out := fs.String("out", "paste", "output sink")
	url := fs.String("url", "", "http output url")
	fileOut := fs.String("file-out", "", "file output path")
	noAutoStop := fs.Bool("no-auto-stop", false, "record until the toggle shortcut is pressed again")
	silenceMS := fs.Int("silence-ms", 0, "pause that ends an utterance")
	logTranscripts := fs.Bool("log-transcripts", false, "record every transcript in the daemon log")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	applyOverrides(&cfg, *backend, *whisperBin, *model, *language, *threads, *device, *out, *url, *fileOut)
	applyAutoStopOverrides(&cfg, *noAutoStop, *silenceMS)
	transcriber, err := buildTranscriber(cfg)
	if err != nil {
		return err
	}
	sink, err := buildSink(cfg)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if *logTranscripts {
		cfg.LogTranscripts = true
	}
	server := &daemon.Server{
		Socket:         *socket,
		Device:         cfg.RecordDevice,
		Transcriber:    transcriber,
		Sink:           sink,
		Notify:         output.Notify,
		LogTranscripts: cfg.LogTranscripts,
	}
	if cfg.LogTranscripts {
		fmt.Println("log_transcripts", "on: every transcript is written to the daemon log")
	}
	fmt.Println("lkj listening at", *socket)
	fmt.Println("output", cfg.Output)
	if cfg.AutoStop {
		params := endpointParams(cfg)
		vad, err := buildVAD(cfg)
		if err != nil {
			return err
		}
		server.StartRecording = func(ctx context.Context, device string) (daemon.Recording, error) {
			return audio.StartStream(ctx, audio.StreamOptions{Device: device, Endpoint: params, VAD: vad})
		}
		detector := "energy"
		if vad != nil {
			detector = "silero vad"
		}
		fmt.Println("auto_stop", fmt.Sprintf("on (%s, %dms of silence ends an utterance)", detector, params.SilenceMS))
		fmt.Println("run `lkj toggle` to start recording; it stops when you stop talking")
	} else {
		fmt.Println("auto_stop", "off")
		fmt.Println("run `lkj toggle` to start and stop recording")
	}
	return server.Serve(ctx)
}

// buildVAD returns the Silero detector when one is configured, or nil to fall
// back to energy endpointing.
func buildVAD(cfg config.Config) (*audio.SileroVAD, error) {
	if cfg.VADModelPath == "" {
		return nil, nil
	}
	vad := &audio.SileroVAD{
		Bin:       valueOrDefault(cfg.VADBin, "whisper-vad-speech-segments"),
		ModelPath: cfg.VADModelPath,
		Threshold: cfg.VADThreshold,
		Threads:   cfg.Threads,
	}
	if err := vad.Validate(); err != nil {
		return nil, err
	}
	return vad, nil
}

// endpointParams maps config onto the endpointer, leaving anything unset at
// the tuned defaults in package audio.
func endpointParams(cfg config.Config) audio.EndpointParams {
	params := audio.DefaultEndpointParams()
	if cfg.AutoStopSilenceMS > 0 {
		params.SilenceMS = cfg.AutoStopSilenceMS
	}
	if cfg.AutoStopMarginDB != 0 {
		params.MarginDB = cfg.AutoStopMarginDB
	}
	if cfg.AutoStopGateDB != 0 {
		params.GateDB = cfg.AutoStopGateDB
	}
	if cfg.AutoStopMaxSeconds > 0 {
		params.MaxUtteranceMS = cfg.AutoStopMaxSeconds * 1000
	}
	return params
}

func applyAutoStopOverrides(cfg *config.Config, noAutoStop bool, silenceMS int) {
	if noAutoStop {
		cfg.AutoStop = false
	}
	if silenceMS > 0 {
		cfg.AutoStopSilenceMS = silenceMS
	}
}

func daemonCommand(command string, args []string) error {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	socket := fs.String("socket", daemon.DefaultSocket(), "daemon socket path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	response, err := sendDaemonCommand(command, *socket, daemon.Send, daemonStart)
	if err != nil {
		return err
	}
	if response.Error != "" {
		return errors.New(response.Error)
	}
	fmt.Println(response.State, response.Message)
	return nil
}

type daemonSender func(context.Context, string, string) (daemon.Response, error)

func sendDaemonCommand(command, socket string, send daemonSender, start func([]string) error) (daemon.Response, error) {
	sendOnce := func() (daemon.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return send(ctx, socket, command)
	}

	response, err := sendOnce()
	if err == nil || command != "toggle" {
		return response, err
	}

	// A desktop shortcut should be sufficient to use lkj after login. Start the
	// daemon on the first toggle instead of requiring a separate startup step.
	if startErr := start([]string{"--socket", socket}); startErr != nil {
		return daemon.Response{}, fmt.Errorf("connect to daemon: %v; start daemon: %w", err, startErr)
	}
	return sendOnce()
}

func daemonStart(args []string) error {
	socket := daemonSocketArg(args)
	checkCtx, checkCancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_, runningErr := daemon.Send(checkCtx, socket, "status")
	checkCancel()
	if runningErr == nil {
		fmt.Println("already running", socket)
		return nil
	}

	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	logDir := filepath.Join(cacheDir, "lkj")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(logDir, "daemon.log")
	logFile, err := openDaemonLog(logPath)
	if err != nil {
		return err
	}
	cmd := exec.Command(executable, append([]string{"listen"}, args...)...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	detachProcess(cmd)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return err
	}
	_ = cmd.Process.Release()
	_ = logFile.Close()

	// The first focused-input startup may wait for the user to approve the
	// desktop Remote Control portal. Subsequent starts restore that grant and
	// normally complete in well under a second.
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		response, err := daemon.Send(ctx, socket, "status")
		cancel()
		if err == nil {
			fmt.Println("started", response.State)
			fmt.Println("socket", socket)
			fmt.Println("log", logPath)
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon did not start; inspect %s", logPath)
}

// maxLogBytes caps the daemon log. It records what was said and when, so it
// must not grow without bound.
const maxLogBytes = 5 << 20

// openDaemonLog opens the log for appending, keeping it private to the user.
// The log describes when the microphone was live and, when transcript logging
// is enabled, what was said.
func openDaemonLog(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("daemon log %s is a symbolic link; refusing to write through it", path)
		}
		if info.Size() > maxLogBytes {
			// One generation of history is enough to debug a failure that
			// just happened.
			_ = os.Rename(path, path+".1")
			_ = os.Chmod(path+".1", 0o600)
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	// A log created before this ran may still be world-readable.
	if err := os.Chmod(path, 0o600); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

func daemonSocketArg(args []string) string {
	for i, arg := range args {
		if arg == "--socket" && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(arg, "--socket=") {
			return strings.TrimPrefix(arg, "--socket=")
		}
	}
	return daemon.DefaultSocket()
}

func doctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path")
	recordTest := fs.Float64("record-test", 0, "record microphone test seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	fmt.Println("lkj", version)
	fmt.Println("config_path", valueOrDefault(*cfgPath, config.DefaultPath()))
	fmt.Println("stt_backend", cfg.STTBackend)
	fmt.Println("whisper_bin", cfg.WhisperBin)
	fmt.Println("model_path", cfg.ModelPath)
	fmt.Println("threads", cfg.Threads)
	fmt.Println("record_device", cfg.RecordDevice)
	fmt.Println("output", cfg.Output)
	fmt.Println("auto_stop", cfg.AutoStop)
	if cfg.AutoStop {
		fmt.Println("auto_stop_silence_ms", endpointParams(cfg).SilenceMS)
	}
	fmt.Println()

	issues := 0
	issues += printVADCheck(cfg)
	issues += printCommandCheck("ffmpeg", "ffmpeg")
	issues += printPathCheck("whisper_bin", cfg.WhisperBin, true)
	issues += printPathCheck("model_path", cfg.ModelPath, false)
	if err := output.CheckType(); err != nil {
		fmt.Println("warn", "typing_output", err)
	} else {
		fmt.Println("ok", "typing_output")
	}
	if err := output.CheckClipboard(); err != nil {
		fmt.Println("warn", "clipboard_output", err)
	} else {
		fmt.Println("ok", "clipboard_output")
	}
	if err := output.CheckPaste(); err != nil {
		fmt.Println("warn", "paste_output", err)
	} else {
		fmt.Println("ok", "paste_output")
	}
	if err := output.CheckNotifications(); err != nil {
		fmt.Println("warn", "notifications", err)
	} else {
		fmt.Println("ok", "notifications")
	}
	if strings.Contains(filepath.Base(cfg.ModelPath), "base.en") {
		fmt.Println("warn model_memory base.en previously OOM-killed this machine; prefer ggml-tiny.en.bin")
	}
	if cfg.RecordDevice != "" {
		issues += printDeviceCheck(cfg.RecordDevice)
	} else {
		fmt.Println("warn record_device not configured; run `lkj setup` or pass --device")
	}
	if *recordTest > 0 {
		issues += printRecordCheck(*recordTest, cfg.RecordDevice)
	}
	if issues > 0 {
		return fmt.Errorf("doctor found %d issue(s)", issues)
	}
	return nil
}

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path")
	whisperBin := fs.String("whisper-bin", discoverWhisperBin(), "whisper.cpp binary")
	model := fs.String("model", discoverTinyModel(), "whisper.cpp model path")
	threads := fs.Int("threads", 0, "whisper.cpp worker threads")
	device := fs.String("device", discoverRecordDevice(), "recorder input device")
	out := fs.String("out", "stdout", "output sink")
	noAutoStop := fs.Bool("no-auto-stop", false, "record until the toggle shortcut is pressed again")
	silenceMS := fs.Int("silence-ms", 0, "pause that ends an utterance")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg := config.Default()
	cfg.WhisperBin = *whisperBin
	cfg.ModelPath = *model
	cfg.Threads = *threads
	cfg.RecordDevice = *device
	cfg.Output = *out
	applyAutoStopOverrides(&cfg, *noAutoStop, *silenceMS)
	path := valueOrDefault(*cfgPath, config.DefaultPath())
	if err := config.Save(path, cfg); err != nil {
		return err
	}
	fmt.Println("wrote", path)
	fmt.Println("whisper_bin", cfg.WhisperBin)
	fmt.Println("model_path", cfg.ModelPath)
	fmt.Println("threads", cfg.Threads)
	fmt.Println("record_device", cfg.RecordDevice)
	fmt.Println("output", cfg.Output)
	fmt.Println("auto_stop", cfg.AutoStop)
	fmt.Println("auto_stop_silence_ms", cfg.AutoStopSilenceMS)
	return nil
}

func once(args []string) error {
	fs := flag.NewFlagSet("once", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "config file path")
	inputFile := fs.String("file", "", "input wav file")
	seconds := fs.Float64("seconds", 0, "record microphone seconds")
	auto := fs.Bool("auto", false, "record until you stop talking")
	silenceMS := fs.Int("silence-ms", 0, "pause that ends an utterance")
	device := fs.String("device", "", "recorder input device")
	backend := fs.String("backend", "", "stt backend")
	whisperBin := fs.String("whisper-bin", "", "whisper.cpp binary")
	model := fs.String("model", "", "model path")
	language := fs.String("language", "", "language code")
	threads := fs.Int("threads", 0, "whisper.cpp worker threads")
	out := fs.String("out", "", "output sink")
	url := fs.String("url", "", "http output url")
	fileOut := fs.String("file-out", "", "file output path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	applyOverrides(&cfg, *backend, *whisperBin, *model, *language, *threads, *device, *out, *url, *fileOut)
	applyAutoStopOverrides(&cfg, false, *silenceMS)

	source, err := buildSource(*inputFile, *seconds, *auto, cfg)
	if err != nil {
		return err
	}
	transcriber, err := buildTranscriber(cfg)
	if err != nil {
		return err
	}
	sink, err := buildSink(cfg)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	_, err = pipeline.Pipeline{Source: source, Transcriber: transcriber, Sink: sink}.Run(ctx)
	return err
}

func applyOverrides(cfg *config.Config, backend, whisperBin, model, language string, threads int, device, out, url, fileOut string) {
	if backend != "" {
		cfg.STTBackend = backend
	}
	if whisperBin != "" {
		cfg.WhisperBin = whisperBin
	}
	if model != "" {
		cfg.ModelPath = model
	}
	if language != "" {
		cfg.Language = language
	}
	if threads > 0 {
		cfg.Threads = threads
	}
	if device != "" {
		cfg.RecordDevice = device
	}
	if out != "" {
		cfg.Output = out
	}
	if url != "" {
		cfg.HTTPURL = url
	}
	if fileOut != "" {
		cfg.FilePath = fileOut
	}
}

func buildSource(inputFile string, seconds float64, auto bool, cfg config.Config) (audio.Source, error) {
	if inputFile != "" {
		return audio.ExistingWAV{Path: inputFile}, nil
	}
	if auto {
		vad, err := buildVAD(cfg)
		if err != nil {
			return nil, err
		}
		return audio.AutoStopRecorder{Device: cfg.RecordDevice, Endpoint: endpointParams(cfg), VAD: vad}, nil
	}
	if seconds > 0 {
		return audio.Recorder{Seconds: seconds, Device: cfg.RecordDevice}, nil
	}
	return nil, errors.New("missing audio source: pass --file input.wav, --seconds N, or --auto")
}

func buildTranscriber(cfg config.Config) (stt.Transcriber, error) {
	switch cfg.STTBackend {
	case "", "whispercpp":
		return stt.WhisperCPP{Bin: cfg.WhisperBin, ModelPath: cfg.ModelPath, Language: cfg.Language, Threads: cfg.Threads}, nil
	default:
		return nil, fmt.Errorf("unsupported stt backend %q", cfg.STTBackend)
	}
}

func buildSink(cfg config.Config) (output.Sink, error) {
	switch cfg.Output {
	case "", "stdout":
		return output.Stdout{Writer: os.Stdout}, nil
	case "http":
		if cfg.HTTPURL == "" {
			return nil, errors.New("http output requires --url or http_url config")
		}
		// Validate here so a bad endpoint fails at startup instead of after an
		// utterance has already been recorded.
		if err := output.CheckHTTPURL(cfg.HTTPURL, cfg.HTTPAllowInsecure); err != nil {
			return nil, err
		}
		return output.HTTP{
			URL:           cfg.HTTPURL,
			Headers:       cfg.HTTPHeaders,
			AllowInsecure: cfg.HTTPAllowInsecure,
		}, nil
	case "file":
		if cfg.FilePath == "" {
			return nil, errors.New("file output requires --file-out or file_path config")
		}
		return output.File{Path: cfg.FilePath}, nil
	case "type":
		return output.Type{}, nil
	case "paste":
		return output.NewPasteWith(output.PasteOptions{
			Method:  cfg.PasteMethod,
			Chord:   cfg.PasteChord,
			DelayMS: cfg.PasteDelayMS,
		})
	case "clipboard":
		return output.Clipboard{}, nil
	default:
		return nil, fmt.Errorf("unsupported output sink %q", cfg.Output)
	}
}

func printCommandCheck(label, name string) int {
	path, err := exec.LookPath(name)
	if err != nil {
		fmt.Println("fail", label, "not found on PATH")
		return 1
	}
	fmt.Println("ok", label, path)
	return 0
}

func printPathCheck(label, path string, executable bool) int {
	if path == "" {
		fmt.Println("fail", label, "not configured")
		return 1
	}
	if executable && !strings.ContainsRune(path, os.PathSeparator) {
		resolved, err := exec.LookPath(path)
		if err != nil {
			fmt.Println("fail", label, "not found on PATH:", path)
			return 1
		}
		fmt.Println("ok", label, resolved)
		return 0
	}
	info, err := os.Stat(path)
	if err != nil {
		fmt.Println("fail", label, err)
		return 1
	}
	if info.IsDir() {
		fmt.Println("fail", label, "is a directory")
		return 1
	}
	if executable && info.Mode()&0o111 == 0 {
		fmt.Println("fail", label, "is not executable")
		return 1
	}
	fmt.Println("ok", label, path)
	return 0
}

// printVADCheck reports whether Silero speech detection is usable. Energy
// endpointing cannot close an utterance on a noisy microphone, so knowing
// which detector is active matters when auto-stop misbehaves.
func printVADCheck(cfg config.Config) int {
	if cfg.VADModelPath == "" {
		fmt.Println("warn", "vad", "not configured; falling back to energy endpointing")
		return 0
	}
	if _, err := buildVAD(cfg); err != nil {
		fmt.Println("fail", "vad", err)
		return 1
	}
	fmt.Println("ok", "vad", cfg.VADModelPath)
	return 0
}

func printDeviceCheck(device string) int {
	if _, err := exec.LookPath("pactl"); err != nil {
		fmt.Println("warn record_device cannot verify without pactl")
		return 0
	}
	out, err := exec.Command("pactl", "list", "short", "sources").Output()
	if err != nil {
		fmt.Println("warn record_device cannot list sources:", err)
		return 0
	}
	if strings.Contains(string(out), device) {
		fmt.Println("ok", "record_device", device)
		return 0
	}
	fmt.Println("fail", "record_device", "not found:", device)
	return 1
}

func printRecordCheck(seconds float64, device string) int {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds*float64(time.Second))+10*time.Second)
	defer cancel()
	wav, err := (audio.Recorder{Seconds: seconds, Device: device}).WAV(ctx)
	if err != nil {
		fmt.Println("fail", "record_test", err)
		return 1
	}
	defer os.Remove(wav)
	fmt.Println("ok", "record_test", wav)
	return 0
}

func discoverWhisperBin() string {
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, "Projects", "vendor", "whisper.cpp", "build", "bin", "whisper-cli"),
	}
	if path, err := exec.LookPath("whisper-cli"); err == nil {
		candidates = append([]string{path}, candidates...)
	}
	return firstExisting(candidates, true)
}

func discoverTinyModel() string {
	home, _ := os.UserHomeDir()
	return firstExisting([]string{
		filepath.Join(home, "Projects", "vendor", "whisper.cpp", "models", "ggml-tiny.en.bin"),
		filepath.Join(home, "Projects", "vendor", "whisper.cpp", "models", "ggml-tiny.bin"),
	}, false)
}

func discoverRecordDevice() string {
	if _, err := exec.LookPath("pactl"); err != nil {
		return "default"
	}
	out, err := exec.Command("pactl", "list", "short", "sources").Output()
	if err != nil {
		return "default"
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && !strings.Contains(fields[1], ".monitor") {
			return fields[1]
		}
	}
	return "default"
}

func firstExisting(paths []string, executable bool) string {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		if executable && info.Mode()&0o111 == 0 {
			continue
		}
		return path
	}
	return ""
}

func valueOrDefault(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
