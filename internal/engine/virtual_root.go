// Copyright 2026 The Shac Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package engine

import (
	"os"
	"path"
	"path/filepath"

	"go.fuchsia.dev/shac-project/shac/internal/sandbox"
)

// materializeStdinRoot creates a copy of root under tmpdir in which the file
// at relPath has the given content. The file's ancestor directories are real
// directories and every other entry is a symlink into root, except for .git,
// since git would see the symlinked directories as deleted files. It returns
// the copy's root, using "/" separators like resolveRoot, and the extra
// sandbox mounts that the symlinks need.
func materializeStdinRoot(root, tmpdir, relPath string, content []byte, writableRoot bool) (string, []sandbox.Mount, error) {
	dir, err := os.MkdirTemp(tmpdir, "stdin-root")
	if err != nil {
		return "", nil, err
	}
	// Resolve symlinks so that paths reported by subprocesses match the root,
	// e.g. on macOS where the temporary directory is under the /var symlink.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", nil, err
	}
	shadowedPaths := make(map[string]bool)
	for p := relPath; p != "."; p = path.Dir(p) {
		shadowedPaths[p] = true
	}
	var mounts []sandbox.Mount
	if err := populateRealRootSymlinks(root, root, dir, "", false, writableRoot, shadowedPaths, map[string]bool{}, &mounts); err != nil {
		return "", nil, err
	}
	dst := filepath.Join(dir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", nil, err
	}
	if err := os.WriteFile(dst, content, 0o600); err != nil {
		return "", nil, err
	}
	return filepath.ToSlash(dir), mounts, nil
}

// populateRealRootSymlinks populates dstDir with symlinks to the entries of
// realDir, except for a top-level .git. Directories in shadowedPaths, or every
// directory if expandAllDirs is set, are recreated as real directories and
// populated recursively, and other shadowed paths are left out.
func populateRealRootSymlinks(realRoot, realDir, dstDir, relPrefix string, expandAllDirs, writableRoot bool, shadowedPaths, seenMounts map[string]bool, extraMounts *[]sandbox.Mount) error {
	entries, err := os.ReadDir(realDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if relPrefix == "" && name == ".git" {
			continue
		}
		rel := name
		if relPrefix != "" {
			rel = relPrefix + "/" + name
		}
		srcPath := filepath.Join(realDir, name)
		dstPath := filepath.Join(dstDir, name)
		if e.IsDir() && (shadowedPaths[rel] || expandAllDirs) {
			if err := os.MkdirAll(dstPath, 0o700); err != nil {
				return err
			}
			if err := populateRealRootSymlinks(realRoot, srcPath, dstPath, rel, expandAllDirs, writableRoot, shadowedPaths, seenMounts, extraMounts); err != nil {
				return err
			}
			continue
		}
		if !shadowedPaths[rel] {
			linkTarget := srcPath
			if e.Type()&os.ModeSymlink != 0 {
				if resolved, evalErr := filepath.EvalSymlinks(srcPath); evalErr == nil {
					linkTarget = resolved
					if !isWithinDir(resolved, realRoot) && !seenMounts[resolved] {
						seenMounts[resolved] = true
						*extraMounts = append(*extraMounts, sandbox.Mount{
							Path:     resolved,
							Writable: writableRoot,
						})
					}
				}
			}
			if err := os.Symlink(linkTarget, dstPath); err != nil {
				return err
			}
		}
	}
	return nil
}

func isWithinDir(target, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel == "." || filepath.IsLocal(rel)
}
