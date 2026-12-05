package documents

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// PDFGuardScanner validates PDF and allowed image payloads synchronously without
// requiring an external ClamAV daemon. It blocks EICAR payloads, executable/script
// binaries, and malformed/truncated PDFs.
type PDFGuardScanner struct{}

func (PDFGuardScanner) ScanBytes(_ context.Context, data []byte) (string, string, error) {
	if len(data) == 0 {
		return "infected", "empty file payload", nil
	}
	if bytes.Contains(data, []byte(eicarTestSignature)) {
		return "infected", "EICAR test signature detected", nil
	}

	// Reject common executable headers and active script payloads even if appended after a valid header.
	forbiddenPrefixes := [][]byte{
		[]byte("MZ"),
		{0x7f, 'E', 'L', 'F'},
		{0xfe, 0xed, 0xfa, 0xce},
		{0xfe, 0xed, 0xfa, 0xcf},
		{0xcf, 0xfa, 0xed, 0xfe},
		{0xce, 0xfa, 0xed, 0xfe},
		[]byte("#!/"),
	}
	for _, p := range forbiddenPrefixes {
		if bytes.HasPrefix(data, p) {
			return "infected", "executable binary signature rejected", nil
		}
	}

	lowerSample := bytes.ToLower(data)
	for _, tag := range [][]byte{[]byte("<script"), []byte("<?php"), []byte("<svg")} {
		if bytes.Contains(lowerSample, tag) {
			return "infected", "embedded script or SVG tag rejected", nil
		}
	}

	if bytes.HasPrefix(data, []byte("%PDF-1.")) || bytes.HasPrefix(data, []byte("%PDF-2.")) {
		hasEOF := bytes.Contains(data, []byte("%%EOF"))
		hasStructure := bytes.Contains(data, []byte("endobj")) || bytes.Contains(data, []byte("/Root")) || bytes.Contains(data, []byte("/Catalog"))
		if !hasEOF || !hasStructure {
			return "infected", "invalid or truncated PDF structure", nil
		}
		return "clean", "pdf_guard structural scan passed", nil
	}

	if bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) ||
		bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
		return "clean", "pdf_guard image scan passed", nil
	}

	return "infected", "unrecognized file structure", nil
}

// ClamAVScanner streams uploaded bytes to a clamd daemon over TCP using the
// standard zINSTREAM protocol.
type ClamAVScanner struct {
	addr    string
	timeout time.Duration
}

func NewClamAVScanner(addr string, timeout time.Duration) *ClamAVScanner {
	if strings.TrimSpace(addr) == "" {
		addr = "127.0.0.1:3310"
	}
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &ClamAVScanner{
		addr:    strings.TrimSpace(addr),
		timeout: timeout,
	}
}

func (s *ClamAVScanner) ScanBytes(ctx context.Context, data []byte) (string, string, error) {
	if len(data) == 0 {
		return "infected", "empty file payload", nil
	}
	// Run cheap structural pre-checks before streaming to clamd.
	if status, detail, _ := (PDFGuardScanner{}).ScanBytes(ctx, data); status == "infected" {
		return status, detail, nil
	}

	dialer := &net.Dialer{Timeout: s.timeout}
	conn, err := dialer.DialContext(ctx, "tcp", s.addr)
	if err != nil {
		return "scan_failed", "clamd connection failed", err
	}
	defer conn.Close()

	deadline := time.Now().Add(s.timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		return "scan_failed", "clamd write failed", err
	}

	const chunkSize = 64 * 1024
	var lenBuf [4]byte
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		chunk := data[off:end]
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(chunk)))
		if _, err := conn.Write(lenBuf[:]); err != nil {
			return "scan_failed", "clamd stream failed", err
		}
		if _, err := conn.Write(chunk); err != nil {
			return "scan_failed", "clamd stream failed", err
		}
	}
	// End-of-stream 0-byte chunk.
	binary.BigEndian.PutUint32(lenBuf[:], 0)
	if _, err := conn.Write(lenBuf[:]); err != nil {
		return "scan_failed", "clamd termination failed", err
	}

	respBytes, err := io.ReadAll(io.LimitReader(conn, 4096))
	if err != nil && !errors.Is(err, io.EOF) {
		return "scan_failed", "clamd read failed", err
	}
	resp := strings.TrimSpace(strings.TrimRight(string(respBytes), "\x00"))
	switch {
	case strings.HasSuffix(resp, "OK"):
		return "clean", "clamav scan passed", nil
	case strings.Contains(resp, "FOUND"):
		return "infected", resp, nil
	default:
		return "scan_failed", resp, fmt.Errorf("unexpected clamd response: %q", resp)
	}
}
