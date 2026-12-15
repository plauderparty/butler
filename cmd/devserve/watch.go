// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
)

type snapshot struct {
	digest string
	files  int
}

// The build only produces the root package and what it imports. Runtime data,
// tooling, documentation and deployment files do not affect the binary.
var ignoredTopDirs = map[string]struct{}{
	".git":    {},
	".cache":  {},
	".github": {},
	"backups": {},
	"bin":     {},
	"data":    {},
	"deploy":  {},
	"dist":    {},
	"docs":    {},
	"pb_data": {},
}

// scanSource fingerprints every file that can influence the application build.
// Size and modification time are sufficient for change detection across bind
// mounts, including editors that replace files atomically.
func scanSource(root string) (snapshot, error) {
	h := sha256.New()
	count := 0

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			return walkErr
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)

		if entry.IsDir() {
			if shouldIgnoreDir(rel, entry.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || shouldIgnoreFile(rel, entry.Name()) {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00%d\n", rel, info.Size(), info.ModTime().UnixNano())
		count++
		return nil
	})
	if err != nil {
		return snapshot{}, err
	}
	return snapshot{digest: hex.EncodeToString(h.Sum(nil)), files: count}, nil
}

func shouldIgnoreDir(rel, name string) bool {
	if name == "node_modules" {
		return true
	}
	if _, ok := ignoredTopDirs[topLevel(rel)]; ok {
		return true
	}
	// The supervisor and its tests are not linked into the application.
	return rel == "cmd/devserve"
}

func topLevel(rel string) string {
	if i := strings.IndexByte(rel, '/'); i >= 0 {
		return rel[:i]
	}
	return rel
}

func shouldIgnoreFile(rel, name string) bool {
	if topLevel(rel) == "scripts" {
		return rel != "scripts/build.sh"
	}
	if strings.HasPrefix(name, ".env") ||
		strings.HasPrefix(name, "Dockerfile") ||
		strings.HasPrefix(name, "docker-compose") {
		return true
	}
	switch name {
	case "Makefile", "VERSION", "versions.env", ".gitignore", ".dockerignore":
		return true
	}
	if strings.HasSuffix(name, "~") || strings.HasSuffix(name, "_test.go") {
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".md", ".swp", ".swo":
		return true
	default:
		return false
	}
}
