package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/lonegunmanb/erya/internal/actor/catalog"
	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/lonegunmanb/erya/internal/collab"
	"github.com/lonegunmanb/erya/internal/domain"
	"github.com/lonegunmanb/erya/internal/protocol"
)

const (
	maxWriterUploadBytes    = 50 << 20
	maxPRStagingUploadBytes = 10 << 20
	maxBlobUploadBodyBytes  = 64 << 20
	maxBlobFieldBytes       = 64 << 10
)

type blobHandlers struct {
	client *ActorClient
	store  blob.BlobStore
}

func newBlobHandlers(client *ActorClient, store blob.BlobStore) *blobHandlers {
	return &blobHandlers{client: client, store: store}
}

func setBlobSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'; media-src 'self'")
}

func writeBlobNotFound(w http.ResponseWriter) {
	WriteError(w, http.StatusNotFound, "NOT_FOUND", "blob not found")
}

//nolint:gocognit,funlen // multipart uploads must validate framing, ordering, quota, authorization and cleanup in one transaction
func (h *blobHandlers) handleUpload(w http.ResponseWriter, r *http.Request) {
	setBlobSecurityHeaders(w)
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	if h.store == nil {
		WriteError(w, http.StatusServiceUnavailable, "BLOB_STORE_UNAVAILABLE", "blob store unavailable")
		return
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") || params["boundary"] == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid multipart upload")
		return
	}
	tracker := newMultipartFramingTracker(http.MaxBytesReader(w, r.Body, maxBlobUploadBodyBytes), params["boundary"])
	r.Body = tracker
	multipartReader, err := r.MultipartReader()
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid multipart upload")
		return
	}
	spacePath, title := "", ""
	spacePathSeen := false
	var staged *stagedUpload
	defer func() { staged.cleanup() }()
	for {
		part, err := multipartReader.NextPart()
		if errors.Is(err, io.EOF) {
			if !tracker.endedWithFinalBoundary() {
				WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "malformed multipart upload")
				return
			}
			break
		}
		if err != nil {
			writeMultipartReadError(w, err)
			return
		}
		switch part.FormName() {
		case "space_path":
			value, readErr := readBlobField(part)
			_ = part.Close()
			if readErr != nil {
				WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid upload field")
				return
			}
			if spacePathSeen {
				WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "duplicate space_path field")
				return
			}
			spacePathSeen = true
			spacePath = value
		case "title":
			value, readErr := readBlobField(part)
			_ = part.Close()
			if readErr != nil {
				WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid upload field")
				return
			}
			title = value
		case "file":
			if staged != nil {
				_ = part.Close()
				continue
			}
			// Until a unique space_path is resolved and authorized, cap
			// tentative staging at the read-only PR quota so a late scope cannot
			// force the server to buffer a full writer upload.
			stageLimit := int64(maxPRStagingUploadBytes)
			if spacePath != "" {
				authorized, authErr := h.authorizeUpload(w, r, principal, spacePath)
				if authErr != nil {
					return
				}
				stageLimit = authorized.quota
			}
			stagedPart, stageErr := h.stageUploadPart(r.Context(), part, stageLimit)
			if stageErr != nil {
				writeUploadStageError(w, stageErr)
				return
			}
			staged = stagedPart
			_ = part.Close()
		default:
			_ = part.Close()
		}
	}
	if staged == nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "file part is required")
		return
	}
	authorized, err := h.authorizeUpload(w, r, principal, spacePath)
	if err != nil {
		return
	}
	if staged.size > authorized.quota {
		WriteError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "blob exceeds upload quota")
		return
	}
	filename := strings.TrimSpace(staged.filename)
	if filename == "" {
		filename = "blob"
	}
	opts := blob.UploadOptions{
		SpacePath:  authorized.spacePath,
		Visibility: authorized.visibility,
		Filename:   filename,
		Title:      title,
		MaxBytes:   authorized.quota,
	}
	var meta blob.BlobMeta
	if stager, ok := h.store.(blob.UploadStager); ok && staged.stage != nil {
		meta, err = stager.CommitUploadStage(r.Context(), staged.stage, opts)
	} else {
		if _, err = staged.file.Seek(0, io.SeekStart); err == nil {
			meta, err = h.store.Put(r.Context(), staged.file, opts)
		}
	}
	if err != nil {
		switch {
		case errors.Is(err, blob.ErrBlobTooLarge):
			WriteError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "blob exceeds upload quota")
		case errors.Is(err, blob.ErrUnsupportedMediaType):
			WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "unsupported media type")
		default:
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				WriteError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "blob exceeds upload quota")
				return
			}
			writeInternalError(w)
		}
		return
	}
	WriteJSON(w, http.StatusCreated, meta)
}

