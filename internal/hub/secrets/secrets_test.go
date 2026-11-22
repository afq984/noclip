package secrets

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestPersistenceAndModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	s, e := Load(dir)
	if e != nil {
		t.Fatal(e)
	}
	again, e := Load(dir)
	if e != nil || !reflect.DeepEqual(s, again) {
		t.Fatal("secrets changed", e)
	}
	if e = os.Chmod(filepath.Join(dir, "secrets.json"), 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = Load(dir); e == nil {
		t.Fatal("accepted world-readable secret")
	}
	os.Chmod(filepath.Join(dir, "secrets.json"), 0600)
	os.Chmod(dir, 0755)
	if _, e = Load(dir); e == nil {
		t.Fatal("accepted public directory")
	}
}
