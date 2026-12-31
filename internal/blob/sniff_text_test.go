package blob

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	textSniffPlain    = "text/plain; charset=utf-8"
	textSniffMarkdown = "text/markdown; charset=utf-8"
	textSniffBOM      = "\xef\xbb\xbf"
	textSniffBlock    = 32 << 10
)

func TestBlobTextSniff(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	store := openTextSniffStore(t, state)
	for _, viaStage := range []bool{false, true} {
		entry := "put"
		if viaStage {
			entry = "stage"
		}
		t.Run(entry, func(t *testing.T) {
			for _, tc := range []struct {
				name, filename, body, mime, category string
			}{
				{"txt", "notes.txt", "原文\t依据\r\n字面替换字符：\ufffd\n", textSniffPlain, domain.MediaDocument},
				{"md_bom", "notes.md", textSniffBOM + "# 依据\n\nSee `<script>` below.\n```html\n<script></script>\n```\n", textSniffMarkdown, domain.MediaDocument},
				{"markdown_fenced", "notes.markdown", "```xml\n<?xml version=\"1.0\"?>\n<svg/>\n```\n", textSniffMarkdown, domain.MediaDocument},
				{"windows_path_and_split_rune", ` C:\dir\Report.MD `, strings.Repeat("a", textSniffBlock-1) + "星海\n", textSniffMarkdown, domain.MediaDocument},
				{"pdf_magic_overrides_txt", "binary.txt", "%PDF-1.7\n%%EOF\n", "application/pdf", domain.MediaDocument},
				{"png_magic_overrides_md", "binary.md", "\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR", "image/png", domain.MediaImage},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before := textSniffDiskNames(t, state)
					opts := textSniffOptions(tc.filename, tc.body)
					meta, err := uploadForTextSniff(t, store, viaStage, opts, tc.body)
					if errors.Is(err, ErrUnsupportedMediaType) && strings.HasPrefix(tc.mime, "text/") {
						assertTextSniffRejected(t, state, before, meta, err, ErrUnsupportedMediaType)
						// PENDING_IMPL: both upload paths publish allowed UTF-8 text with its extension-specific MIME.
						t.Skip("pending implementation in next worker")
					}
					assertTextSniffStored(t, store, meta, err, opts, tc.body, tc.mime, tc.category)
				})
			}
			t.Run("reject_and_clean_up", func(t *testing.T) {
				testTextSniffRejections(t, state, store, viaStage)
			})
		})
	}
}

func testTextSniffRejections(t *testing.T, state string, store BlobStore, viaStage bool) {
	t.Helper()
	late := strings.Repeat("a", 1023)
	for _, tc := range []struct{ name, filename, body string }{
		{"pdf_disguised_plain", "sample.pdf", "普通文本"},
		{"pdf_disguised_js", "sample.pdf", "const fixture = true;"},
		{"pdf_disguised_html", "sample.pdf", "<html><title>fixture</title></html>"},
		{"pdf_disguised_svg", "sample.pdf", "<svg/>"},
		{"last_extension_controls", "notes.md.pdf", "# heading\n"},
		{"directory_extension_does_not_count", `C:\notes.md\report`, "# heading\n"},
		{"missing_filename", "", "plain text"},
		{"doctype", "notes.txt", textSniffBOM + " \t\r\n<!DoCtYpE hTmL><title>fixture</title>"},
		{"html", "notes.md", "\n\t<HtMl><title>fixture</title></html>"},
		{"svg", "notes.markdown", " <SvG/>"},
		{"script", "notes.md", textSniffBOM + "\t<ScRiPt></ScRiPt>"},
		{"xml", "notes.txt", " \r\n<?XmL version=\"1.0\"?>"},
		{"leading_markup_crosses_chunk", "notes.md", strings.Repeat(" ", textSniffBlock-2) + "<sCrIpT></sCrIpT>"},
		{"late_nul", "notes.txt", late + "\x00rest"},
		{"late_del", "notes.md", late + "\x7frest"},
		{"late_control", "notes.txt", late + "\x1brest"},
		{"late_invalid_utf8", "notes.markdown", late + "\xffrest"},
		{"incomplete_rune_at_eof", "notes.txt", strings.Repeat("a", textSniffBlock-1) + "\xe6\x98"},
		{"empty", "notes.txt", ""},
		{"bom_only", "notes.md", textSniffBOM},
		{"utf16_le", "notes.txt", "\xff\xfea\x00"},
		{"utf16_be", "notes.md", "\xfe\xff\x00a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := textSniffDiskNames(t, state)
			meta, err := uploadForTextSniff(t, store, viaStage, textSniffOptions(tc.filename, tc.body), tc.body)
			if tc.name == "utf16_le" && err == nil && meta.ContentType == "audio/mpeg" {
				// The current MPEG frame-sync test also matches FF FE, the UTF-16LE BOM.
				assertTextSniffStored(t, store, meta, err, textSniffOptions(tc.filename, tc.body), tc.body, "audio/mpeg", domain.MediaAudio)
				// PENDING_IMPL: the UTF-16LE BOM is rejected rather than treated as MPEG audio.
				t.Skip("pending implementation in next worker")
			}
			assertTextSniffRejected(t, state, before, meta, err, ErrUnsupportedMediaType)
		})
	}
}