var errMalformedUploadPart = errors.New("server: malformed upload part")

type multipartFramingState uint8

const (
	multipartFramingLineStart multipartFramingState = iota
	multipartFramingPadding
	multipartFramingCR
	multipartFramingInvalid
)

// multipartFramingTracker recognizes the closing delimiter line while the body
// streams through, accepting RFC 2046 transport padding and any epilogue.
type multipartFramingTracker struct {
	reader   io.Reader
	closing  []byte
	matched  int
	state    multipartFramingState
	sawFinal bool
	eof      bool
}

func newMultipartFramingTracker(reader io.Reader, boundary string) *multipartFramingTracker {
	return &multipartFramingTracker{
		reader:  reader,
		closing: []byte("--" + boundary + "--"),
		state:   multipartFramingLineStart,
	}
}

func (t *multipartFramingTracker) Read(p []byte) (int, error) {
	n, err := t.reader.Read(p)
	if n > 0 {
		t.consume(p[:n])
	}
	if errors.Is(err, io.EOF) {
		t.eof = true
	}
	return n, err
}

func (t *multipartFramingTracker) consume(chunk []byte) {
	for _, b := range chunk {
		switch t.state {
		case multipartFramingLineStart:
			if t.matched < len(t.closing) && b == t.closing[t.matched] {
				t.matched++
				if t.matched == len(t.closing) {
					t.matched = 0
					t.state = multipartFramingPadding
				}
				continue
			}
			if b == '\n' {
				t.matched = 0
			} else {
				t.state = multipartFramingInvalid
			}
		case multipartFramingPadding:
			switch b {
			case ' ', '\t':
			case '\r':
				t.state = multipartFramingCR
			case '\n':
				t.sawFinal = true
				t.state = multipartFramingLineStart
			default:
				t.state = multipartFramingInvalid
			}
		case multipartFramingCR:
			if b == '\n' {
				t.sawFinal = true
				t.state = multipartFramingLineStart
			} else {
				t.state = multipartFramingInvalid
			}
		case multipartFramingInvalid:
			if b == '\n' {
				t.matched = 0
				t.state = multipartFramingLineStart
			}
		}
	}
}

func (t *multipartFramingTracker) endedWithFinalBoundary() bool {
	return t.sawFinal || (t.eof && t.state == multipartFramingPadding)
}

func (t *multipartFramingTracker) Close() error {
	if closer, ok := t.reader.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

type stagedUpload struct {
	file     io.ReadWriteSeeker
	stage    blob.UploadStage
	filename string
	size     int64
	discard  func() error
}

func (s *stagedUpload) cleanup() {
	if s == nil || s.discard == nil {
		return
	}
	_ = s.discard()
	s.discard = nil
	s.file = nil
}

type authorizedUpload struct {
	spacePath  string
	visibility domain.Visibility
	quota      int64
}

func (h *blobHandlers) authorizeUpload(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
	spacePath string,
) (authorizedUpload, error) {
	if spacePath == "" {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "space_path is required")
		return authorizedUpload{}, errors.New("missing space_path")
	}
	norm, err := domain.NormalizeSpacePath(spacePath)
	if err != nil {
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid space path")
		return authorizedUpload{}, err
	}
	if err := enforceDelegationSpaceScope(r, norm, string(collab.DelegationScopeDraftWrite)); err != nil {
		writeDelegationForbidden(w)
		return authorizedUpload{}, err
	}
	snap, err := h.client.GetCatalogSnapshotPreservingArchived(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return authorizedUpload{}, err
	}
	node, exists := snap.Catalog.Spaces[norm]
	if !exists || node.Archived {
		writeBlobNotFound(w)
		return authorizedUpload{}, blob.ErrBlobNotFound
	}
	perm, err := domain.EffectivePermissions(snap.Catalog, principal, norm)
	if err != nil {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
		return authorizedUpload{}, err
	}
	quota, allowed := uploadQuotaFor(snap.Catalog, principal, norm, perm)
	if !allowed {
		WriteError(w, http.StatusForbidden, "PERMISSION_DENIED", "permission denied")
		return authorizedUpload{}, domain.ErrPermissionDenied
	}
	return authorizedUpload{
		spacePath:  norm,
		visibility: domain.EffectiveObjectVisibility(node.PackageVisibility, node.DefaultObjectVisibility),
		quota:      quota,
	}, nil
}

