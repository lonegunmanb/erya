package blob_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	storePDF = "%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n"
	docxMIME = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	xlsxMIME = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	pptxMIME = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
)

func TestBlobStore_MagicSniffing(t *testing.T) {
	t.Parallel()
	store := openTestBlobStore(t, t.TempDir())
	for _, tc := range []struct {
		name, mime, category string
		data                 []byte
	}{
		{"pdf.bin", "application/pdf", domain.MediaDocument, []byte(storePDF)},
		{"png.pdf", "image/png", domain.MediaImage, []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR")},
		{"jpeg.bin", "image/jpeg", domain.MediaImage, []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00\xff\xd9")},
		{"webp.bin", "image/webp", domain.MediaImage, []byte("RIFF\x12\x00\x00\x00WEBPVP8L\x05\x00\x00\x00\x2f\x00\x00\x00\x00\x00")},
		{"ogg.bin", "audio/ogg", domain.MediaAudio, []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01\x13OpusHead\x01\x01\x00\x00\x80\xbb\x00\x00\x00\x00\x00")},
		{"mp3.bin", "audio/mpeg", domain.MediaAudio, []byte("ID3\x04\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x64")},
		{"mp4.bin", "video/mp4", domain.MediaVideo, []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp42")},
		{"m4a.mp4", "audio/mp4", domain.MediaAudio, []byte("\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00M4A isom")},
		{"webm.bin", "video/webm", domain.MediaVideo, []byte("\x1a\x45\xdf\xa3\x87\x42\x82\x84webm")},
		{"docx.bin", docxMIME, domain.MediaDocument, storeOfficeZIP(t, "word/document.xml", docxMIME)},
		{"xlsx.bin", xlsxMIME, domain.MediaDocument, storeOfficeZIP(t, "xl/workbook.xml", xlsxMIME)},
		{"pptx.bin", pptxMIME, domain.MediaDocument, storeOfficeZIP(t, "ppt/presentation.xml", pptxMIME)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := putTestBlob(t, store, tc.data, blob.UploadOptions{
				SpacePath: "/source", Visibility: domain.VisibilityInternal,
				Filename: tc.name, Title: "原始依据", MaxBytes: int64(len(tc.data)),
			})
			if meta.ContentType != tc.mime || meta.MediaCategory != tc.category || meta.Filename != tc.name ||
				meta.SizeBytes != int64(len(tc.data)) || meta.Title != "原始依据" {
				t.Fatalf("metadata = %+v, want MIME %s and category %s with original metadata", meta, tc.mime, tc.category)
			}
			assertStoredBytes(t, store, meta.BlobID, tc.data)
		})
	}
}

func TestBlobStore_RejectsSpoofedMedia(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	store := openTestBlobStore(t, state)
	before := blobStorageEntries(t, state)
	for _, tc := range []struct {
		name, filename string
		data           []byte
	}{
		{"html", "sample.pdf", []byte("<!doctype html><title>fixture</title>")},
		{"svg", "sample.pdf", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
		{"javascript", "sample.pdf", []byte(`const fixture = true;`)},
		{"plain_zip", "sample.docx", storeZIP(t, storeZIPEntry{"readme.txt", "ordinary archive"})},
		{"missing_content_types", "sample.docx", storeZIP(t, storeZIPEntry{"word/document.xml", "<fixture/>"})},
		{"missing_word_directory", "sample.docx", storeOfficeZIP(t, "wordish/document.xml", docxMIME)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := store.Put(t.Context(), bytes.NewReader(tc.data), blob.UploadOptions{
				SpacePath: "/source", Filename: tc.filename, Visibility: domain.VisibilityInternal, MaxBytes: 4096,
			})
			if !errors.Is(err, blob.ErrUnsupportedMediaType) || meta.BlobID != "" {
				t.Fatalf("Put = (%+v, %v), want unsupported media with no ID", meta, err)
			}
			assertStorageEntries(t, state, before)
		})
	}
}

func TestBlobStore_FilenameTraversalStaysInsideOpenRoot(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	state := filepath.Join(parent, "state")
	if err := os.Mkdir(state, 0o750); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.pdf")
	marker := []byte("original sibling contents")
	if err := os.WriteFile(outside, marker, 0o600); err != nil {
		t.Fatal(err)
	}
	store := openTestBlobStore(t, state)
	before := blobStorageEntries(t, state)
	data := []byte(storePDF)
	meta := putTestBlob(t, store, data, blob.UploadOptions{
		SpacePath: "/source", Filename: "../../outside.pdf", Visibility: domain.VisibilityInternal, MaxBytes: 1024,
	})
	assertStoredBytes(t, store, meta.BlobID, data)
	assertStorageEntries(t, state, append(before, fmt.Sprintf("%x", sha256.Sum256(data))))
	got, err := os.ReadFile(outside)
	if err != nil || !bytes.Equal(got, marker) {
		t.Fatalf("outside sentinel = %q, %v", got, err)
	}
	for _, id := range []string{"", "../../outside.pdf", " /%?#資料 "} {
		if _, err := store.Stat(t.Context(), id); !errors.Is(err, blob.ErrBlobNotFound) {
			t.Errorf("Stat(%q) = %v, want not found", id, err)
		}
		reader, err := store.Open(t.Context(), id)
		if reader != nil {
			_ = reader.Close()
		}
		if reader != nil || !errors.Is(err, blob.ErrBlobNotFound) {
			t.Errorf("Open(%q) = (%v, %v), want no reader and not found", id, reader, err)
		}
	}
}

func TestBlobStore_StreamingLimitAndCleanup(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	store := openTestBlobStore(t, state)
	before := blobStorageEntries(t, state)
	const limit = 4 << 10
	opts := blob.UploadOptions{
		SpacePath: "/source", Filename: "bounded.pdf", Visibility: domain.VisibilityInternal, MaxBytes: limit,
	}
	for _, size := range []int{limit + 1, limit * 128, limit} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			tail := &countedBlobPadding{remaining: size - len(storePDF)}
			src := io.MultiReader(bytes.NewBufferString(storePDF), tail)
			meta, err := store.Put(t.Context(), src, opts)
			if size == limit {
				if err != nil || meta.SizeBytes != limit || tail.remaining != 0 {
					t.Fatalf("exact limit Put = (%+v, %v), remaining %d", meta, err, tail.remaining)
				}
				return
			}
			if !errors.Is(err, blob.ErrBlobTooLarge) || meta.BlobID != "" {
				t.Fatalf("oversized Put = (%+v, %v)", meta, err)
			}
			if read := size - tail.remaining; read != limit+1 {
				t.Errorf("oversized stream consumed %d bytes, want %d", read, limit+1)
			}
			assertStorageEntries(t, state, before)
		})
	}
}

