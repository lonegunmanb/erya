package cli

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

const maxPayloadBytes = 4 << 20

// readJSONPayload loads a bounded JSON object from a file path or stdin ("-").
func readJSONPayload(path string, stdin io.Reader, dst any) error {
	if strings.ContainsRune(path, '\x00') {
		return usageError("payload path contains invalid NUL byte")
	}
	if path == "" {
		return usageError("payload path must not be blank")
	}
	data, err := readPayloadBytes(path, stdin)
	if err != nil {
		return err
	}
	if !utf8.Valid(data) {
		return usageError("payload must be valid UTF-8")
	}
	trimmed := trimJSONWhitespace(data)
	if len(trimmed) == 0 {
		return usageError("payload must not be empty")
	}
	if trimmed[0] != '{' {
		return usageError("payload must be a JSON object")
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return usageError("invalid JSON payload")
	}
	return nil
}

func trimJSONWhitespace(data []byte) []byte {
	start := 0
	for start < len(data) && isJSONWhitespace(data[start]) {
		start++
	}
	end := len(data)
	for end > start && isJSONWhitespace(data[end-1]) {
		end--
	}
	return data[start:end]
}

func isJSONWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func readPayloadBytes(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return readBoundedPayload(stdin)
	}
	file, err := os.Open(path) //nolint:gosec // The CLI payload file path is explicitly supplied by the caller.
	if err != nil {
		return nil, usageError("failed to open payload file")
	}
	defer func() { _ = file.Close() }()
	return readBoundedPayload(file)
}

func readBoundedPayload(reader io.Reader) ([]byte, error) {
	if reader == nil {
		return nil, usageError("payload input is unavailable")
	}
	data, err := io.ReadAll(io.LimitReader(reader, maxPayloadBytes+1))
	if err != nil {
		return nil, usageError("failed to read payload")
	}
	if len(data) > maxPayloadBytes {
		return nil, usageError("payload exceeds 4 MiB limit")
	}
	return data, nil
}
