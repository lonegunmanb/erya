package blob

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lonegunmanb/erya/internal/domain"
)

const (
	mimePDF          = "application/pdf"
	mimePNG          = "image/png"
	mimeJPEG         = "image/jpeg"
	mimeWebP         = "image/webp"
	mimeWAV          = "audio/wav"
	mimeOGG          = "audio/ogg"
	mimeMP3          = "audio/mpeg"
	mimeMP4          = "video/mp4"
	mimeM4A          = "audio/mp4"
	mimeWebM         = "video/webm"
	mimeDocx         = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	mimeXlsx         = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	mimePptx         = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	mimeTextPlain    = "text/plain; charset=utf-8"
	mimeTextMarkdown = "text/markdown; charset=utf-8"

	maxOOXMLZipEntries      = 4096
	maxOOXMLCentralDirBytes = 2 << 20
	zipTailReadLimit        = 66 * 1024
	ebmlDocTypeElementID    = 0x4282

	textSniffChunkSize = 32 << 10
	maxMarkupPrefixLen = len("<!doctype html")
)

var (
	pngMagic  = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	zipMagic  = []byte{'P', 'K', 0x03, 0x04}
	webmMagic = []byte{0x1a, 0x45, 0xdf, 0xa3}
	utf8BOM   = []byte{0xef, 0xbb, 0xbf}

	activeMarkupMarkers = [][]byte{
		[]byte("<!doctype html"),
		[]byte("<html"),
		[]byte("<svg"),
		[]byte("<script"),
		[]byte("<?xml"),
	}

	eocdSignature      = []byte{'P', 'K', 0x05, 0x06}
	zip64LocatorSig    = []byte{'P', 'K', 0x06, 0x07}
	zip64EOCDSignature = []byte{'P', 'K', 0x06, 0x06}
	centralDirSig      = []byte{'P', 'K', 0x01, 0x02}
)

// sniffContent determines MIME type and media category strictly from bytes.
// Filenames and client-supplied Content-Type are never trusted; a gated
// .txt/.md/.markdown extension only enables bounded UTF-8 text validation
// after every binary magic check has run.
func sniffContent(r io.ReaderAt, size int64, filename string) (string, string, error) {
	if r == nil || size <= 0 {
		return "", "", ErrUnsupportedMediaType
	}
	headerLen := int64(512)
	if size < headerLen {
		headerLen = size
	}
	header := make([]byte, headerLen)
	if _, err := r.ReadAt(header, 0); err != nil && !errors.Is(err, io.EOF) {
		return "", "", fmt.Errorf("blob: read media header: %w", err)
	}
	textMIME, textGated := gatedTextMIME(filename)
	if textGated && hasUTF16BOM(header) {
		return "", "", ErrUnsupportedMediaType
	}
	if bytes.HasPrefix(header, zipMagic) {
		return sniffOOXML(r, size)
	}
	switch {
	case bytes.HasPrefix(header, []byte("%PDF-")):
		return mimePDF, domain.MediaDocument, nil
	case bytes.HasPrefix(header, pngMagic):
		return mimePNG, domain.MediaImage, nil
	case len(header) >= 3 && header[0] == 0xff && header[1] == 0xd8 && header[2] == 0xff:
		return mimeJPEG, domain.MediaImage, nil
	case len(header) >= 12 && string(header[0:4]) == "RIFF" && string(header[8:12]) == "WEBP":
		return mimeWebP, domain.MediaImage, nil
	case len(header) >= 12 && string(header[0:4]) == "RIFF" && string(header[8:12]) == "WAVE":
		return mimeWAV, domain.MediaAudio, nil
	case bytes.HasPrefix(header, []byte("OggS")):
		return mimeOGG, domain.MediaAudio, nil
	case bytes.HasPrefix(header, []byte("ID3")):
		return mimeMP3, domain.MediaAudio, nil
	case len(header) >= 2 && header[0] == 0xff && header[1]&0xe0 == 0xe0:
		return mimeMP3, domain.MediaAudio, nil
	case len(header) >= 12 && string(header[4:8]) == "ftyp":
		if mime, category, ok := sniffISOFTYPBrand(header[8:12]); ok {
			return mime, category, nil
		}
	case bytes.HasPrefix(header, webmMagic):
		if sniffEBMLWebM(header) {
			return mimeWebM, domain.MediaVideo, nil
		}
	}
	if !textGated {
		return "", "", ErrUnsupportedMediaType
	}
	if err := validateTextDocument(r, size, header); err != nil {
		return "", "", err
	}
	return textMIME, domain.MediaDocument, nil
}

