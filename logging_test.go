package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotatingFileRotatesAndCloses(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")

	w, err := newRotatingFile(path, 16)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("first-entry\n")); err != nil {
		t.Fatal(err)
	}
	// 追加后超过上限：旧内容轮转到 .old，新内容写入新文件。
	if _, err := w.Write([]byte("second-entry\n")); err != nil {
		t.Fatal(err)
	}
	oldData, err := os.ReadFile(path + ".old")
	if err != nil {
		t.Fatalf("read rotated file: %v", err)
	}
	if !strings.Contains(string(oldData), "first-entry") {
		t.Errorf("rotated file = %q, want first-entry", oldData)
	}
	newData, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(newData) != "second-entry\n" {
		t.Errorf("new log file = %q, want second-entry", newData)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("after-close\n")); err == nil {
		t.Error("write after Close should fail")
	}
}
