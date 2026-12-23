//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBlobCLI_UploadNonRegularFIFOExitsBeforeTimeout(t *testing.T) {
	t.Parallel()
	fifoPath := filepath.Join(t.TempDir(), "live-recording.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	producerDone := make(chan struct{})
	go func() {
		defer close(producerDone)
		writer, err := os.OpenFile(fifoPath, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		defer func() { _ = writer.Close() }()
		_, _ = writer.Write([]byte("partial chunk"))
		<-stop
	}()

	start := time.Now()
	result := runCLI(t, []string{
		"--server", "http://127.0.0.1:1", "--identity", "user:admin", "--principal-kind", "USER",
		"--on-behalf-of=", "--batch-id=", "--token", "fixture-token", "--json", "--timeout=500ms",
		"blob", "upload", fifoPath, "--space", "/evidence",
	})
	elapsed := time.Since(start)
	if elapsed >= 2*time.Second {
		t.Fatalf("FIFO upload waited %s despite timeout 500ms", elapsed)
	}
	if result.code == ExitOK || result.stdout != "" || !strings.Contains(result.stderr, "regular file") {
		t.Fatalf("FIFO upload result = %+v, want prompt regular-file error", result)
	}

	close(stop)
	if reader, err := os.OpenFile(fifoPath, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
		defer func() { _ = reader.Close() }()
	}
	select {
	case <-producerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("FIFO producer did not stop after cleanup")
	}
}