func gatedTextMIME(filename string) (string, bool) {
	base := strings.TrimSpace(filename)
	if idx := strings.LastIndexAny(base, `/\`); idx >= 0 {
		base = base[idx+1:]
	}
	dot := strings.LastIndexByte(base, '.')
	if dot < 0 {
		return "", false
	}
	switch strings.ToLower(base[dot:]) {
	case ".txt":
		return mimeTextPlain, true
	case ".md", ".markdown":
		return mimeTextMarkdown, true
	default:
		return "", false
	}
}

func hasUTF16BOM(header []byte) bool {
	return len(header) >= 2 &&
		((header[0] == 0xff && header[1] == 0xfe) || (header[0] == 0xfe && header[1] == 0xff))
}

type textDocumentValidator struct {
	carry        []byte
	started      bool
	skipSpace    bool
	prefixDone   bool
	markupPrefix []byte
}

// validateTextDocument scans the complete file in bounded chunks, carrying an
// incomplete UTF-8 rune across chunk boundaries while enforcing UTF-8 validity,
// control-character bans, and the leading active-markup denylist.
func validateTextDocument(r io.ReaderAt, size int64, header []byte) error {
	validator := &textDocumentValidator{skipSpace: true}
	start := 0
	if bytes.HasPrefix(header, utf8BOM) {
		start = len(utf8BOM)
	}
	if err := validator.write(header[start:]); err != nil {
		return err
	}
	buf := make([]byte, textSniffChunkSize)
	for offset := int64(len(header)); offset < size; {
		chunkLen := int(min(int64(len(buf)), size-offset))
		n, err := r.ReadAt(buf[:chunkLen], offset)
		if n > 0 {
			if writeErr := validator.write(buf[:n]); writeErr != nil {
				return writeErr
			}
			offset += int64(n)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("blob: read text content: %w", err)
		}
		if n == 0 {
			break
		}
	}
	return validator.finish()
}

func (v *textDocumentValidator) write(p []byte) error {
	if len(v.carry) > 0 {
		combined := make([]byte, 0, len(v.carry)+len(p))
		combined = append(combined, v.carry...)
		combined = append(combined, p...)
		v.carry = v.carry[:0]
		p = combined
	}
	for len(p) > 0 {
		if !utf8.FullRune(p) {
			v.carry = append(v.carry[:0], p...)
			return nil
		}
		r, n := utf8.DecodeRune(p)
		if r == utf8.RuneError && n == 1 {
			return ErrUnsupportedMediaType
		}
		if err := v.acceptRune(r); err != nil {
			return err
		}
		v.started = true
		p = p[n:]
	}
	return nil
}

func (v *textDocumentValidator) finish() error {
	if len(v.carry) > 0 || !v.started {
		return ErrUnsupportedMediaType
	}
	return nil
}

func (v *textDocumentValidator) acceptRune(r rune) error {
	if r == 0 || r == 0x7f || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') {
		return ErrUnsupportedMediaType
	}
	if v.prefixDone {
		return nil
	}
	if v.skipSpace {
		if unicode.IsSpace(r) {
			return nil
		}
		v.skipSpace = false
	}
	if r >= utf8.RuneSelf {
		v.prefixDone = true
		return nil
	}
	b := byte(r) //nolint:gosec // r is an ASCII rune already bounded by utf8.RuneSelf
	if b >= 'A' && b <= 'Z' {
		b += 'a' - 'A'
	}
	v.markupPrefix = append(v.markupPrefix, b)
	possible := false
	for _, marker := range activeMarkupMarkers {
		if bytes.HasPrefix(v.markupPrefix, marker) {
			return ErrUnsupportedMediaType
		}
		if bytes.HasPrefix(marker, v.markupPrefix) {
			possible = true
		}
	}
	if !possible || len(v.markupPrefix) >= maxMarkupPrefixLen {
		v.prefixDone = true
	}
	return nil
}

func sniffISOFTYPBrand(rawBrand []byte) (string, string, bool) {
	brand := strings.ToUpper(strings.TrimRight(string(rawBrand), "\x00 "))
	switch brand {
	case "M4A", "M4B", "M4P", "F4A":
		return mimeM4A, domain.MediaAudio, true
	case "M4V", "MP4",
		"ISOM", "ISO2", "ISO3", "ISO4", "ISO5", "ISO6", "ISO7", "ISO8", "ISO9",
		"MP41", "MP42", "MP71", "AVC1", "MSNV", "DASH", "F4V",
		"NDAS", "NDSC", "NDSH", "NDSM", "NDSP", "NDSS", "NDXC", "NDXH", "NDXM", "NDXP", "NDXS":
		return mimeMP4, domain.MediaVideo, true
	default:
		// HEIC (heic/mif1), AVIF (avif/avis), QuickTime (qt  ) and other
		// non-whitelisted ISO-BMFF containers are rejected even with an .mp4 name.
		return "", "", false
	}
}

func sniffEBMLWebM(header []byte) bool {
	docType, found, ok := parseEBMLDocType(header)
	if !ok || !found {
		return false
	}
	return strings.EqualFold(strings.TrimRight(docType, "\x00 "), "webm")
}

// parseEBMLDocType walks the top-level EBML header children within header bytes.
// It returns ok=false for malformed or oversized headers so callers fail closed.
func parseEBMLDocType(header []byte) (string, bool, bool) {
	if len(header) < 5 || !bytes.HasPrefix(header, webmMagic) {
		return "", false, false
	}
	pos := 4
	headerSize, n, ok := readEBMLVint(header[pos:])
	if !ok || n <= 0 {
		return "", false, false
	}
	if isUnknownEBMLSize(header[pos:], n) {
		return "", false, false
	}
	pos += n
	if headerSize < 0 || int64(len(header)-pos) < headerSize {
		return "", false, false
	}
	end := pos + int(headerSize)
	for pos < end {
		id, idLen, ok := readEBMLID(header[pos:end])
		if !ok {
			return "", false, false
		}
		pos += idLen
		childSize, sizeLen, ok := readEBMLVint(header[pos:end])
		if !ok || sizeLen <= 0 || isUnknownEBMLSize(header[pos:end], sizeLen) {
			return "", false, false
		}
		pos += sizeLen
		if childSize < 0 || int64(end-pos) < childSize {
			return "", false, false
		}
		if id == ebmlDocTypeElementID {
			return string(header[pos : pos+int(childSize)]), true, true
		}
		pos += int(childSize)
	}
	return "", false, true
}

func readEBMLID(data []byte) (uint64, int, bool) {
	length, ok := ebmlVintLength(data)
	if !ok || length <= 0 || length > 4 || len(data) < length {
		return 0, 0, false
	}
	var id uint64
	for i := range length {
		id = (id << 8) | uint64(data[i])
	}
	return id, length, true
}

func readEBMLVint(data []byte) (int64, int, bool) {
	length, ok := ebmlVintLength(data)
	if !ok || length <= 0 || len(data) < length {
		return 0, 0, false
	}
	var value uint64
	value = uint64(data[0] & (0xff >> length))
	for i := 1; i < length; i++ {
		value = (value << 8) | uint64(data[i])
	}
	if value > uint64(^uint64(0)>>1) {
		return 0, 0, false
	}
	return int64(value), length, true
}

func ebmlVintLength(data []byte) (int, bool) {
	if len(data) == 0 || data[0] == 0 {
		return 0, false
	}
	length := 1
	mask := byte(0x80)
	for mask != 0 && data[0]&mask == 0 {
		length++
		mask >>= 1
	}
	if length > 8 || mask == 0 {
		return 0, false
	}
	return length, true
}

func isUnknownEBMLSize(data []byte, length int) bool {
	if len(data) < length || length <= 0 {
		return true
	}
	mask := byte(0xff >> length)
	if data[0]&mask != mask {
		return false
	}
	for i := 1; i < length; i++ {
		if data[i] != 0xff {
			return false
		}
	}
	return true
}

type zipCentralDirectory struct {
	totalEntries uint64
	cdOffset     uint64
	cdSize       uint64
}

func sniffOOXML(r io.ReaderAt, size int64) (string, string, error) {
	dir, ok := readZipCentralDirectory(r, size)
	if !ok {
		return "", "", ErrUnsupportedMediaType
	}
	cd := make([]byte, int(dir.cdSize))                                                     //nolint:gosec // cdSize was bounded by maxOOXMLCentralDirBytes
	if _, err := r.ReadAt(cd, int64(dir.cdOffset)); err != nil && !errors.Is(err, io.EOF) { //nolint:gosec // cdOffset was bounded by the archive size
		return "", "", ErrUnsupportedMediaType
	}
	var hasContentTypes, hasWord, hasExcel, hasPowerPoint bool
	entries, valid := scanCentralDirectory(cd, dir.totalEntries, func(name string) {
		switch {
		case name == "[Content_Types].xml":
			hasContentTypes = true
		case strings.HasPrefix(name, "word/"):
			hasWord = true
		case strings.HasPrefix(name, "xl/"):
			hasExcel = true
		case strings.HasPrefix(name, "ppt/"):
			hasPowerPoint = true
		}
	})
	if !valid || entries != dir.totalEntries || !hasContentTypes {
		return "", "", ErrUnsupportedMediaType
	}
	switch {
	case hasWord:
		return mimeDocx, domain.MediaDocument, nil
	case hasExcel:
		return mimeXlsx, domain.MediaDocument, nil
	case hasPowerPoint:
		return mimePptx, domain.MediaDocument, nil
	default:
		return "", "", ErrUnsupportedMediaType
	}
}

// scanCentralDirectory walks exactly the bounded central-directory bytes,
// enforcing the declared entry budget before touching each record and
// requiring the records to consume the directory exactly.
func scanCentralDirectory(cd []byte, maxEntries uint64, visit func(string)) (uint64, bool) {
	if maxEntries == 0 || maxEntries > maxOOXMLZipEntries {
		return 0, false
	}
	pos := 0
	var count uint64
	for pos < len(cd) {
		if count >= maxEntries {
			return 0, false
		}
		if len(cd)-pos < 46 || !bytes.Equal(cd[pos:pos+4], centralDirSig) {
			return 0, false
		}
		nameLen := int(binary.LittleEndian.Uint16(cd[pos+28 : pos+30]))
		extraLen := int(binary.LittleEndian.Uint16(cd[pos+30 : pos+32]))
		commentLen := int(binary.LittleEndian.Uint16(cd[pos+32 : pos+34]))
		recordLen := 46 + nameLen + extraLen + commentLen
		if recordLen < 46 || pos+recordLen > len(cd) {
			return 0, false
		}
		visit(string(cd[pos+46 : pos+46+nameLen]))
		pos += recordLen
		count++
	}
	if count == 0 || pos != len(cd) {
		return 0, false
	}
	return count, true
}

// readZipCentralDirectory inspects the EOCD (and ZIP64 record when present)
// and returns the bounded central-directory location before any per-entry
// allocation happens.
func readZipCentralDirectory(r io.ReaderAt, size int64) (zipCentralDirectory, bool) {
	if r == nil || size < 22 {
		return zipCentralDirectory{}, false
	}
	tailLen := int64(zipTailReadLimit)
	if size < tailLen {
		tailLen = size
	}
	tail := make([]byte, tailLen)
	if _, err := r.ReadAt(tail, size-tailLen); err != nil && !errors.Is(err, io.EOF) {
		return zipCentralDirectory{}, false
	}
	eocdPos := bytes.LastIndex(tail, eocdSignature)
	for eocdPos >= 0 && eocdPos+22 <= len(tail) {
		commentLen := int(binary.LittleEndian.Uint16(tail[eocdPos+20 : eocdPos+22]))
		if eocdPos+22+commentLen == len(tail) {
			break
		}
		if eocdPos == 0 {
			eocdPos = -1
			break
		}
		next := bytes.LastIndex(tail[:eocdPos], eocdSignature)
		eocdPos = next
	}
	if eocdPos < 0 || eocdPos+22 > len(tail) {
		return zipCentralDirectory{}, false
	}
	totalEntries := uint64(binary.LittleEndian.Uint16(tail[eocdPos+10 : eocdPos+12]))
	cdSize := uint64(binary.LittleEndian.Uint32(tail[eocdPos+12 : eocdPos+16]))
	cdOffset := uint64(binary.LittleEndian.Uint32(tail[eocdPos+16 : eocdPos+20]))
	needsZip64 := totalEntries == 0xffff || cdSize == 0xffffffff || cdOffset == 0xffffffff
	if needsZip64 {
		var ok bool
		totalEntries, cdSize, cdOffset, ok = readZip64DirectoryMetadata(r, size, tail, eocdPos)
		if !ok {
			return zipCentralDirectory{}, false
		}
	}
	if totalEntries == 0 || totalEntries > maxOOXMLZipEntries {
		return zipCentralDirectory{}, false
	}
	if cdSize == 0 || cdSize > maxOOXMLCentralDirBytes {
		return zipCentralDirectory{}, false
	}
	if cdOffset > uint64(size) || cdSize > uint64(size)-cdOffset {
		return zipCentralDirectory{}, false
	}
	return zipCentralDirectory{totalEntries: totalEntries, cdOffset: cdOffset, cdSize: cdSize}, true
}

func readZip64DirectoryMetadata(
	r io.ReaderAt,
	size int64,
	tail []byte,
	eocdPos int,
) (uint64, uint64, uint64, bool) {
	locatorPos := eocdPos - 20
	if locatorPos < 0 || !bytes.Equal(tail[locatorPos:locatorPos+4], zip64LocatorSig) {
		return 0, 0, 0, false
	}
	zip64Offset := binary.LittleEndian.Uint64(tail[locatorPos+8 : locatorPos+16])
	if size < 0 || zip64Offset > uint64(size) || uint64(size)-zip64Offset < 56 {
		return 0, 0, 0, false
	}
	record := make([]byte, 56)
	if _, err := r.ReadAt(record, int64(zip64Offset)); err != nil && !errors.Is(err, io.EOF) { //nolint:gosec // zip64Offset was bounded by archive size above
		return 0, 0, 0, false
	}
	if !bytes.Equal(record[0:4], zip64EOCDSignature) {
		return 0, 0, 0, false
	}
	totalEntries := binary.LittleEndian.Uint64(record[32:40])
	cdSize := binary.LittleEndian.Uint64(record[40:48])
	cdOffset := binary.LittleEndian.Uint64(record[48:56])
	return totalEntries, cdSize, cdOffset, true
}
