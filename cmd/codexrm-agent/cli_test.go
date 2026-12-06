package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

func TestCLIHelpAndPasswordInput(t *testing.T) {
	for _, args := range [][]string{{"help"}, {"config", "--help"}, {"pair", "--help"}} {
		var output bytes.Buffer
		if err := runCLI(context.Background(), args, nil, &output, &output); err != nil || !strings.Contains(output.String(), "set-settings-password") {
			t.Fatalf("help for %v: %v", args, err)
		}
	}
	const secret = "unused-very-secret-example"
	err := runCLI(context.Background(), []string{"config", "set-settings-password", secret}, nil, io.Discard, io.Discard)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatal("inline password was accepted or echoed")
	}
	for _, input := range []string{"x\r\n", "x\n", "x", "x\nwhatever was in the next line"} {
		line, err := readSecretLine(strings.NewReader(input), 1)
		if err != nil || line != "x" {
			t.Fatalf("read %q: %q %v", input, line, err)
		}
	}
	for _, input := range []string{"", "too long", "too long\r\n"} {
		if _, err := readSecretLine(strings.NewReader(input), 1); err == nil {
			t.Fatal("missing or oversized secret accepted")
		}
	}
	if line, err := readSecretLine(strings.NewReader("\n"), 1); err != nil || line != "" {
		t.Fatal("empty enrollment-key line should be accepted to clear it")
	}
}
