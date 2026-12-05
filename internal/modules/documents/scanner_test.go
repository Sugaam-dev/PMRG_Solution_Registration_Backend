package documents

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestPDFGuardScanner(t *testing.T) {
	scanner := PDFGuardScanner{}
	ctx := context.Background()

	validPDF := []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog /Root 1 0 R >>\nendobj\n%%EOF\n")
	if status, _, err := scanner.ScanBytes(ctx, validPDF); err != nil || status != "clean" {
		t.Fatalf("expected clean valid PDF, got status=%q err=%v", status, err)
	}

	cases := []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"eicar", []byte("%PDF-1.4\n" + eicarTestSignature + "\nendobj\n%%EOF")},
		{"pe_executable", []byte("MZ\x90\x00\x03\x00\x00\x00")},
		{"elf_binary", []byte("\x7fELF\x02\x01\x01\x00")},
		{"embedded_script", []byte("%PDF-1.4\n<script>alert(1)</script>\nendobj\n%%EOF")},
		{"truncated_pdf_no_eof", []byte("%PDF-1.4\n1 0 obj\nendobj")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, err := scanner.ScanBytes(ctx, tc.data)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if status != "infected" {
				t.Fatalf("expected infected for %s, got %q", tc.name, status)
			}
		})
	}
}

func startMockClamd(t *testing.T, reply string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				cmd, err := r.ReadString('\x00')
				if err != nil || cmd != "zINSTREAM\x00" {
					return
				}
				for {
					var szBuf [4]byte
					if _, err := io.ReadFull(r, szBuf[:]); err != nil {
						return
					}
					sz := binary.BigEndian.Uint32(szBuf[:])
					if sz == 0 {
						break
					}
					if _, err := io.CopyN(io.Discard, r, int64(sz)); err != nil {
						return
					}
				}
				_, _ = io.WriteString(c, reply+"\x00")
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestClamAVScanner(t *testing.T) {
	validPDF := []byte("%PDF-1.4\n1 0 obj\n<< /Type /Catalog >>\nendobj\n%%EOF\n")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	t.Run("clean", func(t *testing.T) {
		addr := startMockClamd(t, "stream: OK")
		s := NewClamAVScanner(addr, 2*time.Second)
		st, _, err := s.ScanBytes(ctx, validPDF)
		if err != nil || st != "clean" {
			t.Fatalf("expected clean, got status=%q err=%v", st, err)
		}
	})

	t.Run("infected", func(t *testing.T) {
		addr := startMockClamd(t, "stream: Win.Test.Trojan FOUND")
		s := NewClamAVScanner(addr, 2*time.Second)
		st, detail, err := s.ScanBytes(ctx, validPDF)
		if err != nil || st != "infected" || !strings.Contains(detail, "FOUND") {
			t.Fatalf("expected infected with FOUND detail, got status=%q detail=%q err=%v", st, detail, err)
		}
	})

	t.Run("unexpected_reply", func(t *testing.T) {
		addr := startMockClamd(t, "stream: ERROR broken")
		s := NewClamAVScanner(addr, 2*time.Second)
		st, _, err := s.ScanBytes(ctx, validPDF)
		if err == nil || st != "scan_failed" {
			t.Fatalf("expected scan_failed error, got status=%q err=%v", st, err)
		}
	})
}