func (h *blobHandlers) stageUploadPart(
	ctx context.Context,
	part interface {
		io.Reader
		FileName() string
	},
	maxBytes int64,
) (*stagedUpload, error) {
	var (
		stage   io.ReadWriteSeeker
		discard func() error
	)
	var uploadStage blob.UploadStage
	if stager, ok := h.store.(blob.UploadStager); ok {
		stagedFile, err := stager.CreateUploadStage()
		if err != nil {
			return nil, fmt.Errorf("server: create upload staging file: %w", err)
		}
		stage = stagedFile
		uploadStage = stagedFile
		discard = stagedFile.Discard
	} else {
		tmp, err := os.CreateTemp("", "erya-blob-upload-*")
		if err != nil {
			return nil, fmt.Errorf("server: create upload staging file: %w", err)
		}
		name := tmp.Name()
		stage = tmp
		discard = func() error {
			closeErr := tmp.Close()
			removeErr := os.Remove(name)
			if closeErr != nil {
				return closeErr
			}
			return removeErr
		}
	}
	staged := &stagedUpload{file: stage, stage: uploadStage, filename: part.FileName(), discard: discard}
	buf := make([]byte, 32<<10)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			staged.cleanup()
			return nil, err
		}
		n, readErr := part.Read(buf)
		if n > 0 {
			if written+int64(n) > maxBytes {
				staged.cleanup()
				return nil, blob.ErrBlobTooLarge
			}
			if _, writeErr := stage.Write(buf[:n]); writeErr != nil {
				staged.cleanup()
				return nil, fmt.Errorf("server: stage upload part: %w", writeErr)
			}
			written += int64(n)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			staged.cleanup()
			return nil, fmt.Errorf("%w: %w", errMalformedUploadPart, readErr)
		}
	}
	staged.size = written
	return staged, nil
}

func writeMultipartReadError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		WriteError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "blob exceeds upload quota")
		return
	}
	WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid multipart upload")
}

func writeUploadStageError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	switch {
	case errors.Is(err, blob.ErrBlobTooLarge), errors.As(err, &maxErr):
		WriteError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "blob exceeds upload quota")
	case errors.Is(err, errMalformedUploadPart):
		WriteError(w, http.StatusBadRequest, "INVALID_INPUT", "invalid multipart upload")
	default:
		writeInternalError(w)
	}
}

func readBlobField(part io.Reader) (string, error) {
	raw, err := io.ReadAll(io.LimitReader(part, maxBlobFieldBytes+1))
	if err != nil {
		return "", err
	}
	if len(raw) > maxBlobFieldBytes {
		return "", errors.New("blob field too large")
	}
	return strings.TrimSpace(string(raw)), nil
}

