// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoBuildProducesRunnableBinary(t *testing.T) {
	sourceDir := t.TempDir()
	buildDir := t.TempDir()
	writeTestFile(t, sourceDir, "go.mod", "module example.com/devbuildtest\n\ngo 1.22\n")
	writeTestFile(t, sourceDir, "main.go", `package main

import "fmt"

var version = "unset"

func main() {
	fmt.Print(version)
}
`)

	cfg := Config{
		SourceDir:   sourceDir,
		BuildDir:    buildDir,
		AppDir:      sourceDir,
		Version:     "test-version",
		Commit:      "abc123",
		Date:        "today",
		Output:      io.Discard,
		ErrorOutput: io.Discard,
	}
	cfg.applyDefaults()

	output := filepath.Join(buildDir, "devbuildtest")
	if err := goBuild(cfg)(context.Background(), sourceDir, output); err != nil {
		t.Fatalf("build failed: %v", err)
	}
	got, err := exec.Command(output).CombinedOutput()
	if err != nil {
		t.Fatalf("run built binary: %v: %s", err, got)
	}
	if strings.TrimSpace(string(got)) != "test-version" {
		t.Fatalf("built binary reported version %q", got)
	}
}
