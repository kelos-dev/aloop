package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDemo(t *testing.T) {
	var out bytes.Buffer
	if err := run(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "The review moved to Friday at 3 PM.") != 1 ||
		!strings.Contains(out.String(), "1 received, 0 pending, 1 notification sent") {
		t.Fatalf("unexpected demo output: %s", out.String())
	}
}
