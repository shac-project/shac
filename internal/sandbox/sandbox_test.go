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

package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"go.fuchsia.dev/shac-project/shac/internal/execsupport"
)

func TestMacSandbox_FilesystemWrite(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macSandbox is only supported on darwin")
	}
	t.Parallel()

	sb, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	rootDir := t.TempDir()
	readOnlyFile := filepath.Join(rootDir, "readonly.txt")
	if err := os.WriteFile(readOnlyFile, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	upgradedDir := t.TempDir()
	writableDir := filepath.Join(t.TempDir(), `writable "quoted" dir`)
	nestedReadOnlyDir := filepath.Join(writableDir, "readonly_sub")
	if err := os.MkdirAll(nestedReadOnlyDir, 0o700); err != nil {
		t.Fatal(err)
	}

	run := func(script string, args ...string) (string, error) {
		cmd := sb.Command(t.Context(), &Config{
			Cmd: append([]string{"/bin/sh", "-c", script, "sh"}, args...),
			Cwd: rootDir,
			Env: map[string]string{"PATH": "/usr/bin:/bin"},
			Mounts: []Mount{
				{Path: "", Writable: true},
				{Path: "off", Writable: true},
				{Path: rootDir, Writable: false},
				{Path: upgradedDir, Writable: false},
				{Path: upgradedDir, Writable: true},
				{Path: writableDir, Writable: true},
				{Path: nestedReadOnlyDir, Writable: false},
			},
		})
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		errRun := execsupport.Run(t.Context(), cmd)
		return out.String(), errRun
	}

	if out, err := run(`echo ok > "$1/allowed.txt" && echo ok > /dev/null`, writableDir); err != nil {
		t.Fatalf("expected write to writable mount and /dev/null to succeed: %v\noutput: %s", err, out)
	}
	if out, err := run(`echo ok > "$1/upgraded.txt"`, upgradedDir); err != nil {
		t.Fatalf("expected write to mount upgraded from read-only to writable to succeed: %v\noutput: %s", err, out)
	}
	if out, err := run(`touch "$1/denied.txt"`, rootDir); err == nil {
		t.Fatalf("expected write to read-only root to fail, succeeded with output: %s", out)
	}
	if out, err := run(`touch "$1/denied_sub.txt"`, nestedReadOnlyDir); err == nil {
		t.Fatalf("expected write to nested read-only mount to fail, succeeded with output: %s", out)
	}
	if out, err := run(`ln "$1" "$2/hardlink.txt"`, readOnlyFile, writableDir); err == nil {
		t.Fatalf("expected hard-linking read-only file into writable mount to fail, succeeded with output: %s", out)
	}
}

func TestEvalSymlinksBestEffort(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	t.Parallel()
	rawTmp := t.TempDir()
	realTmp, err := filepath.EvalSymlinks(rawTmp)
	if err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(rawTmp, "sym")
	subDir := filepath.Join(realTmp, "sub")
	targetDir := filepath.Join(subDir, "real")
	siblingDir := filepath.Join(subDir, "sibling")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(siblingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetDir, linkDir); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "missing leaf under symlink",
			in:   filepath.Join(linkDir, "missing", "leaf"),
			want: filepath.Join(targetDir, "missing", "leaf"),
		},
		{
			name: "dot-dot after symlink to existing dir",
			in:   linkDir + string(filepath.Separator) + ".." + string(filepath.Separator) + "sibling",
			want: siblingDir,
		},
		{
			name: "dot-dot after symlink with missing leaf",
			in:   linkDir + string(filepath.Separator) + ".." + string(filepath.Separator) + "sibling" + string(filepath.Separator) + "missing",
			want: filepath.Join(siblingDir, "missing"),
		},
	}
	for _, tc := range tests {
		if got := evalSymlinksBestEffort(tc.in); got != tc.want {
			t.Errorf("%s: evalSymlinksBestEffort(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}
