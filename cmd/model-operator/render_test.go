package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFileIfChanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "generated.json")
	if ch, err := writeFileIfChanged(p, []byte("a\n")); err != nil || !ch {
		t.Fatalf("first write: changed=%v err=%v", ch, err)
	}
	st1, _ := os.Stat(p)
	if ch, err := writeFileIfChanged(p, []byte("a\n")); err != nil || ch {
		t.Fatalf("same content must not rewrite: changed=%v err=%v", ch, err)
	}
	st2, _ := os.Stat(p)
	if !st1.ModTime().Equal(st2.ModTime()) {
		t.Error("an unchanged render touched the file")
	}
	if ch, err := writeFileIfChanged(p, []byte("b\n")); err != nil || !ch {
		t.Fatalf("changed content: changed=%v err=%v", ch, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "b\n" {
		t.Errorf("got %q", b)
	}
	if _, err := os.Stat(p + ".tmp"); err == nil {
		t.Error("temp file left behind")
	}
}
