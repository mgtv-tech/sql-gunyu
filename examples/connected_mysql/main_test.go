package main

import (
	"bytes"
	"os/exec"
	"testing"
)

func TestInvalidConnectionConfigKeepsCredentialsOutOfOutput(t *testing.T) {
	cmd := exec.Command("go", "run", ".")
	t.Setenv("SQL_GUNYU_MYSQL_DSN", "sample:ignored@credential-marker@tcp(localhost)/demo?timeout=invalid")
	output, err := cmd.CombinedOutput()
	if err == nil || !bytes.Contains(output, []byte("Failed to initialize MySQL Agent")) {
		t.Fatal("expected a local configuration error before connecting")
	}
	if bytes.Contains(output, []byte("credential-marker")) {
		t.Error("connection credentials appeared in the example output")
	}
}
