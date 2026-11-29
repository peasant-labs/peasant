package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"testing"
)

// v0.24.0 shipped a 143,302,818-byte Linux binary that v0.23.0's 128 MiB limit
// refused. The extraction path must accept a binary of that size class.
func TestExtractPeasantBinaryAcceptsBinaryLargerThanOldLimit(t *testing.T) {
	const size = 144 << 20
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "peasant", Mode: 0o755, Size: size, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(tw, zeroReader{}, size); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	binary, _, err := extractPeasantBinary(archive.Bytes())
	if err != nil {
		t.Fatalf("extractPeasantBinary refused a %d-byte binary: %v", size, err)
	}
	if len(binary) != size {
		t.Fatalf("extracted %d bytes, want %d", len(binary), size)
	}
}

// A Windows release asset is the bare executable, downloaded under the archive
// limit and then checked against the binary limit.
func TestUpgradeArchiveLimitCoversBinaryLimit(t *testing.T) {
	if upgradeArchiveLimit < upgradeBinaryLimit {
		t.Fatalf("upgradeArchiveLimit %d is below upgradeBinaryLimit %d; a bare Windows executable at the binary limit could not be downloaded", upgradeArchiveLimit, upgradeBinaryLimit)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
