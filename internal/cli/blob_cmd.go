package cli

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lonegunmanb/erya/internal/blob"
	"github.com/spf13/cobra"
)

const (
	blobUploadPath   = "/api/v1/blobs"
	blobDownloadPath = "/api/v1/blobs/"
)

func newBlobCmd(rt *Runtime) *cobra.Command {
	cmd := newGroupCommand("blob", "Upload, inspect, and download evidence attachments")
	cmd.AddCommand(newBlobUploadCmd(rt), newBlobMetaCmd(rt), newBlobDownloadCmd(rt))
	return cmd
}

func newBlobUploadCmd(rt *Runtime) *cobra.Command {
	var spacePath, title string
	cmd := &cobra.Command{
		Use:   "upload <file>",
		Short: "Upload an evidence attachment",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(spacePath) == "" {
				return usageError("--space is required")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			meta, err := uploadBlob(cmd.Context(), client, args[0], spacePath, title)
			if err != nil {
				return err
			}
			return renderBlobMeta(cmd, rt, meta)
		},
	}
	cmd.Flags().StringVar(&spacePath, "space", "", "target space path")
	cmd.Flags().StringVar(&title, "title", "", "optional attachment title")
	return cmd
}

func newBlobMetaCmd(rt *Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "meta <blob-id>",
		Short: "Show attachment metadata",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := rt.Client()
			if err != nil {
				return err
			}
			var meta blob.BlobMeta
			if err := client.DoJSON(
				cmd.Context(),
				http.MethodGet,
				blobMetaPath(args[0]),
				nil,
				nil,
				&meta,
			); err != nil {
				return err
			}
			return renderBlobMeta(cmd, rt, meta)
		},
	}
}

func newBlobDownloadCmd(rt *Runtime) *cobra.Command {
	var outPath string
	cmd := &cobra.Command{
		Use:   "download <blob-id>",
		Short: "Download an attachment to a local file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(outPath) == "" {
				return usageError("--out is required")
			}
			client, err := rt.Client()
			if err != nil {
				return err
			}
			return downloadBlob(cmd.Context(), client, args[0], outPath)
		},
	}
	cmd.Flags().StringVar(&outPath, "out", "", "destination file path")
	return cmd
}

func blobMetaPath(blobID string) string {
	return blobDownloadPath + url.PathEscape(blobID) + "/meta"
}

func blobContentPath(blobID string) string {
	return blobDownloadPath + url.PathEscape(blobID)
}

