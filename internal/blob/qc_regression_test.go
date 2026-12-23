package blob_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
)

func TestBlobStore_RejectsNonWhitelistedContainers(t *testing.T) {
	t.Parallel()
	store := openTestBlobStore(t, t.TempDir())
	for _, tc := range []struct {
		name, filename string
		data           []byte
	}{
		{"heic", "photo.mp4", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic")},
		{"avif", "photo.mp4", []byte("\x00\x00\x00\x18ftypavif\x00\x00\x00\x00mif1avif")},
		{"quicktime", "clip.mp4", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  ")},
		{"matroska", "clip.webm", []byte("\x1a\x45\xdf\xa3\x88\x42\x82\x88matroska")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.Put(t.Context(), bytes.NewReader(tc.data), blob.UploadOptions{
				SpacePath: "/source", Filename: tc.filename, Visibility: domain.VisibilityInternal, MaxBytes: 4096,
			})
			if !errors.Is(err, blob.ErrUnsupportedMediaType) {
				t.Fatalf("Put(%s) err = %v, want unsupported media type", tc.name, err)
			}
		})
	}
}

func TestBlobStore_RejectsHighEntryZIPWithinQuota(t *testing.T) {
	t.Parallel()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for i := 0; i < 5000; i++ {
		if _, err := writer.Create("entry"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if data.Len() > 50<<20 {
		t.Fatalf("fixture unexpectedly exceeds quota: %d", data.Len())
	}
	store := openTestBlobStore(t, t.TempDir())
	_, err := store.Put(t.Context(), bytes.NewReader(data.Bytes()), blob.UploadOptions{
		SpacePath: "/source", Filename: "many.docx", Visibility: domain.VisibilityInternal, MaxBytes: 50 << 20,
	})
	if !errors.Is(err, blob.ErrUnsupportedMediaType) {
		t.Fatalf("Put(high-entry zip) err = %v, want unsupported media type", err)
	}
}

func TestBlobStore_ConcurrentDedupAndCanceledInsertKeepsBytes(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	store := openTestBlobStore(t, state)
	data := []byte(storePDF)
	opts := blob.UploadOptions{
		SpacePath: "/source", Filename: "shared.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 4096,
	}
	for i := 0; i < 25; i++ {
		start := make(chan struct{})
		var wg sync.WaitGroup
		var canceledMeta blob.BlobMeta
		var canceledErr error
		var keptMeta blob.BlobMeta
		var keptErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			canceledMeta, canceledErr = store.Put(ctx, bytes.NewReader(data), opts)
		}()
		go func() {
			defer wg.Done()
			<-start
			keptMeta, keptErr = store.Put(t.Context(), bytes.NewReader(data), opts)
		}()
		close(start)
		wg.Wait()
		if keptErr != nil || keptMeta.BlobID == "" {
			t.Fatalf("iteration %d kept Put = (%+v, %v)", i, keptMeta, keptErr)
		}
		if canceledErr == nil || canceledMeta.BlobID != "" {
			t.Fatalf("iteration %d canceled Put = (%+v, %v), want error", i, canceledMeta, canceledErr)
		}
		assertStoredBytes(t, store, keptMeta.BlobID, data)
	}
}

type gatedBlobReader struct {
	data    []byte
	offset  int
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (g *gatedBlobReader) Read(p []byte) (int, error) {
	if g.offset == 0 && len(g.data) > 0 {
		n := copy(p, g.data[:min(len(g.data), 4)])
		g.offset = n
		g.once.Do(func() { close(g.started) })
		return n, nil
	}
	if g.offset >= len(g.data) {
		return 0, io.EOF
	}
	<-g.release
	n := copy(p, g.data[g.offset:])
	g.offset += n
	return n, nil
}

func TestBlobStore_CloseOverlapsActiveUploadAndReads(t *testing.T) {
	state := t.TempDir()
	store, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	meta := putTestBlob(t, store, []byte(storePDF), blob.UploadOptions{
		SpacePath: "/source", Filename: "existing.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 1024,
	})
	src := &gatedBlobReader{
		data:    []byte(storePDF),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	putDone := make(chan error, 1)
	go func() {
		_, err := store.Put(t.Context(), src, blob.UploadOptions{
			SpacePath: "/source", Filename: "slow.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 1 << 20,
		})
		putDone <- err
	}()
	<-src.started
	closed := make(chan error, 1)
	go func() { closed <- store.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked on active upload")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Stat(t.Context(), meta.BlobID); !errors.Is(err, blob.ErrBlobNotFound) {
				t.Errorf("Stat after Close = %v, want not found", err)
			}
			reader, err := store.Open(t.Context(), meta.BlobID)
			if reader != nil {
				_ = reader.Close()
			}
			if !errors.Is(err, blob.ErrBlobNotFound) {
				t.Errorf("Open after Close = %v, want not found", err)
			}
		}()
	}
	wg.Wait()
	close(src.release)
	select {
	case err := <-putDone:
		if err == nil {
			t.Fatal("Put after Close succeeded, want error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Put did not return after Close")
	}
	entries, err := os.ReadDir(filepath.Join(state, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if len(entry.Name()) > 4 && entry.Name()[:4] == "tmp-" {
			t.Errorf("upload cleanup left temporary file %q", entry.Name())
		}
	}
}