func TestBlobStore_DedupBytesScopeMetadataAndReopen(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	data := []byte(storePDF)
	var public, vault blob.BlobMeta
	if !t.Run("write_scoped_metadata", func(t *testing.T) {
		store := openTestBlobStore(t, state)
		before := blobStorageEntries(t, state)
		public = putTestBlob(t, store, data, blob.UploadOptions{
			SpacePath: "/public", Visibility: domain.VisibilityPublic, Filename: "public.pdf", Title: "Public title", MaxBytes: 1024,
		})
		vault = putTestBlob(t, store, data, blob.UploadOptions{
			SpacePath: "/vault", Visibility: domain.VisibilityPrivate, Filename: "vault.pdf", Title: "Vault title", MaxBytes: 1024,
		})
		if public.BlobID == vault.BlobID || public.SpacePath != "/public" || vault.SpacePath != "/vault" ||
			public.Visibility != domain.VisibilityPublic || vault.Visibility != domain.VisibilityPrivate ||
			public.Title != "Public title" || vault.Title != "Vault title" ||
			public.Filename != "public.pdf" || vault.Filename != "vault.pdf" {
			t.Fatalf("equal bytes lost attachment scope: public=%+v vault=%+v", public, vault)
		}
		assertStorageEntries(t, state, append(before, fmt.Sprintf("%x", sha256.Sum256(data))))
	}) {
		return
	}
	store := openTestBlobStore(t, state)
	for _, want := range []blob.BlobMeta{public, vault} {
		got, err := store.Stat(t.Context(), want.BlobID)
		if err != nil || !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("reopened Stat(%q) = (%+v, %v), want %+v", want.BlobID, got, err, want)
		}
		got.CreatedAt = want.CreatedAt
		if got != want {
			t.Fatalf("reopened Stat(%q) = %+v, want %+v", want.BlobID, got, want)
		}
		assertStoredBytes(t, store, want.BlobID, data)
	}
}

func openTestBlobStore(t *testing.T, state string) blob.BlobStore {
	t.Helper()
	store, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func putTestBlob(t *testing.T, store blob.BlobStore, data []byte, options blob.UploadOptions) blob.BlobMeta {
	t.Helper()
	meta, err := store.Put(t.Context(), bytes.NewReader(data), options)
	if err != nil || meta.BlobID == "" {
		t.Fatalf("Put(%q) = (%+v, %v)", options.Filename, meta, err)
	}
	return meta
}

func assertStoredBytes(t *testing.T, store blob.BlobStore, id string, want []byte) {
	t.Helper()
	reader, err := store.Open(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	}()
	got, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("Open(%q) returned %d bytes, err=%v, want original %d bytes", id, len(got), err, len(want))
	}
}

func blobStorageEntries(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func assertStorageEntries(t *testing.T, state string, want []string) {
	t.Helper()
	want = slices.Clone(want)
	slices.Sort(want)
	if got := blobStorageEntries(t, state); !slices.Equal(got, want) {
		t.Fatalf("blob storage entries = %q, want %q", got, want)
	}
}

type storeZIPEntry struct{ name, body string }

func storeOfficeZIP(t *testing.T, mainPart, contentType string) []byte {
	t.Helper()
	manifest := fmt.Sprintf(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/%s" ContentType="%s.main+xml"/></Types>`, mainPart, contentType)
	return storeZIP(t, storeZIPEntry{"[Content_Types].xml", manifest}, storeZIPEntry{mainPart, "<fixture/>"})
}

func storeZIP(t *testing.T, entries ...storeZIPEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, fixture := range entries {
		entry, err := writer.Create(fixture.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(entry, fixture.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

type countedBlobPadding struct{ remaining int }

func (r *countedBlobPadding) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	for i := range p[:n] {
		p[i] = '\n'
	}
	r.remaining -= n
	return n, nil
}