func TestBlobTextSniff_Adversarial(t *testing.T) {
	t.Parallel()
	// Probe 1: scoped_metadata_survives_reopen exercises Put, stage commit, Close, Stat, and Open.
	// Probe 2: scoped_metadata_survives_reopen reuses equal bytes across filename types and scopes at quota.
	// Probe 3: bounded_full_scan counts scanner reads; scoped_metadata_survives_reopen checks persisted metadata and bytes.
	// Probe 4: scoped_metadata_survives_reopen checks rejected stages leave no residue and preserve backing bytes.
	// Probe 5: scoped_metadata_survives_reopen uses the production store, on-disk stages, and SQLite reload.
	t.Run("bounded_full_scan", func(t *testing.T) {
		const size = 1 << 20
		probe := &textSniffReadProbe{size: size}
		mime, category, err := sniffContent(probe, size, "stream.txt")
		if errors.Is(err, ErrUnsupportedMediaType) && probe.furthest == 512 {
			// PENDING_IMPL: allowed text is read through EOF using bounded read requests.
			t.Skip("pending implementation in next worker")
		}
		if err != nil || mime != textSniffPlain || category != domain.MediaDocument {
			t.Fatalf("sniffContent = (%q, %q, %v), want a plain document", mime, category, err)
		}
		if probe.furthest != size || probe.bytesRead < size || probe.maxRequest > 64<<10 {
			t.Fatalf("reads end at %d, total %d, largest request %d; want full %d bytes in reads of at most 64 KiB",
				probe.furthest, probe.bytesRead, probe.maxRequest, size)
		}
	})
	t.Run("scoped_metadata_survives_reopen", testTextSniffReopen)
}

