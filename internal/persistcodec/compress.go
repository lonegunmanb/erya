package persistcodec

import (
	"bytes"
	"compress/flate"
	"io"
)

// Compress encodes data with fast deflate compression for persisted actor
// envelopes and binary transport payloads.
func Compress(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := flate.NewWriter(&buf, flate.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Decompress reverses Compress.
func Decompress(data []byte) (out []byte, err error) {
	r := flate.NewReader(bytes.NewReader(data))
	defer func() {
		if closeErr := r.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
	}()
	return io.ReadAll(r)
}
