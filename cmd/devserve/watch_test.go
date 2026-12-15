// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTestFile(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanSourceTracksBuildInputs(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "main.go", "package main\n")
	writeTestFile(t, root, "internal/ui/templates/home.html", "<h1>home</h1>\n")

	first, err := scanSource(root)
	if err != nil {
		t.Fatal(err)
	}
	if first.files != 2 {
		t.Fatalf("initial snapshot has %d files, want 2", first.files)
	}

	writeTestFile(t, root, "internal/ui/templates/home.html", "<h1>changed</h1>\n")
	second, err := scanSource(root)
	if err != nil {
		t.Fatal(err)
	}
	if second.digest == first.digest {
		t.Fatal("template change did not alter the snapshot")
	}

	writeTestFile(t, root, "main.go", "package main\n\nfunc main() {}\n")
	third, err := scanSource(root)
	if err != nil {
		t.Fatal(err)
	}
	if third.digest == second.digest {
		t.Fatal("Go source change did not alter the snapshot")
	}

	writeTestFile(t, root, "scripts/build.sh", "#!/bin/sh\n")
	fourth, err := scanSource(root)
	if err != nil {
		t.Fatal(err)
	}
	if fourth.digest == third.digest {
		t.Fatal("build script change did not alter the snapshot")
	}
}

func TestScanSourceIgnoresNonBuildFiles(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, root, "main.go", "package main\n")

	before, err := scanSource(root)
	if err != nil {
		t.Fatal(err)
	}

	ignored := []string{
		".env.local",
		".git/HEAD",
		".github/workflows/ci.yml",
		"docs/note.md",
		"data/butler.db",
		"scripts/tool.sh",
		"cmd/devserve/helper.go",
		"internal/ui/node_modules/pkg/index.js",
		"internal/ui/server_test.go",
		"Makefile",
		"Dockerfile.dev",
		"docker-compose.override.yml",
		"VERSION",
		"README.md",
	}
	for _, name := range ignored {
		writeTestFile(t, root, name, "ignored\n")
	}

	after, err := scanSource(root)
	if err != nil {
		t.Fatal(err)
	}
	if after.digest != before.digest {
		t.Fatalf("ignored files changed the snapshot: %d -> %d files", before.files, after.files)
	}
}
