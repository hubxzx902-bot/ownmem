package verblore

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Never pass user filenames to the command line. Extraction is optional,
// original files and user notes remain available if a reader is unavailable.
func extractLocal(ctx context.Context, typ string, data []byte) string {
	timed, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if strings.HasPrefix(typ, "audio/") {
		return ""
	}
	if runtime.GOOS == "darwin" {
		exe, err := os.Executable()
		if err != nil {
			return ""
		}
		reader := filepath.Join(filepath.Dir(exe), "verblore-extract")
		if _, err = os.Stat(reader); err == nil {
			cmd = exec.CommandContext(timed, reader, typ)
		}
	}
	if cmd == nil && typ == "application/pdf" {
		if bin, err := exec.LookPath("pdftotext"); err == nil {
			cmd = exec.CommandContext(timed, bin, "-", "-")
		}
	}
	if cmd == nil && strings.HasPrefix(typ, "image/") {
		if bin, err := exec.LookPath("tesseract"); err == nil {
			cmd = exec.CommandContext(timed, bin, "stdin", "stdout")
		}
	}
	if cmd == nil {
		return ""
	}
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(out, 2<<20))
	if err != nil || len(raw) >= 2<<20 {
		cancel()
		cmd.Wait()
		return ""
	}
	if cmd.Wait() != nil || !validateText(string(raw)) {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
