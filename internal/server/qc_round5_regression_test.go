package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/cli"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/server"
)

type byteCountingReader struct {
	r io.Reader
	n int64
}

func (c *byteCountingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func streamPDF(size int64) io.Reader {
	prefix := strings.NewReader(blobPDF)
	if size <= int64(len(blobPDF)) {
		return prefix
	}
	return io.MultiReader(prefix, io.LimitReader(zeroReader{}, size-int64(len(blobPDF))))
}

func streamPDFHash(t *testing.T, size int64) string {
	t.Helper()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, streamPDF(size)); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(hasher.Sum(nil))
}

// fileFirstMultipart builds a multipart body whose file part precedes all
// trailing metadata fields, matching browser FormData ordering.
func fileFirstMultipart(t *testing.T, filename string, file io.Reader, fields ...string) (io.Reader, string) {
	t.Helper()
	const boundary = "qc25filefirstboundary"
	var head bytes.Buffer
	fmt.Fprintf(&head, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: application/pdf\r\n\r\n", boundary, filename)
	var tail bytes.Buffer
	for i := 0; i+1 < len(fields); i += 2 {
		fmt.Fprintf(&tail, "\r\n--%s\r\nContent-Disposition: form-data; name=\"%s\"\r\n\r\n%s", boundary, fields[i], fields[i+1])
	}
	fmt.Fprintf(&tail, "\r\n--%s--\r\n", boundary)
	return io.MultiReader(&head, file, &tail), "multipart/form-data; boundary=" + boundary
}

func TestQC025_LateSpacePathCannotBypassStreamingPRQuota(t *testing.T) {
	t.Parallel()
	api, state := newBlobSessionAPI(t, 0)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")
	grantTestPermission(t, api, admin, "/media", "user:bob", int(domain.PermRead))

	const lateSize = 16 << 20
	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"pr_read_late_scope", blobHeaders("user:bob")},
		{"writer_late_scope", admin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := fileFirstMultipart(t, "late.pdf", streamPDF(lateSize), "space_path", "/media")
			counter := &byteCountingReader{r: body}
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, blobRoute, counter)
			request.Header.Set("Content-Type", contentType)
			request.ContentLength = -1
			for name, value := range tc.headers {
				request.Header.Set(name, value)
			}
			response := recordBlobRequest(api, request)
			assertBlobStatus(t, response, http.StatusRequestEntityTooLarge)
			const allowance = 1 << 20
			if counter.n > (10<<20)+allowance {
				t.Fatalf("late-scope upload consumed %d bytes, want <= %d", counter.n, (10<<20)+allowance)
			}
			assertBlobDiskEntries(t, state, nil)
		})
	}

	// A small upload with metadata after the file still succeeds.
	smallBody, smallType := fileFirstMultipart(t, "small.pdf", bytes.NewReader([]byte(blobPDF)), "space_path", "/media", "title", "Late Scope")
	smallRequest := blobRequest(t, http.MethodPost, blobRoute, admin, smallBody)
	smallRequest.Header.Set("Content-Type", smallType)
	smallResponse := recordBlobRequest(api, smallRequest)
	assertBlobSuccess(t, smallResponse)
	small := stage6Decode[blob.BlobMeta](t, smallResponse.Body.Bytes())
	if small.Title != "Late Scope" || small.Filename != "small.pdf" {
		t.Fatalf("late-scope small upload metadata = %+v", small)
	}

	// A writer with space_path first can still upload above the read-only quota.
	bigBody, bigType := blobMultipart(t, "/media", "writer.pdf", "Writer Big", streamPDF(16<<20))
	bigRequest := blobRequest(t, http.MethodPost, blobRoute, admin, bigBody)
	bigRequest.Header.Set("Content-Type", bigType)
	bigRequest.ContentLength = -1
	bigResponse := recordBlobRequest(api, bigRequest)
	assertBlobSuccess(t, bigResponse)
	big := stage6Decode[blob.BlobMeta](t, bigResponse.Body.Bytes())
	if big.SizeBytes != 16<<20 || big.ContentType != "application/pdf" {
		t.Fatalf("writer upload metadata = %+v", big)
	}

	// Duplicate space_path fields are rejected rather than letting a writer scope
	// authorize bytes later attributed to a read-only scope.
	dupBody, dupType := fileFirstMultipart(t, "dup.pdf", bytes.NewReader([]byte(blobPDF)), "space_path", "/media", "space_path", "/media")
	dupRequest := blobRequest(t, http.MethodPost, blobRoute, admin, dupBody)
	dupRequest.Header.Set("Content-Type", dupType)
	assertBlobStatus(t, recordBlobRequest(api, dupRequest), http.StatusBadRequest)
}

