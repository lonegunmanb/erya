package cli

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/domain"
)

const blobCLIToken = "blob-cli-fixture-token"

func TestBlobCLI_UploadMetaDownload(t *testing.T) {
	t.Parallel()
	handle := startBlobCLIServer(t)
	for _, tc := range []struct {
		filename, mime, category string
		data                     []byte
	}{
		{"证据 sample.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", domain.MediaDocument, cliBlobDOCX(t)},
		{"recording.mp4", "video/mp4", domain.MediaVideo, []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp42")},
		{"report.pdf", "application/pdf", domain.MediaDocument, []byte("%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n")},
	} {
		t.Run(tc.filename, func(t *testing.T) {
			const title = "会议原始证据"
			in := filepath.Join(t.TempDir(), tc.filename)
			out := filepath.Join(t.TempDir(), "saved attachment")
			if err := os.WriteFile(in, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			upload := runBlobCLI(t, handle.baseURL, "upload", in, "--space", "/evidence", "--title", title)
			assertBlobCLIOK(t, upload)
			meta := decodeCLIJSON[blob.BlobMeta](t, upload.stdout)
			if meta.BlobID == "" || meta.Filename != tc.filename || meta.Title != title || meta.SpacePath != "/evidence" ||
				meta.ContentType != tc.mime || meta.MediaCategory != tc.category || meta.SizeBytes != int64(len(tc.data)) {
				t.Fatalf("upload metadata = %+v", meta)
			}

			stat := runBlobCLI(t, handle.baseURL, "meta", meta.BlobID)
			assertBlobCLIOK(t, stat)
			if got := decodeCLIJSON[blob.BlobMeta](t, stat.stdout); got != meta {
				t.Fatalf("meta = %+v, want uploaded %+v", got, meta)
			}

			download := runBlobCLI(t, handle.baseURL, "download", meta.BlobID, "--out", out)
			assertBlobCLIOK(t, download)
			got, err := os.ReadFile(out)
			if err != nil || !bytes.Equal(got, tc.data) {
				t.Fatalf("download saved %d bytes, want original %d bytes: %v", len(got), len(tc.data), err)
			}
			if bytes.Contains([]byte(download.stdout), tc.data) {
				t.Fatal("download also wrote the file bytes to stdout")
			}
		})
	}
	assertServerStopOK(t, handle)
}

func TestBlobCLI_MissingAttachmentLeavesOutputUntouched(t *testing.T) {
	t.Parallel()
	handle := startBlobCLIServer(t)
	for _, id := range []string{"absent-fixture-id", " ../../资料?#% "} {
		t.Run(id, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "existing.bin")
			before := []byte("previous user data")
			if err := os.WriteFile(out, before, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"meta", id}, {"download", id, "--out", out}} {
				result := runBlobCLI(t, handle.baseURL, args...)
				var cliErr *CLIError
				if !errors.As(result.err, &cliErr) || cliErr.APICode != "NOT_FOUND" || result.code == ExitOK ||
					result.stdout != "" || result.stderr == "" {
					t.Fatalf("blob %s returned exit %d, error %v, stdout %q, stderr %q", args[0], result.code, result.err, result.stdout, result.stderr)
				}
			}
			got, err := os.ReadFile(out)
			if err != nil || !bytes.Equal(got, before) {
				t.Fatalf("failed download changed existing output: %q, %v", got, err)
			}
		})
	}
}

func TestBlobCLI_RequiredArgumentsAndFlags(t *testing.T) {
	t.Parallel()
	requireBlobCLI(t)
	input := filepath.Join(t.TempDir(), "fixture.pdf")
	if err := os.WriteFile(input, []byte("%PDF-1.7\n%%EOF\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"upload_requires_file", []string{"upload", "--space", "/evidence"}},
		{"upload_requires_space", []string{"upload", input}},
		{"meta_requires_id", []string{"meta"}},
		{"meta_rejects_extra_id", []string{"meta", "first", "second"}},
		{"download_requires_id", []string{"download", "--out", input}},
		{"download_requires_output", []string{"download", "blob-id"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := runBlobCLI(t, "http://127.0.0.1:1", tc.args...)
			if result.code != ExitUsage || result.stdout != "" || result.stderr == "" {
				t.Fatalf("blob %v = %+v, want usage error with diagnostic", tc.args, result)
			}
		})
	}
}

func requireBlobCLI(t *testing.T) {
	t.Helper()
	command, rest, err := NewRootCmd().Find([]string{"blob"})
	if err != nil || command == nil || command.Name() != "blob" || len(rest) != 0 {
		t.Fatal("blob command is not registered")
	}
}

func startBlobCLIServer(t *testing.T) *testServerHandle {
	t.Helper()
	requireBlobCLI(t)
	handle := startTestServer(t, []string{
		"--in-memory", "--disable-search", "--listen", "127.0.0.1:0", "--state-dir", t.TempDir(),
		"--bootstrap-admin", "user:admin", "--auth-token", blobCLIToken,
	})
	headers := serverAdminHeaders()
	headers.Set("Authorization", "Bearer "+blobCLIToken)
	status, raw := serverDoRequest(t, http.MethodPost, handle.baseURL+"/api/v1/spaces", headers, map[string]string{"space_path": "/evidence"})
	if status != http.StatusCreated {
		t.Fatalf("create evidence space: %d %s", status, raw)
	}
	return handle
}

func runBlobCLI(t *testing.T, baseURL string, args ...string) runResult {
	t.Helper()
	return runCLI(t, append([]string{
		"--server", baseURL, "--identity", "user:admin", "--principal-kind", "USER", "--on-behalf-of=", "--batch-id=",
		"--token", blobCLIToken, "--json", "--timeout=5s", "blob",
	}, args...))
}

func assertBlobCLIOK(t *testing.T, result runResult) {
	t.Helper()
	if result.err != nil || result.code != ExitOK || result.stderr != "" {
		t.Fatalf("blob command returned exit %d, error %v, stderr %q", result.code, result.err, result.stderr)
	}
}

func cliBlobDOCX(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, entry := range []struct{ name, xml string }{
		{"[Content_Types].xml", `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`},
		{"word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body/></w:document>`},
	} {
		part, err := writer.Create(entry.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, entry.xml); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