func uploadQuotaFor(
	cat domain.CatalogState,
	principal protocol.CallerPrincipal,
	spacePath string,
	perm domain.PermissionMask,
) (int64, bool) {
	switch principal.Kind {
	case protocol.PrincipalAgent:
		if !perm.Has(domain.PermWrite) {
			return 0, false
		}
		mode, err := domain.EffectiveAgentMode(cat, spacePath)
		if err != nil || mode == domain.AgentModeReadOnly {
			return 0, false
		}
		return maxWriterUploadBytes, true
	case protocol.PrincipalUser:
		if perm.Has(domain.PermWrite) {
			return maxWriterUploadBytes, true
		}
		if perm.Has(domain.PermRead) {
			return maxPRStagingUploadBytes, true
		}
		return 0, false
	case protocol.PrincipalSystem:
		if perm.Has(domain.PermWrite) {
			return maxWriterUploadBytes, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func (h *blobHandlers) handleMeta(w http.ResponseWriter, r *http.Request) {
	setBlobSecurityHeaders(w)
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	meta, visible := h.authorizedMeta(w, r, principal)
	if !visible {
		return
	}
	WriteJSON(w, http.StatusOK, meta)
}

func (h *blobHandlers) handleDownload(w http.ResponseWriter, r *http.Request) {
	setBlobSecurityHeaders(w)
	principal, ok := principalFromRequest(w, r)
	if !ok {
		return
	}
	meta, visible := h.authorizedMeta(w, r, principal)
	if !visible {
		return
	}
	if h.store == nil {
		writeBlobNotFound(w)
		return
	}
	reader, err := h.store.Open(r.Context(), meta.BlobID)
	if err != nil {
		if errors.Is(err, blob.ErrBlobNotFound) {
			writeBlobNotFound(w)
			return
		}
		writeInternalError(w)
		return
	}
	defer func() { _ = reader.Close() }()
	w.Header().Set("Content-Type", meta.ContentType)
	if meta.MediaCategory != domain.MediaAudio && meta.MediaCategory != domain.MediaVideo {
		if disposition := mime.FormatMediaType("attachment", map[string]string{"filename": meta.Filename}); disposition != "" {
			w.Header().Set("Content-Disposition", disposition)
		}
	}
	http.ServeContent(&blobDownloadWriter{ResponseWriter: w}, r, meta.Filename, meta.CreatedAt, reader)
}

type blobDownloadWriter struct {
	http.ResponseWriter
}

func (w *blobDownloadWriter) WriteHeader(status int) {
	setBlobSecurityHeaders(w.ResponseWriter)
	w.ResponseWriter.WriteHeader(status)
}

func (w *blobDownloadWriter) Write(p []byte) (int, error) {
	setBlobSecurityHeaders(w.ResponseWriter)
	return w.ResponseWriter.Write(p)
}

func (h *blobHandlers) authorizedMeta(
	w http.ResponseWriter,
	r *http.Request,
	principal protocol.CallerPrincipal,
) (blob.BlobMeta, bool) {
	if h.store == nil {
		writeBlobNotFound(w)
		return blob.BlobMeta{}, false
	}
	blobID := chi.URLParam(r, "blobID")
	meta, err := h.store.Stat(r.Context(), blobID)
	if err != nil {
		if errors.Is(err, blob.ErrBlobNotFound) {
			writeBlobNotFound(w)
			return blob.BlobMeta{}, false
		}
		writeInternalError(w)
		return blob.BlobMeta{}, false
	}
	if err := enforceDelegationSpaceScope(r, meta.SpacePath, string(collab.DelegationScopeDraftRead)); err != nil {
		writeDelegationForbidden(w)
		return blob.BlobMeta{}, false
	}
	snap, err := h.client.GetCatalogSnapshotPreservingArchived(r.Context(), catalog.GetCatalogReq{Caller: &principal})
	if err != nil {
		writeInternalError(w)
		return blob.BlobMeta{}, false
	}
	node, exists := snap.Catalog.Spaces[meta.SpacePath]
	if !exists || node.Archived {
		writeBlobNotFound(w)
		return blob.BlobMeta{}, false
	}
	readable, err := domain.CanCallerReadObject(snap.Catalog, principal, meta.SpacePath, meta.SpacePath, meta.Visibility)
	if err != nil || !readable {
		writeBlobNotFound(w)
		return blob.BlobMeta{}, false
	}
	return meta, true
}
