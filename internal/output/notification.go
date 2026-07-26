package output

import (
	"os/exec"
	"runtime"
	"sync"
)

var (
	notificationOnce sync.Once
	notificationBin  string
)

// Notify displays a best-effort desktop notification. Notification failures
// never interrupt recording or transcription.
func Notify(summary, body string) {
	notificationOnce.Do(func() {
		name := ""
		switch runtime.GOOS {
		case "linux":
			name = "notify-send"
		case "darwin":
			name = "osascript"
		}
		if name != "" {
			notificationBin, _ = exec.LookPath(name)
		}
	})
	if notificationBin == "" {
		return
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		cmd = exec.Command(notificationBin, "--app-name=lkj", "--icon=audio-input-microphone", "--", summary, body)
	case "darwin":
		script := `on run argv
display notification (item 2 of argv) with title (item 1 of argv)
end run`
		cmd = exec.Command(notificationBin, "-e", script, "--", summary, body)
	case "windows":
		return
	default:
		return
	}
	_ = cmd.Run()
}

func CheckNotifications() error {
	switch runtime.GOOS {
	case "linux":
		_, err := exec.LookPath("notify-send")
		return err
	case "darwin":
		_, err := exec.LookPath("osascript")
		return err
	default:
		return nil
	}
}