type blobUploadSpy struct {
	blob.BlobStore
	stager      blob.UploadStager
	putCalls    int
	commitCalls int
}

func (s *blobUploadSpy) Put(ctx context.Context, src io.Reader, opts blob.UploadOptions) (blob.BlobMeta, error) {
	s.putCalls++
	return s.BlobStore.Put(ctx, src, opts)
}

func (s *blobUploadSpy) CreateUploadStage() (blob.UploadStage, error) {
	return s.stager.CreateUploadStage()
}

func (s *blobUploadSpy) CommitUploadStage(ctx context.Context, stage blob.UploadStage, opts blob.UploadOptions) (blob.BlobMeta, error) {
	s.commitCalls++
	return s.stager.CommitUploadStage(ctx, stage, opts)
}

func TestQC026_UploadCommitsStagedFileWithoutSecondCopy(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	realStore, err := blob.OpenStore(state)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := realStore.Close(); err != nil {
			t.Error(err)
		}
	})
	stager, ok := realStore.(blob.UploadStager)
	if !ok {
		t.Fatal("production blob store does not implement UploadStager")
	}
	spy := &blobUploadSpy{BlobStore: realStore, stager: stager}
	opts := server.Options{Authenticator: cli.NewBearerTokenAuthenticator(blobTestToken)}
	setBlobSessionOption(t, &opts, "BlobStore", spy)
	api := newStage6APIWithOptions(t, opts)
	admin := blobHeaders("user:admin")
	createTestSpaces(t, api, admin, "/media")

	const size = 36 << 20
	body, contentType := blobMultipart(t, "/media", "large.pdf", "Large PDF", streamPDF(size))
	request := blobRequest(t, http.MethodPost, blobRoute, admin, body)
	request.Header.Set("Content-Type", contentType)
	request.ContentLength = -1
	response := recordBlobRequest(api, request)
	assertBlobSuccess(t, response)
	meta := stage6Decode[blob.BlobMeta](t, response.Body.Bytes())
	if meta.SizeBytes != size || meta.ContentType != "application/pdf" || meta.Title != "Large PDF" {
		t.Fatalf("upload metadata = %+v", meta)
	}
	if spy.putCalls != 0 || spy.commitCalls != 1 {
		t.Fatalf("handler calls Put=%d CommitUploadStage=%d, want 0 and 1", spy.putCalls, spy.commitCalls)
	}
	wantHash := streamPDFHash(t, size)
	assertBlobDiskEntries(t, state, []string{wantHash})

	// Unsupported content is rejected and cleaned up without a second copy.
	badBody, badType := blobMultipart(t, "/media", "bad.bin", "", bytes.NewReader([]byte("not a supported media type")))
	badRequest := blobRequest(t, http.MethodPost, blobRoute, admin, badBody)
	badRequest.Header.Set("Content-Type", badType)
	assertBlobStatus(t, recordBlobRequest(api, badRequest), http.StatusBadRequest)
	if spy.putCalls != 0 || spy.commitCalls != 2 {
		t.Fatalf("rejected upload calls Put=%d CommitUploadStage=%d, want 0 and 2", spy.putCalls, spy.commitCalls)
	}
	assertBlobDiskEntries(t, state, []string{wantHash})

	// Unauthorized callers are rejected before staging or commit.
	deniedBody, deniedType := blobMultipart(t, "/media", "denied.pdf", "", bytes.NewReader([]byte(blobPDF)))
	deniedRequest := blobRequest(t, http.MethodPost, blobRoute, blobHeaders("user:bob"), deniedBody)
	deniedRequest.Header.Set("Content-Type", deniedType)
	assertBlobStatus(t, recordBlobRequest(api, deniedRequest), http.StatusForbidden)
	if spy.putCalls != 0 || spy.commitCalls != 2 {
		t.Fatalf("denied upload calls Put=%d CommitUploadStage=%d, want 0 and 2", spy.putCalls, spy.commitCalls)
	}
	assertBlobDiskEntries(t, state, []string{wantHash})
}
