package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A backup from before 2.8.0, when the database had another file name, is
// refused before anything is written.
func TestRestoreBefore280(t *testing.T) {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "server.db", Mode: 0o600, Size: 1})
	_, _ = tw.Write([]byte("x"))
	_ = tw.Close()
	_ = gz.Close()
	dest := filepath.Join(t.TempDir(), "data")
	err := RestoreDataArchive(&b, dest, false, nil)
	if err == nil || !strings.Contains(err.Error(), "restore it with boatyard-server 2.9.0") {
		t.Errorf("got %v", err)
	}
	if ents, _ := os.ReadDir(dest); len(ents) > 0 {
		t.Errorf("left %v", ents)
	}
}
