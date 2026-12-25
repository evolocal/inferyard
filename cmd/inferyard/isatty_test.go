package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsTerminalFileNonTerminals(t *testing.T) {
	if isTerminalFile(nil) {
		t.Fatal("nil *os.File must not be a terminal")
	}

	regPath := filepath.Join(t.TempDir(), "regular.txt")
	reg, err := os.Create(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if isTerminalFile(reg) {
		t.Fatal("regular file must not be a terminal")
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	if isTerminalFile(devNull) {
		t.Fatal("os.DevNull must not be a terminal")
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	if isTerminalFile(pr) || isTerminalFile(pw) {
		t.Fatal("pipe endpoints must not be terminals")
	}
}
