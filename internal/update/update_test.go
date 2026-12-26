package update

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseURLsUseSellerFork(t *testing.T) {
	apiURL := latestReleaseAPIURL()
	downloadURL := releaseDownloadURL("octopus-linux-x86_64.zip")

	for _, value := range []string{apiURL, downloadURL} {
		if !strings.Contains(value, "Seller-1990/octopus") {
			t.Fatalf("release URL does not use Seller-1990 fork: %s", value)
		}
		if strings.Contains(strings.ToLower(value), "hureru/octopus") {
			t.Fatalf("release URL still points to Hureru fork: %s", value)
		}
	}
}

func TestAutoUpdateSupported(t *testing.T) {
	if autoUpdateSupported("windows") {
		t.Fatal("Windows in-place self-update must remain disabled until executable replacement is supported")
	}
	if !autoUpdateSupported("linux") {
		t.Fatal("Linux builds (including containers) should support self-update")
	}
	if !autoUpdateSupported("darwin") {
		t.Fatal("Darwin builds should support self-update")
	}
}

func newTargetDir(t *testing.T, oldContent string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "octopus-updated")
	if err := os.WriteFile(target, []byte(oldContent), 0755); err != nil {
		t.Fatalf("write old binary: %v", err)
	}
	return dir, target
}

func assertTargetContent(t *testing.T, target, want string) {
	t.Helper()
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target binary: %v", err)
	}
	if string(data) != want {
		t.Fatalf("target binary = %q, want %q", data, want)
	}
}

func assertNoTempLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read target dir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp.") {
			t.Fatalf("staging leftover found: %s", entry.Name())
		}
	}
}

func makeZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, content := range entries {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", name, err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatalf("write zip entry %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestApplyBinaryOnDiskPlainSuccess(t *testing.T) {
	dir, target := newTargetDir(t, "OLD-CONTENT")
	if err := applyBinaryOnDisk([]byte("NEW-CONTENT"), false, dir, target, verifyUpdatedBinary); err != nil {
		t.Fatalf("applyBinaryOnDisk failed: %v", err)
	}
	assertTargetContent(t, target, "NEW-CONTENT")
	assertNoTempLeftovers(t, dir)
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("target mode = %o, want 0755", info.Mode().Perm())
	}
}

func TestApplyBinaryOnDiskZipSuccess(t *testing.T) {
	dir, target := newTargetDir(t, "OLD-CONTENT")
	data := makeZip(t, map[string]string{"octopus": "ZIP-NEW-CONTENT"})
	if err := applyBinaryOnDisk(data, true, dir, target, verifyUpdatedBinary); err != nil {
		t.Fatalf("applyBinaryOnDisk zip failed: %v", err)
	}
	assertTargetContent(t, target, "ZIP-NEW-CONTENT")
	assertNoTempLeftovers(t, dir)
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat target: %v", err)
	}
	if info.Mode().Perm() != 0755 {
		t.Fatalf("target mode = %o, want 0755", info.Mode().Perm())
	}
}

func TestApplyBinaryOnDiskVerifyFailureKeepsOldBinary(t *testing.T) {
	dir, target := newTargetDir(t, "OLD-CONTENT")
	verifyErr := errors.New("staged binary rejected")
	err := applyBinaryOnDisk([]byte("NEW-CONTENT"), false, dir, target, func(string) error {
		return verifyErr
	})
	if !errors.Is(err, verifyErr) {
		t.Fatalf("error = %v, want %v", err, verifyErr)
	}
	assertTargetContent(t, target, "OLD-CONTENT")
	assertNoTempLeftovers(t, dir)
}

func TestApplyBinaryOnDiskUnzipFailureKeepsOldBinary(t *testing.T) {
	dir, target := newTargetDir(t, "OLD-CONTENT")
	if err := applyBinaryOnDisk([]byte("not a zip"), true, dir, target, verifyUpdatedBinary); err == nil {
		t.Fatal("expected unzip failure")
	}
	assertTargetContent(t, target, "OLD-CONTENT")
	assertNoTempLeftovers(t, dir)
}

func TestApplyBinaryOnDiskWriteFailureKeepsOldBinary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read-only directory check does not apply to root")
	}
	dir, target := newTargetDir(t, "OLD-CONTENT")
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	defer func() { _ = os.Chmod(dir, 0755) }()
	if err := applyBinaryOnDisk([]byte("NEW-CONTENT"), false, dir, target, verifyUpdatedBinary); err == nil {
		t.Fatal("expected staged write failure in read-only directory")
	}
	assertTargetContent(t, target, "OLD-CONTENT")
	assertNoTempLeftovers(t, dir)
}

func TestApplyBinaryOnDiskRejectsZipSlip(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "data")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	target := filepath.Join(dir, "octopus-updated")
	if err := os.WriteFile(target, []byte("OLD-CONTENT"), 0755); err != nil {
		t.Fatalf("write old binary: %v", err)
	}
	data := makeZip(t, map[string]string{"../escape": "EVIL"})
	if err := applyBinaryOnDisk(data, true, dir, target, verifyUpdatedBinary); err == nil {
		t.Fatal("expected ZipSlip rejection")
	}
	assertTargetContent(t, target, "OLD-CONTENT")
	assertNoTempLeftovers(t, dir)
	if _, err := os.Stat(filepath.Join(parent, "escape")); !os.IsNotExist(err) {
		t.Fatalf("ZipSlip escape file created: %v", err)
	}
}

func TestUnzipRejectsZipSlip(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dest")
	if err := os.Mkdir(dest, 0755); err != nil {
		t.Fatalf("mkdir dest: %v", err)
	}
	data := makeZip(t, map[string]string{"../../outside": "EVIL"})
	if err := unzip(data, dest); err == nil {
		t.Fatal("unzip accepted ZipSlip entry")
	}
}

func TestVerifyUpdatedBinaryRequiresExecutable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "octopus")
	if err := os.WriteFile(path, []byte("content"), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := verifyUpdatedBinary(path); err == nil {
		t.Fatal("verifyUpdatedBinary accepted non-executable binary")
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if err := verifyUpdatedBinary(path); err != nil {
		t.Fatalf("verifyUpdatedBinary rejected executable binary: %v", err)
	}
}

func TestTempSiblingPathUnique(t *testing.T) {
	first := tempSiblingPath("/tmp/octopus")
	second := tempSiblingPath("/tmp/octopus")
	if first == second {
		t.Fatal("temporary staging paths collided")
	}
	if filepath.Dir(first) != "/tmp" {
		t.Fatalf("staging path not in target directory: %s", first)
	}
}