func uploadBlob(
	ctx context.Context,
	client *Client,
	filePath, spacePath, title string,
) (blob.BlobMeta, error) {
	info, statErr := os.Stat(filePath)
	if statErr == nil && !info.Mode().IsRegular() {
		return blob.BlobMeta{}, generalError(nil, "upload input must be a regular file")
	}
	file, err := os.Open(filePath) //nolint:gosec // user-supplied attachment path is the command's intended input
	if err != nil {
		return blob.BlobMeta{}, generalError(
			nil,
			"failed to open upload file: %s",
			sanitizeErrorText(err.Error(), client.opts.Token),
		)
	}
	defer func() { _ = file.Close() }()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() {
		return blob.BlobMeta{}, generalError(nil, "upload input must be a regular file")
	}
	target, err := client.resolveTargetURL(blobUploadPath, nil)
	if err != nil {
		return blob.BlobMeta{}, err
	}
	pipeReader, pipeWriter := io.Pipe()
	writer := multipart.NewWriter(pipeWriter)
	contentType := writer.FormDataContentType()
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- writeBlobMultipart(pipeWriter, writer, file, filepath.Base(filePath), spacePath, title)
	}()
	abortWriter := func(cause error) {
		_ = pipeReader.CloseWithError(cause)
		_ = file.Close()
		waitUploadWriter(writeDone)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, pipeReader)
	if err != nil {
		abortWriter(err)
		return blob.BlobMeta{}, generalError(nil, "failed to build request")
	}
	if err := client.applyHeaders(req, false, true); err != nil {
		abortWriter(err)
		return blob.BlobMeta{}, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := client.httpClient.Do(req)
	if err != nil {
		abortWriter(err)
		return blob.BlobMeta{}, generalError(
			nil,
			"request failed: %s",
			sanitizeErrorText(err.Error(), client.opts.Token),
		)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := readBoundedBody(resp.Body)
	if readErr != nil {
		abortWriter(readErr)
		return blob.BlobMeta{}, readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = pipeReader.CloseWithError(errUploadResponseReceived)
		_ = file.Close()
		waitUploadWriter(writeDone)
		return blob.BlobMeta{}, handleResponse(resp.StatusCode, raw, nil, client.opts.Token)
	}
	writeErr := <-writeDone
	if writeErr != nil {
		return blob.BlobMeta{}, generalError(
			nil,
			"failed to stream upload: %s",
			sanitizeErrorText(writeErr.Error(), client.opts.Token),
		)
	}
	var meta blob.BlobMeta
	if err := handleResponse(resp.StatusCode, raw, &meta, client.opts.Token); err != nil {
		return blob.BlobMeta{}, err
	}
	return meta, nil
}

var errUploadResponseReceived = errors.New("upload response received before request body completed")

func waitUploadWriter(done <-chan error) {
	if err := <-done; err != nil {
		return
	}
}

func writeBlobMultipart(
	pipeWriter *io.PipeWriter,
	writer *multipart.Writer,
	file *os.File,
	filename, spacePath, title string,
) error {
	fail := func(err error) error {
		_ = pipeWriter.CloseWithError(err)
		return err
	}
	if err := writer.WriteField("space_path", spacePath); err != nil {
		return fail(err)
	}
	if title != "" {
		if err := writer.WriteField("title", title); err != nil {
			return fail(err)
		}
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		return fail(err)
	}
	if _, err := io.Copy(part, file); err != nil {
		return fail(err)
	}
	if err := writer.Close(); err != nil {
		return fail(err)
	}
	return pipeWriter.Close()
}

func downloadBlob(ctx context.Context, client *Client, blobID, outPath string) error {
	target, err := client.resolveTargetURL(blobContentPath(blobID), nil)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return generalError(nil, "failed to build request")
	}
	if err := client.applyHeaders(req, false, true); err != nil {
		return err
	}
	resp, err := client.httpClient.Do(req)
	if err != nil {
		return generalError(
			nil,
			"request failed: %s",
			sanitizeErrorText(err.Error(), client.opts.Token),
		)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return generalError(nil, "unexpected redirect response (refused to follow)")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, readErr := readBoundedBody(resp.Body)
		if readErr != nil {
			return readErr
		}
		return decodeAPIError(resp.StatusCode, raw, client.opts.Token)
	}
	return writeBlobDownload(resp.Body, outPath)
}

func writeBlobDownload(body io.Reader, outPath string) error {
	dir := filepath.Dir(outPath)
	tmp, err := os.CreateTemp(dir, ".erya-blob-*")
	if err != nil {
		return generalError(nil, "failed to create download file: %s", sanitizeErrorText(err.Error(), ""))
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, body); err != nil {
		_ = tmp.Close()
		return generalError(nil, "failed to write download: %s", sanitizeErrorText(err.Error(), ""))
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return generalError(nil, "failed to sync download: %s", sanitizeErrorText(err.Error(), ""))
	}
	if err := tmp.Close(); err != nil {
		return generalError(nil, "failed to close download: %s", sanitizeErrorText(err.Error(), ""))
	}
	if err := os.Rename(tmpName, outPath); err != nil {
		return generalError(nil, "failed to finalize download: %s", sanitizeErrorText(err.Error(), ""))
	}
	cleanup = false
	return nil
}

func renderBlobMeta(cmd *cobra.Command, rt *Runtime, meta blob.BlobMeta) error {
	if rt.opts.JSON {
		return writeJSONOutput(cmd, meta)
	}
	row := []string{
		escapeTextValue(meta.BlobID),
		escapeTextValue(meta.SpacePath),
		escapeTextValue(meta.MediaCategory),
		escapeTextValue(meta.ContentType),
		strconv.FormatInt(meta.SizeBytes, 10),
		escapeTextValue(meta.Filename),
		escapeTextValue(meta.Title),
	}
	if err := WriteTable(
		cmd.OutOrStdout(),
		[]string{"BLOB_ID", "SPACE", "MEDIA", "CONTENT_TYPE", "SIZE", "FILENAME", "TITLE"},
		[][]string{row},
	); err != nil {
		return generalError(err, "failed to write blob output")
	}
	return nil
}