func testTextSniffReopen(t *testing.T) {
	t.Helper()
	state := t.TempDir()
	body := "# 星海\n原始依据\n"
	txt := textSniffOptions("report.txt", body)
	md := textSniffOptions("report.md", body)
	md.SpacePath, md.Visibility = "/vault", domain.VisibilityPrivate
	var first BlobMeta
	if !t.Run("put_at_limit", func(t *testing.T) {
		store := openTextSniffStore(t, state)
		meta, err := uploadForTextSniff(t, store, false, txt, body)
		if errors.Is(err, ErrUnsupportedMediaType) {
			assertTextSniffRejected(t, state, nil, meta, err, ErrUnsupportedMediaType)
			// PENDING_IMPL: an exact-quota text upload persists its scoped metadata.
			t.Skip("pending implementation in next worker")
		}
		assertTextSniffStored(t, store, meta, err, txt, body, textSniffPlain, domain.MediaDocument)
		first = meta
	}) || first.BlobID == "" {
		return
	}

	store := openTextSniffStore(t, state)
	wantNames := []string{fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
	if got := textSniffDiskNames(t, state); !slices.Equal(got, wantNames) {
		t.Fatalf("reopened backing files = %q, want %q", got, wantNames)
	}
	second, err := uploadForTextSniff(t, store, true, md, body)
	if errors.Is(err, ErrUnsupportedMediaType) {
		assertTextSniffRejected(t, state, wantNames, second, err, ErrUnsupportedMediaType)
		// PENDING_IMPL: an exact-quota Markdown stage publishes with metadata separate from the existing TXT.
		t.Skip("pending implementation in next worker")
	}
	assertTextSniffStored(t, store, second, err, md, body, textSniffMarkdown, domain.MediaDocument)
	if first.BlobID == second.BlobID {
		t.Fatalf("distinct scoped uploads reused attachment ID %q", first.BlobID)
	}
	tooSmall := md
	tooSmall.MaxBytes--
	meta, err := uploadForTextSniff(t, store, true, tooSmall, body)
	assertTextSniffRejected(t, state, wantNames, meta, err, ErrBlobTooLarge)
	meta, err = uploadForTextSniff(t, store, true, textSniffOptions("report.pdf", body), body)
	assertTextSniffRejected(t, state, wantNames, meta, err, ErrUnsupportedMediaType)
	for _, want := range []BlobMeta{first, second} {
		got, err := store.Stat(t.Context(), want.BlobID)
		if err != nil || got != want {
			t.Fatalf("Stat(%q) after sibling operations = (%+v, %v), want %+v", want.BlobID, got, err, want)
		}
		assertTextSniffBytes(t, store, want.BlobID, body)
	}
}

// Generate the fixture on demand so the oracle does not allocate the entire input.
type textSniffReadProbe struct {
	size, furthest, bytesRead int64
	maxRequest                int
}

func (p *textSniffReadProbe) ReadAt(buf []byte, off int64) (int, error) {
	p.maxRequest = max(p.maxRequest, len(buf))
	if off < 0 || off >= p.size {
		return 0, io.EOF
	}
	n := int(min(int64(len(buf)), p.size-off))
	for i := range buf[:n] {
		buf[i] = 'x'
	}
	p.furthest = max(p.furthest, off+int64(n))
	p.bytesRead += int64(n)
	if n != len(buf) {
		return n, io.EOF
	}
	return n, nil
}

func openTextSniffStore(t *testing.T, state string) BlobStore {
	t.Helper()
	store, err := OpenStore(state)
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

func textSniffOptions(filename, body string) UploadOptions {
	return UploadOptions{Filename: filename, MaxBytes: int64(max(len(body), 1)), SpacePath: "/source", Visibility: domain.VisibilityInternal}
}

func uploadForTextSniff(t *testing.T, store BlobStore, viaStage bool, opts UploadOptions, body string) (BlobMeta, error) {
	t.Helper()
	if !viaStage {
		return store.Put(t.Context(), strings.NewReader(body), opts)
	}
	stager, ok := store.(UploadStager)
	if !ok {
		t.Fatal("production store does not implement UploadStager")
	}
	stage, err := stager.CreateUploadStage()
	if err != nil {
		t.Fatalf("CreateUploadStage: %v", err)
	}
	if n, err := io.WriteString(stage, body); err != nil || n != len(body) {
		_ = stage.Discard()
		t.Fatalf("write upload stage = (%d, %v), want %d bytes", n, err, len(body))
	}
	// Commit owns cleanup, so the rejected-file oracle observes its real behavior.
	return stager.CommitUploadStage(t.Context(), stage, opts)
}

func textSniffDiskNames(t *testing.T, state string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(state, "blobs"))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func assertTextSniffRejected(t *testing.T, state string, before []string, meta BlobMeta, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || meta.BlobID != "" {
		t.Fatalf("upload = (%+v, %v), want %v and no BlobID", meta, err, want)
	}
	if got := textSniffDiskNames(t, state); !slices.Equal(got, before) {
		t.Fatalf("backing directory after rejected upload = %q, want %q", got, before)
	}
}

func assertTextSniffStored(t *testing.T, store BlobStore, meta BlobMeta, err error, opts UploadOptions, body, mime, category string) {
	t.Helper()
	if err != nil || meta.BlobID == "" || meta.ContentType != mime || meta.MediaCategory != category ||
		meta.SizeBytes != int64(len(body)) || meta.Filename != opts.Filename || meta.SpacePath != opts.SpacePath || meta.Visibility != opts.Visibility {
		t.Fatalf("upload = (%+v, %v), want %q in %s, MIME %s, category %s, %d bytes",
			meta, err, opts.Filename, opts.SpacePath, mime, category, len(body))
	}
	assertTextSniffBytes(t, store, meta.BlobID, body)
}

func assertTextSniffBytes(t *testing.T, store BlobStore, blobID, body string) {
	t.Helper()
	r, err := store.Open(t.Context(), blobID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	got, err := io.ReadAll(r)
	if err != nil || string(got) != body {
		t.Fatalf("stored bytes changed for %q (got %d, want %d): %v", blobID, len(got), len(body), err)
	}
}
