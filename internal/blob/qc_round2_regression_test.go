package blob_test

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
)

func TestBlobStore_ExclusiveOpenRejectsSecondHandlePerStateDir(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	first, err := blob.OpenStore(state)
	if err != nil || first == nil {
		t.Fatalf("first OpenStore = (%v, %v)", first, err)
	}
	second, err := blob.OpenStore(state)
	if err == nil {
		if second != nil {
			_ = second.Close()
		}
		_ = first.Close()
		t.Fatal("second OpenStore succeeded while first handle was open")
	}
	if second != nil {
		_ = second.Close()
		_ = first.Close()
		t.Fatalf("second OpenStore returned a store alongside error: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close first store: %v", err)
	}
	third, err := blob.OpenStore(state)
	if err != nil || third == nil {
		t.Fatalf("OpenStore after Close = (%v, %v)", third, err)
	}
	if err := third.Close(); err != nil {
		t.Fatalf("Close third store: %v", err)
	}
}

func TestBlobStore_RejectsInconsistentCentralDirectoryWithinQuota(t *testing.T) {
	t.Parallel()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for i := 0; i < 5000; i++ {
		if _, err := writer.Create(fmt.Sprintf("entry-%04d.txt", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	raw := data.Bytes()
	if len(raw) > 50<<20 {
		t.Fatalf("fixture unexpectedly exceeds quota: %d", len(raw))
	}
	eocdOffset := bytes.LastIndex(raw, []byte{'P', 'K', 0x05, 0x06})
	if eocdOffset < 0 || eocdOffset+22 > len(raw) {
		t.Fatal("zip fixture missing EOCD record")
	}
	patched := slices.Clone(raw)
	// Declare a small entry count so the EOCD preflight passes while the
	// central directory still contains thousands of physical records.
	binary.LittleEndian.PutUint16(patched[eocdOffset+8:eocdOffset+10], 1)
	binary.LittleEndian.PutUint16(patched[eocdOffset+10:eocdOffset+12], 1)

	store := openTestBlobStore(t, t.TempDir())
	_, err := store.Put(t.Context(), bytes.NewReader(patched), blob.UploadOptions{
		SpacePath: "/source", Filename: "inconsistent.docx",
		Visibility: domain.VisibilityInternal, MaxBytes: 50 << 20,
	})
	if !errors.Is(err, blob.ErrUnsupportedMediaType) {
		t.Fatalf("Put(inconsistent central directory) err = %v, want unsupported media type", err)
	}
}

func TestBlobStore_RecognizesValidOfficeFixtures(t *testing.T) {
	t.Parallel()
	store := openTestBlobStore(t, t.TempDir())
	for _, tc := range []struct {
		name, filename, member, contentType string
	}{
		{"docx", "fixture.docx", "word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"},
		{"xlsx", "fixture.xlsx", "xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		{"pptx", "fixture.pptx", "ppt/presentation.xml", "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := buildOfficeZIP(t, tc.member)
			meta := putTestBlob(t, store, data, blob.UploadOptions{
				SpacePath: "/source", Filename: tc.filename,
				Visibility: domain.VisibilityInternal, MaxBytes: 50 << 20,
			})
			if meta.ContentType != tc.contentType || meta.MediaCategory != domain.MediaDocument {
				t.Fatalf("fixture metadata = %+v, want %s (document)", meta, tc.contentType)
			}
			assertStoredBytes(t, store, meta.BlobID, data)
		})
	}
}

func buildOfficeZIP(t *testing.T, member string) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, entry := range []struct{ name, body string }{
		{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"/>`},
		{member, `<document/>`},
	} {
		part, err := writer.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, entry.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
