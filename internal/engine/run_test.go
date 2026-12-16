// Copyright 2023 The Shac Authors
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
	"context"
	"crypto/md5"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.fuchsia.dev/shac-project/shac/internal/execsupport"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestRun_Fail(t *testing.T) {
	t.Parallel()
	scratchDir := t.TempDir()
	data := []struct {
		name string
		o    Options
		err  string
	}{
		{
			"config path is a directory",
			Options{
				config: ".",
			},
			func() string {
				if runtime.GOOS == "windows" {
					return "...Incorrect function."
				}
				return "... is a directory"
			}(),
		},
		{
			"absolute entrypoint path",
			Options{
				EntryPoint: func() string {
					if runtime.GOOS == "windows" {
						return "c:\\invalid"
					}
					return "/dev/null"
				}(),
			},
			"entrypoint file must not be an absolute path",
		},
		{
			"malformed config file",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star", ``)
				writeFile(t, root, "shac.textproto", "bad")
				return Options{
					Dir: root,
				}
			}(),
			//
			"...unexpected EOF",
		},
		{
			"config file with unknown field",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star", ``)
				writeFile(t, root, "shac.textproto", "unknown_field: true\n")
				return Options{
					Dir: root,
				}
			}(),
			"...unknown field: unknown_field",
		},
		{
			"config file with newer min_shac_version and unknown field",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star", ``)
				writeFile(t, root, "shac.textproto",
					"min_shac_version: \"2000\"\n"+
						"unknown_field: true\n")
				return Options{
					Dir: root,
				}
			}(),
			fmt.Sprintf("min_shac_version specifies unsupported version \"2000\", running %s", Version),
		},
		{
			"no shac.star file",
			Options{
				Dir:        scratchDir,
				EntryPoint: "entrypoint.star",
			},
			fmt.Sprintf("no entrypoint.star file in repository root: %s", scratchDir),
		},
		{
			"no shac.star file and invalid vars",
			Options{
				Dir:        scratchDir,
				EntryPoint: "entrypoint.star",
				Vars: map[string]string{
					"this_is_an_invalid_var": "foo",
				},
			},
			// Missing entrypoint file errors should be prioritized over invalid
			// var errors.
			fmt.Sprintf("no entrypoint.star file in repository root: %s", scratchDir),
		},
		{
			"no shac.star files (recursive)",
			Options{
				Dir:        scratchDir,
				Recurse:    true,
				EntryPoint: "entrypoint.star",
			},
			fmt.Sprintf("no entrypoint.star files found in %s", scratchDir),
		},
		{
			"nonexistent directory",
			Options{
				Dir: "!!!this-is-a-file-that-does-not-exist!!!",
			},
			"no such directory: !!!this-is-a-file-that-does-not-exist!!!",
		},
		{
			"not a directory",
			Options{
				Dir: func() string {
					writeFile(t, scratchDir, "foo.txt", "")
					return filepath.Join(scratchDir, "foo.txt")
				}(),
			},
			fmt.Sprintf("not a directory: %s", filepath.Join(scratchDir, "foo.txt")),
		},
		{
			"invalid var",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.textproto", "")
				writeFile(t, root, "shac.star", ``)
				return Options{
					Dir: root,
					Vars: map[string]string{
						"unknown_var": "",
					},
				}
			}(),
			"var not declared in shac.textproto: unknown_var",
		},
		{
			"invalid var with no config file",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star", ``)
				return Options{
					Dir: root,
					Vars: map[string]string{
						"unknown_var": "",
					},
				}
			}(),
			"var must be declared in a shac.textproto file: unknown_var",
		},
		{
			"invalid allowlist item",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						AllowList: []string{"does-not-exist"},
					},
				}
			}(),
			"check does not exist: does-not-exist",
		},
		{
			"invalid denylist item",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						DenyList: []string{"does-not-exist"},
					},
				}
			}(),
			"check does not exist: does-not-exist",
		},
		{
			"allowlisted and denylisted",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						AllowList: []string{"cb"},
						DenyList:  []string{"cb"},
					},
				}
			}(),
			"checks cannot be both allowed and denied: cb",
		},
		{
			"multiple invalid allowlist items",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						AllowList: []string{"does-not-exist", "cb", "also-does-not-exist"},
					},
				}
			}(),
			"checks do not exist: also-does-not-exist, does-not-exist",
		},
		{
			"invalid FormatterFiltering",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						FormatterFiltering: FormatterFiltering(3),
					},
				}
			}(),
			"invalid FormatterFiltering value: 3",
		},
		{
			"all checks filtered out",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						FormatterFiltering: OnlyFormatters,
					},
				}
			}(),
			"no checks to run",
		},
		{
			"unmatched allowlist glob",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						AllowList: []string{"does-not-exist*"},
					},
				}
			}(),
			"no checks match: does-not-exist*",
		},
		{
			"all allowlisted checks excluded by denylist",
			func() Options {
				root := t.TempDir()
				writeFile(t, root, "shac.star",
					"def cb(ctx):",
					"    pass",
					"shac.register_check(cb)")
				return Options{
					Dir: root,
					Filter: CheckFilter{
						AllowList: []string{"c*"},
						DenyList:  []string{"*b"},
					},
				}
			}(),
			"no checks to run",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			o := data[i].o
			o.Report = &reportNoPrint{t: t}
			err := Run(t.Context(), &o)
			if err == nil {
				t.Fatal("expecting an error")
			}
			s := err.Error()
			if strings.HasPrefix(data[i].err, "...") {
				if !strings.HasSuffix(s, data[i].err[3:]) {
					t.Fatal(err)
				}
			} else if diff := cmp.Diff(data[i].err, s); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRun_DirOverridden(t *testing.T) {
	t.Parallel()

	data := []struct {
		name string
		// The full error message often includes the directory, hence a function
		// so it's easier to construct the values.
		dir  string
		want string
	}{
		{
			"git-aware",
			func() string {
				root := makeGit(t)
				writeFile(t, root, "shac.star", `print("hello")`)

				// If shac is pointed at a subdirectory of a git repo, it should
				// discover and run checks defined anywhere in the repo.
				subdir := filepath.Join(root, "a", "b")
				mkdirAll(t, subdir)
				return subdir
			}(),
			"[//shac.star:1] hello\n",
		},
	}

	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, data[i].dir, "", false, false, data[i].want)
		})
	}
}

func TestRun_SpecificFiles(t *testing.T) {
	// Not parallelized because it calls os.Chdir.

	root := resolvedTempDir(t)

	writeFile(t, root, "shac.textproto", prototext.Format(&Document{
		Ignore: []string{
			// Specifying files on the command line should override ignores.
			"*.py",
		},
	}))

	writeFile(t, root, "python.py", "a python file")
	writeFile(t, root, "rust.rs", "a rust file")

	copySCM(t, root)

	data := []struct {
		name         string
		starlarkFile string
		want         string
		files        []string
		workDir      string
	}{
		{
			name:         "affected files (no files specified)",
			starlarkFile: "ctx-scm-affected_files.star",
			want: "[//ctx-scm-affected_files.star:19] \n" +
				scmStarlarkFiles("") +
				"rust.rs: \n" +
				"shac.textproto: \n" +
				"\n",
			files:   nil,
			workDir: root,
		},
		{
			name:         "affected files (relative path specified)",
			starlarkFile: "ctx-scm-affected_files.star",
			want: "[//ctx-scm-affected_files.star:19] \n" +
				"python.py: \n" +
				"rust.rs: \n" +
				"\n",
			files:   []string{"python.py", "rust.rs"},
			workDir: root,
		},
		{
			name:         "affected files (absolute path specified)",
			starlarkFile: "ctx-scm-affected_files.star",
			want: "[//ctx-scm-affected_files.star:19] \n" +
				"python.py: \n" +
				"rust.rs: \n" +
				"\n",
			files: []string{filepath.Join(root, "python.py"), filepath.Join(root, "rust.rs")},
			// Absolute paths should work even outside the root.
			workDir: t.TempDir(),
		},
		{
			name:         "all files",
			starlarkFile: "ctx-scm-all_files.star",
			want: "[//ctx-scm-all_files.star:19] \n" +
				"ctx-scm-affected_files-affected_lines.star: \n" +
				"ctx-scm-affected_files-glob.star: \n" +
				"ctx-scm-affected_files-include_deleted.star: \n" +
				"ctx-scm-affected_files.star: \n" +
				"ctx-scm-all_files-all_negative_glob.star: \n" +
				"ctx-scm-all_files-glob.star: \n" +
				"ctx-scm-all_files-include_deleted.star: \n" +
				"ctx-scm-all_files.star: \n" +
				"python.py: \n" +
				"rust.rs: \n" +
				"shac.textproto: \n" +
				"\n",
			files:   []string{"python.py", "rust.rs"},
			workDir: root,
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			originalWd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chdir(data[i].workDir); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := os.Chdir(originalWd); err != nil {
					t.Fatal(err)
				}
			}()
			testStarlarkPrint(t, root, data[i].starlarkFile, false, false, data[i].want, data[i].files...)
		})
	}

	// When recursion is enabled and specific files are listed, all shac.star
	// files on disk that could apply to those files should still be loaded even
	// if those shac.star files are not in the listed files.
	t.Run("recursive shac.star files discovered", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()

		files := []string{
			"root.py",
			filepath.Join("dir1", "dir2", "nested.py"),
		}
		for _, f := range files {
			writeFile(t, root, f, "")
		}

		writeFile(t, root, "shac.star",
			`shac.register_check(
				shac.check(
					lambda ctx: print("hi from root"),
					name="root_check",
				)
			)`)
		writeFile(t, root, "dir1/shac.star",
			`shac.register_check(
				shac.check(
					lambda ctx: print("hi from dir1"),
					name="dir1_check",
				)
			)`)
		writeFile(t, root, "dir1/dir2/shac.star",
			`shac.register_check(
				shac.check(
					lambda ctx: print("hi from dir1/dir2"),
					name="dir2_check",
				)
			)`)

		r := reportPrint{t: t}
		var absFiles []string
		for _, f := range files {
			absFiles = append(absFiles, filepath.Join(root, f))
		}
		o := Options{Report: &r, Dir: root, Files: absFiles, Recurse: true}

		if err := Run(t.Context(), &o); err != nil {
			t.Fatal(err)
		}

		// The output comes from multiple checks that run in a nondeterministic
		// order, so the ordering of the output lines may vary.
		gotLines := strings.Split(strings.Trim(r.b.String(), "\n"), "\n")
		slices.Sort(gotLines)

		wantLines := []string{
			"[//dir1/dir2/shac.star:3] hi from dir1/dir2",
			"[//dir1/shac.star:3] hi from dir1",
			"[//shac.star:3] hi from root",
		}

		if diff := cmp.Diff(wantLines, gotLines); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestRun_SpecificFiles_Directory(t *testing.T) {
	t.Parallel()

	root := resolvedTempDir(t)

	mkdirAll(t, filepath.Join(root, "subdir"))
	writeFile(t, root, filepath.Join("subdir", "file1.txt"), "file1")
	writeFile(t, root, filepath.Join("subdir", "file2.txt"), "file2")

	writeFile(t, root, "shac.star", `
def cb(ctx):
  out = "\n"
  for path in ctx.scm.affected_files():
    out += path + "\n"
  print(out)
shac.register_check(cb)
`)

	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root, Files: []string{filepath.Join(root, "subdir")}}

	if err := Run(t.Context(), &o); err != nil {
		t.Fatalf("Run(%+v) failed: %s", o, err)
	}

	got := r.b.String()
	want := "[//shac.star:6] \n" +
		"subdir/file1.txt\n" +
		"subdir/file2.txt\n\n"

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Run(%+v) output mismatch (-want +got):\n%s", o, diff)
	}
}

func TestRun_SpecificFiles_Directory_Git(t *testing.T) {
	t.Parallel()

	root := makeGit(t)

	mkdirAll(t, filepath.Join(root, "subdir"))
	writeFile(t, root, filepath.Join("subdir", "unmodified.txt"), "content")
	writeFile(t, root, filepath.Join("subdir", "modified.txt"), "content")

	runGit(t, root, "add", "subdir/unmodified.txt", "subdir/modified.txt")
	runGit(t, root, "commit", "-m", "Add files in subdir")

	writeFile(t, root, filepath.Join("subdir", "modified.txt"), "modified content")
	writeFile(t, root, filepath.Join("subdir", "untracked.txt"), "untracked content")
	writeFile(t, root, filepath.Join("subdir", "git_ignored.txt"), "git ignored content")
	writeFile(t, root, ".gitignore", "subdir/git_ignored.txt\n")
	writeFile(t, root, "shac.textproto", prototext.Format(&Document{
		Ignore: []string{
			"/subdir/shac_ignored.txt",
		},
	}))
	writeFile(t, root, filepath.Join("subdir", "shac_ignored.txt"), "shac ignored content")

	writeFile(t, root, "shac.star", `
def cb(ctx):
  out = "\n"
  for path, meta in ctx.scm.affected_files().items():
    out += path + ": " + meta.action + "\n"
    ctx.emit.finding(level = "notice", message = "checked", filepath = path)
  print(out)
shac.register_check(cb)
`)

	tests := []struct {
		name     string
		files    []string
		allFiles bool
		want     string
	}{
		{
			name:  "directory",
			files: []string{filepath.Join(root, "subdir")},
			want: "[//shac.star:7] \n" +
				"subdir/modified.txt: M\n" +
				"subdir/untracked.txt: A\n\n",
		},
		{
			name:  "explicit_untracked_file",
			files: []string{filepath.Join(root, "subdir", "untracked.txt")},
			want: "[//shac.star:7] \n" +
				"subdir/untracked.txt: A\n\n",
		},
		{
			name:  "explicit_git_ignored_file",
			files: []string{filepath.Join(root, "subdir", "git_ignored.txt")},
			want: "[//shac.star:7] \n" +
				"subdir/git_ignored.txt: \n\n",
		},
		{
			name:  "explicit_shac_ignored_file",
			files: []string{filepath.Join(root, "subdir", "shac_ignored.txt")},
			want: "[//shac.star:7] \n" +
				"subdir/shac_ignored.txt: A\n\n",
		},
		{
			name:  "explicit_unmodified_file",
			files: []string{filepath.Join(root, "subdir", "unmodified.txt")},
			want: "[//shac.star:7] \n" +
				"subdir/unmodified.txt: \n\n",
		},
		{
			name: "explicit_unmodified_and_modified_files_remain_sorted",
			files: []string{
				filepath.Join(root, "subdir", "git_ignored.txt"),
				filepath.Join(root, "subdir", "modified.txt"),
				filepath.Join(root, "subdir", "unmodified.txt"),
			},
			want: "[//shac.star:7] \n" +
				"subdir/git_ignored.txt: \n" +
				"subdir/modified.txt: M\n" +
				"subdir/unmodified.txt: \n\n",
		},
		{
			name:     "directory_with_all_files",
			files:    []string{filepath.Join(root, "subdir")},
			allFiles: true,
			want: "[//shac.star:7] \n" +
				"subdir/modified.txt: M\n" +
				"subdir/unmodified.txt: \n" +
				"subdir/untracked.txt: A\n\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := reportEmitPrint{t: t}
			o := Options{Report: &r, Dir: root, Files: tc.files, AllFiles: tc.allFiles}

			if err := Run(t.Context(), &o); err != nil {
				t.Fatalf("Run(%+v) failed: %s", o, err)
			}

			got := r.b.String()
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Run(%+v) output mismatch (-want +got):\n%s", o, diff)
			}
		})
	}
}

// Not parallel and must not call t.Parallel(): it temporarily redirects
// os.Stderr to capture the warning, which would race with any test running
// concurrently.
func TestRun_SpecificFiles_Directory_NoAffectedWarning(t *testing.T) {
	root := makeGit(t)

	mkdirAll(t, filepath.Join(root, "clean_dir1"))
	mkdirAll(t, filepath.Join(root, "clean_dir2"))
	writeFile(t, root, filepath.Join("clean_dir1", "unmodified.txt"), "content")
	writeFile(t, root, filepath.Join("clean_dir2", "unmodified.txt"), "content")
	writeFile(t, root, "shac.star", `
def cb(ctx):
  for path in ctx.scm.affected_files():
    print(path)
shac.register_check(cb)
`)
	runGit(t, root, "add", "clean_dir1/unmodified.txt", "clean_dir2/unmodified.txt", "shac.star")
	runGit(t, root, "commit", "-m", "Add clean dirs")
	// Add another commit so clean_dir*/unmodified.txt are not affected in HEAD~1..HEAD.
	writeFile(t, root, "other.txt", "other")
	runGit(t, root, "add", "other.txt")
	runGit(t, root, "commit", "-m", "Modify other.txt")

	tests := []struct {
		name       string
		files      []string
		wantStderr string
	}{
		{
			name:       "single_directory",
			files:      []string{filepath.Join(root, "clean_dir1")},
			wantStderr: "WARNING: No affected files in the specified directory; pass --all to analyze all files in the directory\n",
		},
		{
			name: "multiple_directories",
			files: []string{
				filepath.Join(root, "clean_dir1"),
				filepath.Join(root, "clean_dir2"),
			},
			wantStderr: "WARNING: No affected files in the specified directories; pass --all to analyze all files in the directories\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stderrPath := filepath.Join(t.TempDir(), "stderr")
			stderr, err := os.Create(stderrPath)
			if err != nil {
				t.Fatalf("os.Create(%q) failed: %s", stderrPath, err)
			}
			origStderr := os.Stderr
			os.Stderr = stderr
			t.Cleanup(func() {
				os.Stderr = origStderr
				stderr.Close()
			})

			r := reportPrint{t: t}
			o := Options{Report: &r, Dir: root, Files: tc.files}
			if err := Run(t.Context(), &o); err != nil {
				t.Fatalf("Run(%+v) failed: %s", o, err)
			}

			os.Stderr = origStderr
			if err := stderr.Sync(); err != nil {
				t.Fatalf("stderr.Sync failed: %s", err)
			}

			if diff := cmp.Diff(tc.wantStderr, readFile(t, stderr.Name())); diff != "" {
				t.Errorf("Run(%+v) stderr mismatch (-want +got):\n%s", o, diff)
			}
		})
	}
}

func TestRun_AffectedFiles_ExcludeDirectories(t *testing.T) {
	t.Parallel()

	root := makeGit(t)

	// Create an untracked directory.
	mkdirAll(t, filepath.Join(root, "untracked_dir"))
	writeFile(t, root, filepath.Join("untracked_dir", "file.txt"), "content")

	if runtime.GOOS != "windows" {
		// Create a symlink to the directory.
		err := os.Symlink("untracked_dir", filepath.Join(root, "dir_symlink"))
		if err != nil {
			t.Fatal(err)
		}
	}

	// Write shac.star to print affected files.
	writeFile(t, root, "shac.star", `
def cb(ctx):
  out = "\n"
  for path in ctx.scm.affected_files():
    out += path + "\n"
  print(out)
shac.register_check(cb)
`)

	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root}

	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}

	got := r.b.String()
	want := "[//shac.star:6] \n" +
		"a.txt\n" +
		"shac.star\n" +
		"untracked_dir/file.txt\n" +
		"z.txt\n\n"

	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_AllFiles_ExcludeDirectories(t *testing.T) {
	t.Parallel()

	root := makeGit(t)

	// Create a directory.
	mkdirAll(t, filepath.Join(root, "target_dir"))
	writeFile(t, root, filepath.Join("target_dir", "file.txt"), "content")

	if runtime.GOOS != "windows" {
		// Create a symlink to the directory.
		err := os.Symlink("target_dir", filepath.Join(root, "dir_symlink"))
		if err != nil {
			t.Fatal(err)
		}

		// Track the symlink.
		runGit(t, root, "add", "dir_symlink")
		runGit(t, root, "commit", "-m", "Add symlink")
	}

	// Write shac.star to print all files.
	writeFile(t, root, "shac.star", `
def cb(ctx):
  out = "\n"
  for path in ctx.scm.all_files():
    out += path + "\n"
  print(out)
shac.register_check(cb)
`)

	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root}

	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}

	got := r.b.String()
	want := "[//shac.star:6] \n" +
		"a.txt\n" +
		"shac.star\n" +
		"target_dir/file.txt\n" +
		"z.txt\n\n"

	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_SpecificFiles_Fail(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	subdir := filepath.Join(root, "dir")
	mkdirAll(t, subdir)
	dirOutsideRoot := t.TempDir()
	writeFile(t, dirOutsideRoot, "outside-root.txt", "")

	data := []struct {
		name    string
		files   []string
		wantErr string
	}{
		{
			name:    "path outside root",
			files:   []string{filepath.Join(dirOutsideRoot, "outside-root.txt")},
			wantErr: fmt.Sprintf("cannot analyze file outside root: %s", filepath.Join(dirOutsideRoot, "outside-root.txt")),
		},

		{
			name:    "nonexistent file",
			files:   []string{filepath.Join(root, "nonexistent.txt")},
			wantErr: fmt.Sprintf("no such file: %s", filepath.Join(root, "nonexistent.txt")),
		},
	}

	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			r := reportPrint{t: t}
			o := Options{Report: &r, Dir: root, EntryPoint: "shac.star", Files: data[i].files}
			err := Run(t.Context(), &o)
			if err == nil {
				t.Fatalf("Expected error: %q", data[i].wantErr)
			} else if err.Error() != data[i].wantErr {
				t.Fatalf("Expected error %q, got %q", data[i].wantErr, err)
			}
		})
	}
}

func TestRun_Filtering(t *testing.T) {
	t.Parallel()

	root := resolvedTempDir(t)

	writeFile(t, root, "shac.star",
		"def non_formatter(ctx):",
		"    print(\"non-formatter running\")",
		"def formatter(ctx):",
		"    print(\"formatter running\")",
		"shac.register_check(shac.check(formatter, formatter = True))",
		"shac.register_check(shac.check(non_formatter))")

	data := []struct {
		name   string
		filter CheckFilter
		want   string
	}{
		{
			name: "all checks",
			want: "[//shac.star:2] non-formatter running\n" +
				"[//shac.star:4] formatter running\n",
		},
		{
			name: "allowlist",
			filter: CheckFilter{
				AllowList: []string{"formatter"},
			},
			want: "[//shac.star:4] formatter running\n",
		},
		{
			name: "denylist",
			filter: CheckFilter{
				DenyList: []string{"formatter"},
			},
			want: "[//shac.star:2] non-formatter running\n",
		},

		{
			name: "only formatters",
			filter: CheckFilter{
				FormatterFiltering: OnlyFormatters,
			},
			want: "[//shac.star:4] formatter running\n",
		},
		{
			name: "only non-formatters",
			filter: CheckFilter{
				FormatterFiltering: OnlyNonFormatters,
			},
			want: "[//shac.star:2] non-formatter running\n",
		},
		{
			name: "only specified checks (non-formatter)",
			filter: CheckFilter{
				AllowList: []string{"non_formatter"},
			},
			want: "[//shac.star:2] non-formatter running\n",
		},
		{
			name: "only specified checks (formatter)",
			filter: CheckFilter{
				AllowList: []string{"formatter"},
			},
			want: "[//shac.star:4] formatter running\n",
		},
		{
			name: "allowlist glob",
			filter: CheckFilter{
				AllowList: []string{"non_*"},
			},
			want: "[//shac.star:2] non-formatter running\n",
		},
		{
			name: "denylist glob",
			filter: CheckFilter{
				DenyList: []string{"non_*"},
			},
			want: "[//shac.star:4] formatter running\n",
		},
		{
			name: "allowlist glob with denylist override",
			filter: CheckFilter{
				AllowList: []string{"*formatter"},
				DenyList:  []string{"non_*"},
			},
			want: "[//shac.star:4] formatter running\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			r := reportPrint{t: t}
			o := Options{Report: &r, Dir: root, Filter: data[i].filter}
			if err := Run(t.Context(), &o); err != nil {
				t.Helper()
				t.Fatal(err)
			}
			got := sortLines(r.b.String())
			want := sortLines(data[i].want)
			if diff := cmp.Diff(want, got); diff != "" {
				t.Helper()
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestMatchPattern(t *testing.T) {
	t.Parallel()

	data := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"foo", "foo", true},
		{"foo", "bar", false},
		{"foo", "foobar", false},
		{"*", "", true},
		{"*", "foo", true},
		{"foo*", "foo", true},
		{"foo*", "foobar", true},
		{"foo*", "barfoo", false},
		{"*foo", "foo", true},
		{"*foo", "barfoo", true},
		{"*foo", "foobar", false},
		{"*foo*", "foo", true},
		{"*foo*", "barfoobaz", true},
		{"*foo*", "barbaz", false},
		{"foo*foo", "foo", false},
		{"foo*foo", "foofoo", true},
		{"foo*foo", "foobarfoo", true},
		{"a*b*c", "abc", true},
		{"a*b*c", "abbc", true},
		{"a*b*c", "axbyc", true},
		{"a*b*c", "axbycz", false},
		{"a*ba*a", "aba", false},
		{"a*ba*a", "abaa", true},
		{"a**b", "ab", true},
		{"a**b", "axb", true},
		// Regexp metacharacters are literal.
		{"a.b*", "a.bc", true},
		{"a.b*", "axbc", false},
		{"(a|b)*", "(a|b)c", true},
		{"(a|b)*", "ac", false},
		// '*' crosses '/', unlike path.Match.
		{"*bazel*", "scripts/shac/bazel_test.star:test_x", true},
	}
	for _, d := range data {
		if got := matchPattern(d.pattern, d.name); got != d.want {
			t.Errorf("matchPattern(%q, %q) = %v, want %v", d.pattern, d.name, got, d.want)
		}
	}
}

func TestRun_Filtering_MultipleFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	// Create a root shac.star that defines "check1".
	writeFile(t, root, "shac.star",
		"def cb1(ctx):",
		"    print(\"check1 running\")",
		"shac.register_check(shac.check(cb1, name=\"check1\"))")

	// Create a nested directory with a shac.star that defines "check2".
	mkdirAll(t, filepath.Join(root, "nested"))
	writeFile(t, root, filepath.Join("nested", "shac.star"),
		"def cb2(ctx):",
		"    print(\"check2 running\")",
		"shac.register_check(shac.check(cb2, name=\"check2\"))")

	// Create another nested directory with a shac.star that defines no checks
	// but prints something when evaluating.
	mkdirAll(t, filepath.Join(root, "nested2"))
	writeFile(t, root, filepath.Join("nested2", "shac.star"),
		"print(\"nested2 evaluating\")")

	data := []struct {
		name    string
		filter  CheckFilter
		want    string
		wantErr string
	}{
		{
			name: "all checks",
			want: "[//nested/shac.star:2] check2 running\n" +
				"[//nested2/shac.star:1] nested2 evaluating\n" +
				"[//shac.star:2] check1 running\n",
		},
		{
			name: "allowlist check1",
			filter: CheckFilter{
				AllowList: []string{"check1"},
			},
			want: "[//nested2/shac.star:1] nested2 evaluating\n" +
				"[//shac.star:2] check1 running\n",
		},
		{
			name: "allowlist check2",
			filter: CheckFilter{
				AllowList: []string{"check2"},
			},
			want: "[//nested/shac.star:2] check2 running\n" +
				"[//nested2/shac.star:1] nested2 evaluating\n",
		},
		{
			name: "allowlist non-existent",
			filter: CheckFilter{
				AllowList: []string{"check3"},
			},
			wantErr: "check does not exist: check3",
		},
		{
			name: "allowlist check1 and check2",
			filter: CheckFilter{
				AllowList: []string{"check1", "check2"},
			},
			want: "[//nested/shac.star:2] check2 running\n" +
				"[//nested2/shac.star:1] nested2 evaluating\n" +
				"[//shac.star:2] check1 running\n",
		},
		{
			name: "denylist check1",
			filter: CheckFilter{
				DenyList: []string{"check1"},
			},
			want: "[//nested/shac.star:2] check2 running\n" +
				"[//nested2/shac.star:1] nested2 evaluating\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			r := reportPrint{t: t}
			o := Options{Report: &r, Dir: root, Filter: data[i].filter, Recurse: true}
			err := Run(t.Context(), &o)
			if data[i].wantErr != "" {
				if err == nil {
					t.Fatalf("expected error %q, got nil", data[i].wantErr)
				}
				if err.Error() != data[i].wantErr {
					t.Fatalf("mismatch error (-want +got):\n-%s\n+%s", data[i].wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := sortLines(r.b.String())
			want := sortLines(data[i].want)
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRun_Ignore(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "shac.textproto", prototext.Format(&Document{
		Ignore: []string{
			"/dir/",
			"file_in_root.txt",
			"!file_in_root.txt", // Should take precedence.
			"*.ignored",
			"*.star",
		},
	}))

	writeFile(t, root, "file_in_root.txt", "foo")
	writeFile(t, root, "other_file_in_root.txt", "foo")
	writeFile(t, root, "dir/ignored_file.txt", "bar")
	writeFile(t, root, "nested/dir/unignored_file.txt", "baz")
	writeFile(t, root, "other/nested/file.txt", "quux")
	writeFile(t, root, "abc.ignored", "abc")
	writeFile(t, root, "x/def.ignored", "def")

	copySCM(t, root)

	data := []struct {
		name string
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			"[//ctx-scm-affected_files.star:19] \n" +
				"file_in_root.txt: \n" +
				"nested/dir/unignored_file.txt: \n" +
				"other/nested/file.txt: \n" +
				"other_file_in_root.txt: \n" +
				"shac.textproto: \n" +
				"\n",
		},
		{
			"ctx-scm-affected_files-affected_lines.star",
			"[//ctx-scm-affected_files-affected_lines.star:33] file_in_root.txt\n" +
				"1: foo\n",
		},
		{
			"ctx-scm-all_files.star",
			"[//ctx-scm-all_files.star:19] \n" +
				"file_in_root.txt: \n" +
				"nested/dir/unignored_file.txt: \n" +
				"other/nested/file.txt: \n" +
				"other_file_in_root.txt: \n" +
				"shac.textproto: \n" +
				"\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, false, false, data[i].want)
		})
	}

	t.Run("empty ignore field", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "shac.textproto", prototext.Format(&Document{
			Ignore: []string{
				"*.foo",
				"",
			},
		}))

		r := reportPrint{t: t}
		o := Options{Report: &r, Dir: root, AllFiles: false, EntryPoint: "shac.star"}
		err := Run(t.Context(), &o)
		if err == nil {
			t.Fatal("Expected empty ignore field to be rejected")
		} else if !errors.Is(err, errEmptyIgnore) {
			t.Fatalf("Expected error %q, got %q", errEmptyIgnore, err)
		}
	})
}

func TestRun_Vars(t *testing.T) {
	t.Parallel()

	data := []struct {
		name       string
		configVars map[string]string
		flagVars   map[string]string
		want       string
	}{
		{
			name:       "default",
			configVars: map[string]string{"foo": "default_foo"},
			want:       "default_foo",
		},
		{
			name:       "overridden",
			configVars: map[string]string{"foo": "default_foo"},
			flagVars:   map[string]string{"foo": "overridden_foo"},
			want:       "overridden_foo",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			main := "ctx-var-value.star"
			copyFile(t, root, filepath.Join("testdata", main))
			r := reportPrint{t: t}
			o := Options{
				Report:     &r,
				Dir:        root,
				Vars:       data[i].flagVars,
				EntryPoint: main,
			}

			config := &Document{}
			for name, def := range data[i].configVars {
				config.Vars = append(config.Vars, &Var{
					Name:        name,
					Description: "a variable",
					Default:     def,
				})
			}
			b, err := prototext.Marshal(config)
			if err != nil {
				t.Fatal(err)
			}
			writeFileBytes(t, root, "shac.textproto", b, 0o600)

			if err = Run(t.Context(), &o); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("[//ctx-var-value.star:16] %s\n", data[i].want)
			if diff := cmp.Diff(want, r.b.String()); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRun_PassthroughEnv(t *testing.T) {
	hash := fmt.Sprintf("%x", md5.Sum([]byte(t.Name())))

	varPrefix := "TEST_" + hash + "_"
	nonFileVarname := varPrefix + "VAR"
	readOnlyDirVarname := varPrefix + "RO_DIR"
	writeableDirVarname := varPrefix + "WRITEABLE_DIR"
	env := map[string]string{
		nonFileVarname:      "this is not a file",
		readOnlyDirVarname:  filepath.Join(t.TempDir(), "readonly"),
		writeableDirVarname: filepath.Join(t.TempDir(), "writeable"),
	}
	mkdirAll(t, env[readOnlyDirVarname])
	mkdirAll(t, env[writeableDirVarname])

	for k, v := range env {
		t.Setenv(k, v)
	}

	config := &Document{
		PassthroughEnv: []*PassthroughEnv{
			{
				Name: nonFileVarname,
			},
			{
				Name:   readOnlyDirVarname,
				IsPath: true,
			},
			{
				Name:      writeableDirVarname,
				IsPath:    true,
				Writeable: true,
			},
			// Additionally give access to HOME (or LocalAppData on Windows),
			// which contains the Go cache, so checks that run `go run` can use
			// cached artifacts.
			{
				Name:      "HOME",
				IsPath:    true,
				Writeable: true,
			},
			{
				Name:      "LocalAppData",
				IsPath:    true,
				Writeable: true,
			},
		},
		Vars: []*Var{{Name: "VAR_PREFIX"}},
	}
	root := t.TempDir()
	writeFile(t, root, "shac.textproto", prototext.Format(config))

	main := "ctx-os-exec-passthrough_env.star"
	copyFile(t, root, filepath.Join("testdata", main))
	copyFile(t, root, filepath.Join("testdata", "ctx-os-exec-passthrough_env.go"))

	r := reportPrint{t: t}
	o := Options{
		Report:     &r,
		Dir:        root,
		EntryPoint: main,
		Vars:       map[string]string{"VAR_PREFIX": varPrefix},
	}

	const linuxSandboxed = runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")

	wantLines := []string{
		"[//ctx-os-exec-passthrough_env.star:25] non-file env var: this is not a file",
		"read-only dir env var: " + env[readOnlyDirVarname],
		"writeable dir env var: " + env[writeableDirVarname],
		"able to write to writeable dir",
	}
	if linuxSandboxed {
		wantLines = append(wantLines, fmt.Sprintf(
			"error writing to read-only dir: open %s: read-only file system",
			filepath.Join(env[readOnlyDirVarname], "foo.txt")))
	} else if runtime.GOOS == "darwin" {
		wantLines = append(wantLines, fmt.Sprintf(
			"error writing to read-only dir: open %s: operation not permitted",
			filepath.Join(env[readOnlyDirVarname], "foo.txt")))
	} else {
		wantLines = append(wantLines, "able to write to read-only dir")
	}

	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(strings.Join(wantLines, "\n")+"\n", r.b.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_Exec_InvalidPATHElements(t *testing.T) {
	root := t.TempDir()

	writeFile(t, root, "file.txt", "")

	invalidPathElements := []string{
		filepath.Join(t.TempDir(), "does-not-exist"),
		"relative/path",
		"./dot/relative/path",
		filepath.Join(root, "file.txt"),
	}

	t.Setenv("PATH", strings.Join(
		append(invalidPathElements, os.Getenv("PATH")),
		string(os.PathListSeparator)))

	// No need for a complicated test case, just make sure that the subprocess
	// launching succeeds. If shac doesn't handle invalid PATH elements
	// correctly, launching any subprocess should fail, at least on platforms
	// where filesystem sandboxing is supported.
	cmd := "true"
	if runtime.GOOS == "windows" {
		cmd = "rundll32.exe"
	}
	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"    ctx.os.exec([\""+cmd+"\"]).wait()",
		"    print(\"success!\")",
		"shac.register_check(cb)")

	want := "[//shac.star:3] success!\n"
	testStarlarkPrint(t, root, "shac.star", false, false, want)
}

func TestIsSkippedPATHMount(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("nsjail PATH mount skipping only applies on Linux")
	}

	home := "/home/user"
	cases := []struct {
		name string
		path string
		home string
		want bool
	}{
		{name: "root", path: "/", home: home, want: true},
		{name: "root_slashes", path: "///", home: home, want: true},
		{name: "etc", path: "/etc", home: home, want: true},
		{name: "etc_trailing", path: "/etc/", home: home, want: true},
		{name: "usr_local", path: "/usr/local", home: home, want: true},
		{name: "usr_local_trailing", path: "/usr/local/", home: home, want: true},
		{name: "home", path: "/home/user", home: home, want: true},
		{name: "home_trailing", path: "/home/user/", home: home, want: true},
		{name: "home_env_trailing", path: "/home/user", home: "/home/user/", want: true},
		{name: "usr_bin", path: "/usr/bin", home: home, want: false},
		{name: "usr_local_bin", path: "/usr/local/bin", home: home, want: false},
		{name: "home_bin", path: "/home/user/bin", home: home, want: false},
		{name: "empty_home", path: "/home/user", home: "", want: false},
		{name: "relative_home", path: "/home/user", home: "home/user", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := isSkippedPATHMount(tc.path, tc.home)
			if got != tc.want {
				t.Fatalf("isSkippedPATHMount(%q, %q) = %v, want %v", tc.path, tc.home, got, tc.want)
			}
		})
	}
}

func TestRun_Exec_EnvPrefixes(t *testing.T) {
	t.Parallel()

	writeTool := func(t *testing.T, dir, name string, unixLines, winLines []string) {
		t.Helper()
		file := name
		content := "#!/bin/sh\n" + strings.Join(unixLines, "\n") + "\n"
		if runtime.GOOS == "windows" {
			file = name + ".bat"
			content = "@echo off\r\n" + strings.Join(winLines, "\r\n") + "\r\n"
		}
		execsupport.Mu.Lock()
		defer execsupport.Mu.Unlock()
		writeFileBytes(t, dir, file, []byte(content), 0o700)
	}

	t.Run("success", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		mkdirAll(t, filepath.Join(root, "sub"))
		toolDir1 := filepath.Join(root, "tools1")
		toolDir2 := filepath.Join(root, "tools2")

		writeTool(t, toolDir1, "mytool",
			[]string{`echo "from-dir1"`, `echo "FOO=$FOO"`, `echo "BAR=$BAR"`},
			[]string{`echo from-dir1`, `echo FOO=%FOO%`, `echo BAR=%BAR%`},
		)
		writeTool(t, toolDir2, "mytool",
			[]string{`echo "from-dir2"`},
			[]string{`echo from-dir2`},
		)
		writeTool(t, filepath.Join(root, "repo_tools"), "repotool",
			[]string{`echo "from-repo"`},
			[]string{`echo from-repo`},
		)
		writeTool(t, filepath.Join(root, "repo_tools"), "writetemp",
			[]string{`echo ok > "$1/out.txt"`},
			[]string{`echo ok > "%~1\out.txt"`},
		)

		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			fmt.Sprintf("    res = ctx.os.exec([\"mytool\"], env = {\"FOO\": \"base\"}, env_prefixes = {\"PATH\": [%q, %q, \"\"], \"FOO\": [\"p1\", \"p2\"], \"BAR\": [\"only1\", \"only2\"]}).wait()", toolDir1, toolDir2),
			"    print(res.stdout.strip())",
			"    res2 = ctx.os.exec([\"repotool\"], cwd = \"sub\", env_prefixes = {\"PATH\": [\"repo_tools\"]}).wait()",
			"    print(res2.stdout.strip())",
			"    td = ctx.io.tempdir()",
			"    ctx.os.exec([\"writetemp\", td], env_prefixes = {\"PATH\": [\"repo_tools\", td]}).wait()",
			"    ctx.os.exec([\"repo_tools/repotool\" + (\".bat\" if ctx.platform.os == \"windows\" else \"\")], env_prefixes = None).wait()",
			"shac.register_check(cb)",
		)

		sep := string(os.PathListSeparator)
		lineEnd := "\n"
		if runtime.GOOS == "windows" {
			lineEnd = "\r\n"
		}
		want := "[//shac.star:3] from-dir1" + lineEnd +
			"FOO=p1" + sep + "p2" + sep + "base" + lineEnd +
			"BAR=only1" + sep + "only2\n" +
			"[//shac.star:5] from-repo\n"
		testStarlarkPrint(t, root, "shac.star", false, false, want)
	})

	t.Run("unmounted host PATH not exposed on linux", func(t *testing.T) {
		if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
			t.Skip("filesystem read sandboxing is only supported on linux-{arm64,amd64}")
		}
		t.Parallel()
		root := t.TempDir()
		outsideDir := t.TempDir()
		probe := filepath.Join(outsideDir, "probe.txt")
		if err := os.WriteFile(probe, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		writeTool(t, filepath.Join(root, "repo_tools"), "checkprobe",
			[]string{`if [ -e "$1" ]; then echo EXPOSED >&2; exit 1; fi`, `echo HIDDEN`},
			nil,
		)
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			fmt.Sprintf("    res = ctx.os.exec([\"checkprobe\", %q], env_prefixes = {\"PATH\": [\"repo_tools\", %q]}).wait()", probe, outsideDir),
			"    print(res.stdout.strip())",
			"shac.register_check(cb)",
		)
		testStarlarkPrint(t, root, "shac.star", false, false, "[//shac.star:3] HIDDEN\n")
	})

	errCases := []struct {
		name    string
		expr    string
		wantErr string
	}{
		{
			name:    "bad type",
			expr:    `env_prefixes = ["not", "dict"]`,
			wantErr: `ctx.os.exec: for parameter "env_prefixes": got list, want dict`,
		},
		{
			name:    "bad key",
			expr:    `env_prefixes = {1: ["a"]}`,
			wantErr: `ctx.os.exec: "env_prefixes" key is not a string: 1`,
		},
		{
			name:    "bad value not sequence",
			expr:    `env_prefixes = {"FOO": "bar"}`,
			wantErr: `ctx.os.exec: "env_prefixes" value is not a sequence of strings: "bar"`,
		},
		{
			name:    "bad value element",
			expr:    `env_prefixes = {"FOO": ["a", 1]}`,
			wantErr: `ctx.os.exec: "env_prefixes" value is not a sequence of strings: ["a", 1]`,
		},
		{
			name:    "escaping relative PATH",
			expr:    `env_prefixes = {"PATH": ["../escape"]}`,
			wantErr: `ctx.os.exec: invalid "env_prefixes" PATH element "../escape": cannot escape root`,
		},
		{
			name:    "PATH element contains separator",
			expr:    fmt.Sprintf(`env_prefixes = {"PATH": [%q]}`, "repo_tools"+string(os.PathListSeparator)+"/etc"),
			wantErr: fmt.Sprintf(`ctx.os.exec: invalid "env_prefixes" PATH element %q: must not contain %q`, "repo_tools"+string(os.PathListSeparator)+"/etc", string(os.PathListSeparator)),
		},
		{
			name:    "override PATH in env",
			expr:    `env = {"PATH": "/foo"}`,
			wantErr: `ctx.os.exec: $PATH cannot be overridden in "env", use "env_prefixes" instead`,
		},
	}
	errCmd := "true"
	if runtime.GOOS == "windows" {
		errCmd = "rundll32.exe"
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "shac.star",
				"def cb(ctx):",
				"    ctx.os.exec([\""+errCmd+"\"], "+tc.expr+").wait()",
				"shac.register_check(cb)",
			)
			r := reportPrint{t: t}
			err := Run(t.Context(), &Options{Report: &r, Dir: root, EntryPoint: "shac.star"})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got error %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestLookPath(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	pathDir := filepath.Join(base, "bin")
	subDir := filepath.Join(pathDir, "sub")
	mkdirAll(t, subDir)

	ext := ""
	content := []byte("#!/bin/sh\nexit 0\n")
	if runtime.GOOS == "windows" {
		ext = ".bat"
		content = []byte("@echo off\r\n")
	}
	func() {
		execsupport.Mu.Lock()
		defer execsupport.Mu.Unlock()
		writeFileBytes(t, pathDir, "mytool"+ext, content, 0o700)
		writeFileBytes(t, subDir, "nested"+ext, content, 0o700)
		writeFileBytes(t, base, "parent"+ext, content, 0o700)
	}()

	got, err := lookPath("mytool", pathDir)
	if err != nil {
		t.Fatalf("lookPath(\"mytool\") unexpected error: %v", err)
	}
	if want := filepath.Join(pathDir, "mytool"+ext); got != want {
		t.Errorf("lookPath(\"mytool\") = %q, want %q", got, want)
	}

	reject := []string{"", "sub/nested", "../parent"}
	if runtime.GOOS == "windows" {
		reject = append(reject, `sub\nested`, `..\parent`, `C:mytool`)
	}
	for _, name := range reject {
		if resolved, errLook := lookPath(name, pathDir); errLook == nil {
			t.Errorf("lookPath(%q) = %q, want error", name, resolved)
		}
	}
}

func TestRun_Exec_SkippedPATHMounts(t *testing.T) {
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Skip("sandboxing is only supported on linux-{arm64,amd64}")
	}

	fakeHome := t.TempDir()
	homeSecret := filepath.Join(fakeHome, "secret.txt")
	if err := os.WriteFile(homeSecret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	homeBin := filepath.Join(fakeHome, "bin")
	if err := os.Mkdir(homeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	homeBinMarker := filepath.Join(homeBin, "tool_marker")
	if err := os.WriteFile(homeBinMarker, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	unmountedDir := t.TempDir()
	unmountedProbe := filepath.Join(unmountedDir, "probe")
	if err := os.WriteFile(unmountedProbe, []byte("probe"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", fakeHome)
	t.Setenv("PATH", strings.Join([]string{
		"/",
		"/etc",
		"/usr/local",
		fakeHome,
		homeBin,
		os.Getenv("PATH"),
	}, string(os.PathListSeparator)))

	root := t.TempDir()
	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"    res = ctx.os.exec(['bash', '-c', "+
			"'if [ -e \"$1\" ]; then echo ROOT_EXPOSED >&2; exit 1; fi; "+
			"if [ -e \"$2\" ]; then echo HOME_EXPOSED >&2; exit 1; fi; "+
			"if [ -e /etc/passwd ]; then echo ETC_EXPOSED >&2; exit 1; fi; "+
			"if [ ! -e \"$3\" ]; then echo HOME_BIN_MISSING >&2; exit 1; fi; "+
			"echo OK', 'bash', "+
			fmt.Sprintf("%q, %q, %q", unmountedProbe, homeSecret, homeBinMarker)+
			"]).wait()",
		"    print(res.stdout.strip())",
		"shac.register_check(cb)",
	)

	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root, EntryPoint: "shac.star"}
	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff("[//shac.star:3] OK\n", r.b.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_SCM_Raw(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "a.txt", "First file")
	writeFile(t, root, "nested.star", "root nested")
	writeFile(t, root, "subdir/nested.star", "subdir nested")
	writeFile(t, root, "bar/subdir/nested.star", "bar subdir nested")
	copySCM(t, root)
	t.Run("affected", func(t *testing.T) {
		t.Parallel()
		want := "[//ctx-scm-affected_files.star:19] \n" +
			"a.txt: \n" +
			"bar/subdir/nested.star: \n" +
			scmStarlarkFiles("") +
			"nested.star: \n" +
			"subdir/nested.star: \n" +
			"\n"
		testStarlarkPrint(t, root, "ctx-scm-affected_files.star", false, false, want)
	})
	t.Run("affected-affected_lines", func(t *testing.T) {
		t.Parallel()
		want := "[//ctx-scm-affected_files-affected_lines.star:33] a.txt\n" +
			"1: First file\n"
		testStarlarkPrint(t, root, "ctx-scm-affected_files-affected_lines.star", false, false, want)
	})
	t.Run("all", func(t *testing.T) {
		t.Parallel()
		want := "[//ctx-scm-all_files.star:19] \n" +
			"a.txt: \n" +
			"bar/subdir/nested.star: \n" +
			scmStarlarkFiles("") +
			"nested.star: \n" +
			"subdir/nested.star: \n" +
			"\n"
		testStarlarkPrint(t, root, "ctx-scm-all_files.star", false, false, want)
	})
	t.Run("all-glob", func(t *testing.T) {
		t.Parallel()
		want := "[//ctx-scm-all_files-glob.star:42] \n" +
			"glob=*all_files.star: ctx-scm-all_files.star\n" +
			"glob=[*all_files.star, non-existent.star]: ctx-scm-all_files.star\n" +
			"glob=nested.star: bar/subdir/nested.star\n" +
			"glob=nested.star: nested.star\n" +
			"glob=nested.star: subdir/nested.star\n" +
			"glob=subdir/nested.star: subdir/nested.star\n" +
			"glob=**/subdir/nested.star: bar/subdir/nested.star\n" +
			"glob=**/subdir/nested.star: subdir/nested.star\n\n"
		testStarlarkPrint(t, root, "ctx-scm-all_files-glob.star", false, false, want)
	})
	t.Run("affected-glob", func(t *testing.T) {
		t.Parallel()
		want := "[//ctx-scm-affected_files-glob.star:42] \n" +
			"glob=*affected_files.star: ctx-scm-affected_files.star\n" +
			"glob=[*affected_files.star, non-existent.star]: ctx-scm-affected_files.star\n" +
			"glob=nested.star: bar/subdir/nested.star\n" +
			"glob=nested.star: nested.star\n" +
			"glob=nested.star: subdir/nested.star\n" +
			"glob=subdir/nested.star: subdir/nested.star\n" +
			"glob=**/subdir/nested.star: bar/subdir/nested.star\n" +
			"glob=**/subdir/nested.star: subdir/nested.star\n\n"
		testStarlarkPrint(t, root, "ctx-scm-affected_files-glob.star", false, false, want)
	})
	t.Run("all-negative-glob", func(t *testing.T) {
		t.Parallel()
		want := "[//ctx-scm-all_files-all_negative_glob.star:21] \n" +
			"negative_glob: a.txt\n\n"
		testStarlarkPrint(t, root, "ctx-scm-all_files-all_negative_glob.star", false, false, want)
	})
}

func scmStarlarkFiles(action string) string {
	return "ctx-scm-affected_files-affected_lines.star: " + action + "\n" +
		"ctx-scm-affected_files-glob.star: " + action + "\n" +
		"ctx-scm-affected_files-include_deleted.star: " + action + "\n" +
		"ctx-scm-affected_files.star: " + action + "\n" +
		"ctx-scm-all_files-all_negative_glob.star: " + action + "\n" +
		"ctx-scm-all_files-glob.star: " + action + "\n" +
		"ctx-scm-all_files-include_deleted.star: " + action + "\n" +
		"ctx-scm-all_files.star: " + action + "\n"
}

func TestRun_SCM_Git_NoUpstream_Pristine(t *testing.T) {
	// No upstream branch set, pristine checkout.
	t.Parallel()
	root := makeGit(t)
	copySCM(t, root)
	runGit(t, root, "add", "ctx-scm-*.star")
	runGit(t, root, "commit", "-m", "Third commit")

	data := []struct {
		name string
		all  bool
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			false,
			"[//ctx-scm-affected_files.star:19] \n" +
				scmStarlarkFiles("A") +
				"\n",
		},
		{
			"ctx-scm-affected_files.star",
			true,
			"[//ctx-scm-affected_files.star:19] \n" +
				"a.txt: \n" +
				scmStarlarkFiles("A") +
				"z.txt: \n" +
				"\n",
		},
		{
			"ctx-scm-all_files.star",
			false,
			"[//ctx-scm-all_files.star:19] \n" +
				"a.txt: \n" +
				scmStarlarkFiles("A") +
				"z.txt: \n" +
				"\n",
		},
	}
	for i := range data {
		name := data[i].name
		if data[i].all {
			name += "/all"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, data[i].all, false, data[i].want)
		})
	}
}

func TestRun_SCM_Git_AffectedLines_ChangedOnly(t *testing.T) {
	t.Parallel()
	// Whole-file affected lines include a trailing empty line when the file
	// ends with a newline.
	const check = `
def cb(ctx):
    for path, meta in ctx.scm.affected_files(glob = "*.txt").items():
        lines = [n for n, _ in meta.affected_lines()]
        changed_only = [n for n, _ in meta.affected_lines(changed_only = True)]
        print("%s %r: %s %s" % (path, meta.action, lines, changed_only))

shac.register_check(cb)
`
	initRepo := func(t *testing.T) string {
		t.Helper()
		root := makeGit(t)
		writeFile(t, root, "changed_only.star", check)
		runGit(t, root, "add", "changed_only.star")
		runGit(t, root, "commit", "-m", "Third commit")
		// Untracked files are entirely new.
		writeFile(t, root, "0.txt", "Untracked file\n")
		return root
	}

	data := []struct {
		name  string
		all   bool
		files []string
		want  string
	}{
		{
			name: "default",
			want: `[//changed_only.star:6] 0.txt "A": [1, 2] [1, 2]
[//changed_only.star:6] a.txt "M": [2] [2]
`,
		},
		{
			// Only changed_only ignores unchanged lines with --all.
			name: "all",
			all:  true,
			want: `[//changed_only.star:6] 0.txt "A": [1, 2] [1, 2]
[//changed_only.star:6] a.txt "M": [1, 2, 3, 4] [2]
[//changed_only.star:6] z.txt "": [1] []
`,
		},
		{
			// Unmodified files passed explicitly have no changed_only lines.
			name:  "explicit_unmodified_file",
			files: []string{"z.txt"},
			want: `[//changed_only.star:6] z.txt "": [1] []
`,
		},
	}
	for _, tc := range data {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := initRepo(t)
			writeFile(t, root, "a.txt", "First file\nIt changed\na lot of lines.\n")
			var files []string
			for _, f := range tc.files {
				files = append(files, filepath.Join(root, f))
			}
			testStarlarkPrint(t, root, "changed_only.star", tc.all, false, tc.want, files...)
		})
	}

	// Only lines that changed in a renamed file are affected.
	t.Run("renamed_file", func(t *testing.T) {
		t.Parallel()
		root := initRepo(t)
		runGit(t, root, "mv", "a.txt", "b.txt")
		writeFile(t, root, "b.txt", "First file\nIt changed\na lot of lines.\n")
		want := `[//changed_only.star:6] 0.txt "A": [1, 2] [1, 2]
[//changed_only.star:6] b.txt "R": [1, 2, 3, 4] [2]
[//changed_only.star:6] z.txt "": [1] []
`
		testStarlarkPrint(t, root, "changed_only.star", true, false, want)
	})

	// Renaming a file and writing a new file at the old path should still only
	// report the renamed file's own changes.
	t.Run("renamed_file_with_replacement_at_source", func(t *testing.T) {
		t.Parallel()
		root := initRepo(t)
		runGit(t, root, "mv", "a.txt", "b.txt")
		writeFile(t, root, "b.txt", "First file\nIt changed\na lot of lines.\n")
		writeFile(t, root, "a.txt", "Replacement\n")
		runGit(t, root, "add", "a.txt", "b.txt")
		want := `[//changed_only.star:6] 0.txt "A": [1, 2] [1, 2]
[//changed_only.star:6] a.txt "M": [1] [1]
[//changed_only.star:6] b.txt "C": [2] [2]
`
		testStarlarkPrint(t, root, "changed_only.star", false, false, want)
	})

	t.Run("unchanged_renamed_file", func(t *testing.T) {
		t.Parallel()
		root := initRepo(t)
		runGit(t, root, "mv", "a.txt", "b.txt")
		want := `[//changed_only.star:6] 0.txt "A": [1, 2] [1, 2]
[//changed_only.star:6] b.txt "R": [] []
`
		testStarlarkPrint(t, root, "changed_only.star", false, false, want)
	})
}

func TestRun_SCM_Git_NoUpstream_Staged(t *testing.T) {
	// No upstream branch set, staged changes.
	t.Parallel()
	root := makeGit(t)
	copySCM(t, root)
	runGit(t, root, "add", "ctx-scm-*.star")

	data := []struct {
		name string
		all  bool
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			false,
			"[//ctx-scm-affected_files.star:19] \n" +
				scmStarlarkFiles("A") +
				"\n",
		},
		{
			"ctx-scm-affected_files-affected_lines.star",
			false,
			// This file just happens to be the first one alphabetically.
			"[//ctx-scm-affected_files-affected_lines.star:33] ctx-scm-affected_files-affected_lines.star\n" +
				"1: # Copyright 2023 The Shac Authors\n",
		},
		{
			"ctx-scm-affected_files-affected_lines.star",
			true,
			"[//ctx-scm-affected_files-affected_lines.star:33] a.txt\n" +
				"1: First file\n",
		},
		{
			"ctx-scm-all_files.star",
			false,
			"[//ctx-scm-all_files.star:19] \n" +
				"a.txt: \n" +
				scmStarlarkFiles("A") +
				"z.txt: \n" +
				"\n",
		},
	}
	for i := range data {
		name := data[i].name
		if data[i].all {
			name += "/all"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, data[i].all, false, data[i].want)
		})
	}
}

func TestRun_SCM_Git_Upstream_Staged(t *testing.T) {
	// Upstream set, staged changes.
	t.Parallel()
	root := makeGit(t)
	runGit(t, root, "checkout", "-b", "up", "HEAD~1")
	runGit(t, root, "checkout", "master")
	runGit(t, root, "branch", "--set-upstream-to", "up")
	copySCM(t, root)
	runGit(t, root, "add", "ctx-scm-*.star")

	data := []struct {
		name string
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			"[//ctx-scm-affected_files.star:19] \n" +
				"a.txt: R\n" +
				scmStarlarkFiles("A") +
				"z.txt: A\n" +
				"\n",
		},
		{
			"ctx-scm-all_files.star",
			"[//ctx-scm-all_files.star:19] \n" +
				"a.txt: R\n" +
				scmStarlarkFiles("A") +
				"z.txt: A\n" +
				"\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, false, false, data[i].want)
		})
	}
}

func TestRun_SCM_Git_Untracked(t *testing.T) {
	t.Parallel()

	data := []struct {
		name string
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			"[//shac.star:19] \n" +
				".gitignore: A\n" +
				"shac.star: A\n" +
				"staged.txt: A\n" +
				"untracked.txt: A\n" +
				"\n",
		},
		{
			"ctx-scm-all_files.star",
			"[//shac.star:19] \n" +
				".gitignore: A\n" +
				"a.txt: \n" +
				"shac.star: A\n" +
				"staged.txt: A\n" +
				"untracked.txt: A\n" +
				"z.txt: \n" +
				"\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()

			// Use a separate root for each test case because we write a
			// different `shac.star` file to the root for each test case, so
			// they wouldn't be safe to run in parallel otherwise.
			root := makeGit(t)

			// git-ignored files should not be included.
			writeFile(t, root, "ignored.txt", "This file should be ignored")
			writeFile(t, root, ".gitignore", "ignored.txt\n")

			// Even if one file is staged, untracked files should still be considered.
			writeFile(t, root, "staged.txt", "This is a staged file")
			runGit(t, root, "add", "staged.txt")

			writeFile(t, root, "untracked.txt", "This is an untracked file")

			// Instead of running the testdata file directly, copy it to an
			// untracked `shac.star` file to ensure that untracked shac.star
			// files can be discovered and run.
			d, err := os.ReadFile(filepath.Join("testdata", "scm", data[i].name))
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "shac.star"), d, 0o600); err != nil {
				t.Fatal(err)
			}

			r := reportPrint{t: t}
			// Don't specify `main` so it defaults to shac.star.
			// Specify `recurse` so we use the scm to discover shac.star files.
			o := Options{Report: &r, Dir: root, Recurse: true}
			if err = Run(t.Context(), &o); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(data[i].want, r.b.String()); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRun_SCM_Git_IgnoreUntracked(t *testing.T) {
	t.Parallel()

	data := []struct {
		name     string
		script   string
		allFiles bool
		files    []string
		want     string
	}{
		{
			name:   "affected_files",
			script: "ctx-scm-affected_files.star",
			want: "[//shac.star:19] \n" +
				"a.txt: M\n" +
				"staged.txt: A\n" +
				"subdir/tracked.txt: M\n" +
				"\n",
		},
		{
			name:   "all_files",
			script: "ctx-scm-all_files.star",
			want: "[//shac.star:19] \n" +
				"a.txt: M\n" +
				"shac.star: \n" +
				"staged.txt: A\n" +
				"subdir/tracked.txt: M\n" +
				"z.txt: \n" +
				"\n",
		},
		{
			name:     "all_flag_affected_files",
			script:   "ctx-scm-affected_files.star",
			allFiles: true,
			want: "[//shac.star:19] \n" +
				"a.txt: M\n" +
				"shac.star: \n" +
				"staged.txt: A\n" +
				"subdir/tracked.txt: M\n" +
				"z.txt: \n" +
				"\n",
		},
		{
			name:   "directory_arg_excludes_untracked",
			script: "ctx-scm-affected_files.star",
			files:  []string{"subdir"},
			want: "[//shac.star:19] \n" +
				"subdir/tracked.txt: M\n" +
				"\n",
		},
		{
			name:   "file_arg_excludes_untracked_ancestor_shac_star",
			script: "ctx-scm-affected_files.star",
			files:  []string{filepath.Join("subdir", "tracked.txt")},
			want: "[//shac.star:19] \n" +
				"subdir/tracked.txt: M\n" +
				"\n",
		},
		{
			name:   "explicit_untracked_file_still_included",
			script: "ctx-scm-affected_files.star",
			files:  []string{"untracked.txt"},
			want: "[//shac.star:19] \n" +
				"untracked.txt: \n" +
				"\n",
		},
	}

	for _, tc := range data {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := makeGit(t)
			mkdirAll(t, filepath.Join(root, "subdir"))
			writeFile(t, root, filepath.Join("subdir", "tracked.txt"), "initial\n")
			d, err := os.ReadFile(filepath.Join("testdata", "scm", tc.script))
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(root, "shac.star"), d, 0o600); err != nil {
				t.Fatal(err)
			}
			runGit(t, root, "add", "shac.star", filepath.Join("subdir", "tracked.txt"))
			runGit(t, root, "commit", "-m", "Add shac.star and subdir/tracked.txt")

			// Modify tracked files, stage a new file, and leave untracked files
			// including untracked nested shac.star files inside both subdir/ and nested/.
			writeFile(t, root, "a.txt", "modified\n")
			writeFile(t, root, filepath.Join("subdir", "tracked.txt"), "modified\n")
			writeFile(t, root, "staged.txt", "staged\n")
			runGit(t, root, "add", "staged.txt")
			writeFile(t, root, "untracked.txt", "untracked\n")
			writeFile(t, root, filepath.Join("subdir", "untracked.txt"), "untracked\n")
			writeFile(t, root, filepath.Join("subdir", "shac.star"), "def cb(ctx): fail('untracked subdir/shac.star should not run')\nshac.register_check(cb)\n")
			mkdirAll(t, filepath.Join(root, "nested"))
			writeFile(t, root, filepath.Join("nested", "shac.star"), "def cb(ctx): fail('untracked nested/shac.star should not run')\nshac.register_check(cb)\n")

			var files []string
			for _, f := range tc.files {
				files = append(files, filepath.Join(root, f))
			}

			r := reportPrint{t: t}
			o := Options{
				Report:          &r,
				Dir:             root,
				AllFiles:        tc.allFiles,
				IgnoreUntracked: true,
				Files:           files,
				Recurse:         true,
			}
			if err = Run(t.Context(), &o); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, r.b.String()); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRun_SCM_Git_IgnoreUntracked_EmptyTrackedRepo(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "Test")
	runGit(t, root, "commit", "--allow-empty", "-m", "Empty root commit")
	writeFile(t, root, "untracked.txt", "untracked\n")
	writeFile(t, root, "shac.star", "def cb(ctx):\n    print(len(ctx.scm.all_files()))\nshac.register_check(cb)\n")

	// Recurse=true calls allFiles() via shacFileDirsFromAllFiles on an
	// empty git index; must return a clean error rather than panicking.
	r := reportPrint{t: t}
	o := Options{
		Report:          &r,
		Dir:             root,
		IgnoreUntracked: true,
		Recurse:         true,
	}
	if err := Run(t.Context(), &o); err == nil || !strings.Contains(err.Error(), "no shac.star files found") {
		t.Fatalf("Run() error = %v, want error containing %q", err, "no shac.star files found")
	}

	// Passing the untracked shac.star explicitly also exercises
	// base.allFiles() inside specifiedFilesOnly.allFiles() when empty.
	oExplicit := Options{
		Report:          &r,
		Dir:             root,
		Files:           []string{filepath.Join(root, "shac.star")},
		IgnoreUntracked: true,
		Recurse:         false,
	}
	if err := Run(t.Context(), &oExplicit); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff("[//shac.star:2] 1\n", r.b.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_SCM_Git_IgnoreUntracked_DotDirIgnoresUntrackedRootShacStar(t *testing.T) {
	t.Parallel()
	root := makeGit(t)
	writeFile(t, root, "shac.star", "def cb(ctx): fail('untracked root shac.star should not run')\nshac.register_check(cb)\n")

	r := reportPrint{t: t}
	o := Options{
		Report:          &r,
		Dir:             root,
		Files:           []string{root},
		IgnoreUntracked: true,
		Recurse:         true,
	}
	if err := Run(t.Context(), &o); err == nil || !strings.Contains(err.Error(), "no shac.star files found") {
		t.Fatalf("Run() error = %v, want error containing %q", err, "no shac.star files found")
	}
}

func TestRun_SCM_Git_IgnoreUntracked_NoRecurseIgnoresUntrackedRootShacStar(t *testing.T) {
	t.Parallel()
	root := makeGit(t)
	writeFile(t, root, "shac.star", "def cb(ctx): fail('untracked root shac.star should not run')\nshac.register_check(cb)\n")

	r := reportPrint{t: t}
	o := Options{
		Report:          &r,
		Dir:             root,
		IgnoreUntracked: true,
		Recurse:         false,
	}
	if err := Run(t.Context(), &o); err == nil || !strings.Contains(err.Error(), "no shac.star file in repository root") {
		t.Fatalf("Run() error = %v, want error containing %q", err, "no shac.star file in repository root")
	}
}

func TestRun_SCM_Git_IgnoreUntracked_LeadingColonDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("colons are not valid in Windows paths")
	}
	t.Parallel()
	root := makeGit(t)
	mkdirAll(t, filepath.Join(root, ":colon"))
	writeFile(t, root, "shac.star", "def root_cb(ctx): print('ROOT')\nshac.register_check(root_cb)\n")
	writeFile(t, root, filepath.Join(":colon", "shac.star"), "def colon_cb(ctx): print('COLON')\nshac.register_check(colon_cb)\n")
	writeFile(t, root, filepath.Join(":colon", "tracked.txt"), "initial\n")
	runGit(t, root, "--literal-pathspecs", "add", "shac.star", filepath.Join(":colon", "shac.star"), filepath.Join(":colon", "tracked.txt"))
	runGit(t, root, "commit", "-m", "Add leading-colon dir")
	writeFile(t, root, filepath.Join(":colon", "tracked.txt"), "modified\n")

	r := reportPrint{t: t}
	o := Options{
		Report:          &r,
		Dir:             root,
		Files:           []string{filepath.Join(root, ":colon", "tracked.txt")},
		IgnoreUntracked: true,
		Recurse:         true,
	}
	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	got := r.b.String()
	if !strings.Contains(got, "ROOT") || !strings.Contains(got, "COLON") {
		t.Fatalf("Run() output = %q, want output containing both %q and %q", got, "ROOT", "COLON")
	}
}

func TestRun_SCM_Git_Submodule(t *testing.T) {
	t.Parallel()
	root := makeGit(t)

	submoduleRoot := filepath.Join(root, "submodule")
	if err := os.Mkdir(submoduleRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	initGit(t, submoduleRoot)
	runGit(t, submoduleRoot, "commit", "--allow-empty", "-m", "Initial commit")
	runGit(t, root, "submodule", "add", submoduleRoot)

	copySCM(t, root)
	runGit(t, root, "add", "ctx-scm-*.star")

	data := []struct {
		name string
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			"[//ctx-scm-affected_files.star:19] \n" +
				".gitmodules: A\n" +
				scmStarlarkFiles("A") +
				"\n",
		},
		{
			"ctx-scm-all_files.star",
			"[//ctx-scm-all_files.star:19] \n" +
				".gitmodules: A\n" +
				"a.txt: \n" +
				scmStarlarkFiles("A") +
				"z.txt: \n" +
				"\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, false, false, data[i].want)
		})
	}
}

func TestRun_SCM_DeletedSubmodule(t *testing.T) {
	t.Parallel()
	root := makeGit(t)

	submoduleRoot := filepath.Join(root, "submodule")
	if err := os.Mkdir(submoduleRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	initGit(t, submoduleRoot)
	runGit(t, submoduleRoot, "commit", "--allow-empty", "-m", "Initial commit")
	runGit(t, root, "submodule", "add", submoduleRoot)
	runGit(t, root, "commit", "-m", "Add submodule")

	// Delete the submodule.
	runGit(t, root, "rm", "submodule")
	// Also remove the directory if git rm didn't (it usually does).
	_ = os.RemoveAll(filepath.Join(root, "submodule"))

	copySCM(t, root)
	runGit(t, root, "add", "ctx-scm-*.star")

	data := []struct {
		name string
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			"[//ctx-scm-affected_files.star:19] \n" +
				".gitmodules: M\n" +
				scmStarlarkFiles("A") +
				"\n",
		},
		{
			"ctx-scm-all_files.star",
			"[//ctx-scm-all_files.star:19] \n" +
				".gitmodules: M\n" +
				"a.txt: \n" +
				scmStarlarkFiles("A") +
				"z.txt: \n" +
				"\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, false, false, data[i].want)
		})
	}
}

func TestRun_SCM_DeletedFile(t *testing.T) {
	t.Parallel()

	root := makeGit(t)
	copySCM(t, root)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Initial commit")

	writeFile(t, root, "file-to-delete.txt", "This file will be deleted")
	runGit(t, root, "add", "file-to-delete.txt")
	runGit(t, root, "commit", "-m", "Add file-to-delete.txt")

	if err := os.Remove(filepath.Join(root, "file-to-delete.txt")); err != nil {
		t.Fatal(err)
	}

	data := []struct {
		name string
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			"[//ctx-scm-affected_files.star:19] \n\n",
		},
		{
			"ctx-scm-affected_files-include_deleted.star",
			"[//ctx-scm-affected_files-include_deleted.star:35] \n" +
				"With deleted:\n" +
				"file-to-delete.txt (D): ()\n" +
				"\n" +
				"Without deleted:\n" +
				"\n"},
		{
			"ctx-scm-all_files.star",
			"[//ctx-scm-all_files.star:19] \n" +
				"a.txt: \n" +
				scmStarlarkFiles("") +
				"z.txt: \n" +
				"\n",
		},
		{
			"ctx-scm-all_files-include_deleted.star",
			"[//ctx-scm-all_files-include_deleted.star:26] \n" +
				"With deleted:\n" +
				"a.txt: \n" +
				scmStarlarkFiles("") +
				"file-to-delete.txt: D\n" +
				"z.txt: \n" +
				"\n" +
				"Without deleted:\n" +
				"a.txt: \n" +
				scmStarlarkFiles("") +
				"z.txt: \n" +
				"\n"},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, false, false, data[i].want)
		})
	}
}

func TestRun_SCM_DeletedSymlink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink test on Windows")
	}

	root := makeGit(t)
	copySCM(t, root)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Initial commit")

	// Create a target file.
	writeFile(t, root, "target.txt", "Target file")
	runGit(t, root, "add", "target.txt")
	runGit(t, root, "commit", "-m", "Add target.txt")

	// Create a symlink pointing to the target.
	err := os.Symlink("target.txt", filepath.Join(root, "link.txt"))
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "link.txt")
	runGit(t, root, "commit", "-m", "Add link.txt")

	// Delete the symlink from disk.
	if err := os.Remove(filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}

	// Write a shac.star file that checks for affected files including deleted and symlinks.
	shacStar := `
def cb(ctx):
    for path, meta in ctx.scm.affected_files(include_deleted = True, include_symlinks = True).items():
        if path == "link.txt":
            print("%s: %s" % (path, meta.action))
shac.register_check(cb)
`
	writeFile(t, root, "shac.star", shacStar)

	want := "[//shac.star:5] link.txt: D\n"

	t.Run("deleted-symlink", func(t *testing.T) {
		testStarlarkPrint(t, root, "shac.star", false, false, want)
	})
}

func TestRun_SCM_Git_Binary_File(t *testing.T) {
	t.Parallel()
	root := makeGit(t)

	copySCM(t, root)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Initial commit")

	// Git considers a file to be binary if it contains a null byte.
	writeFileBytes(t, root, "a.bin", []byte{0, 1, 2, 3}, 0o600)
	runGit(t, root, "add", "a.bin")

	data := []struct {
		name string
		all  bool
		want string
	}{
		{
			"ctx-scm-affected_files.star",
			false,
			"[//ctx-scm-affected_files.star:19] \n" +
				"a.bin: A\n" +
				"\n",
		},
		{
			"ctx-scm-affected_files-affected_lines.star",
			false,
			// Only a binary file is touched, no lines should be considered
			// affected.
			"[//ctx-scm-affected_files-affected_lines.star:35] no affected lines\n",
		},
		{
			"ctx-scm-affected_files-affected_lines.star",
			true,
			"[//ctx-scm-affected_files-affected_lines.star:35] no affected lines\n",
		},
	}

	for i := range data {
		name := data[i].name
		if data[i].all {
			name += "/all"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, root, data[i].name, data[i].all, false, data[i].want)
		})
	}
}

func TestRun_SCM_Git_Broken(t *testing.T) {
	t.Parallel()
	root := makeGit(t)
	// Break the git checkout so getSCM() fails.
	dotGit := filepath.Join(root, ".git")
	err := os.RemoveAll(dotGit)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, ".git", "broken")
	// On macOS, the path is replaced with the symlink.
	if dotGit, err = filepath.EvalSymlinks(dotGit); err != nil {
		t.Fatal(err)
	}
	// Git reports paths separated with "/" even on Windows.
	dotGit = strings.ReplaceAll(dotGit, string(os.PathSeparator), "/")
	o := Options{Report: &reportNoPrint{t: t}, Dir: root, EntryPoint: "ctx-scm-affected_files.star"}
	if err = Run(t.Context(), &o); err == nil {
		t.Fatal("expected error")
	}
	want := "error running git --no-optional-locks rev-parse --show-toplevel: exit status 128\nfatal: invalid gitfile format: " + dotGit + "\n"
	if diff := cmp.Diff(want, err.Error()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_SCM_Git_Recursive(t *testing.T) {
	t.Parallel()
	// Tree content:
	//   shac.star
	//   a/
	//     shac.star
	//     a.txt  (not affected)
	//   b/
	//     shac.star
	//     b.txt
	root := resolvedTempDir(t)
	initGit(t, root)
	for _, p := range []string{"a", "b", "c"} {
		if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// a/a.txt is in the initial commit, thus is not affected in commit HEAD.
	writeFile(t, root, "a/a.txt", "content a")
	runGit(t, root, "add", "a/a.txt")
	runGit(t, root, "commit", "-m", "Initial commit")
	// The affected files:
	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"  name = \"root\"",
		"  for p, m in ctx.scm.affected_files().items():",
		"    if p.endswith(\".txt\"):",
		"      print(name + \": \" + p + \"=\" + m.affected_lines()[0][1])",
		"      ctx.emit.finding(level=\"notice\", message=name, filepath=p)",
		"    else:",
		"      print(name + \": \" + p)",
		"shac.register_check(cb)")
	writeFile(t, root, "a/shac.star",
		"def cb(ctx):",
		"  name = \"a\"",
		"  for p, m in ctx.scm.affected_files().items():",
		"    if p.endswith(\".txt\"):",
		"      print(name + \": \" + p + \"=\" + m.affected_lines()[0][1])",
		"      ctx.emit.finding(level=\"notice\", message=name, filepath=p)",
		"    else:",
		"      print(name + \": \" + p)",
		"shac.register_check(cb)")
	writeFile(t, root, "b/b.txt", "content b")
	writeFile(t, root, "b/shac.star",
		"def cb(ctx):",
		"  name = \"b\"",
		"  for p, m in ctx.scm.affected_files().items():",
		"    if p.endswith(\".txt\"):",
		"      print(name + \": \" + p + \"=\" + m.affected_lines()[0][1])",
		"      ctx.emit.finding(level=\"notice\", message=name, filepath=p)",
		"    else:",
		"      print(name + \": \" + p)",
		"shac.register_check(cb)")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Second commit")
	r := reportEmitPrint{t: t}
	o := Options{Report: &r, Dir: root, Recurse: true}
	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	// a/a.txt is skipped because it was in the first commit.
	// shac.star see all files.
	// a/shac.star only see files in a/.
	// b/shac.star only see files in b/.
	want := "\n" +
		"[//a/shac.star:8] a: shac.star\n" +
		"[//b/shac.star:5] b: b.txt=content b\n" +
		"[//b/shac.star:8] b: shac.star\n" +
		"[//shac.star:5] root: b/b.txt=content b\n" +
		"[//shac.star:8] root: a/shac.star\n" +
		"[//shac.star:8] root: b/shac.star\n" +
		"[//shac.star:8] root: shac.star"
	// With parallel execution, the output will not be deterministic. Sort it manually.
	a := strings.Split(r.b.String(), "\n")
	sort.Strings(a)
	got := strings.Join(a, "\n")
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	findings := []finding{
		{
			Check:   "cb",
			Level:   "notice",
			Message: "b",
			Root:    root,
			File:    "b/b.txt",
		},
		{
			Check:   "cb",
			Level:   "notice",
			Message: "root",
			Root:    root,
			File:    "b/b.txt",
		},
	}
	// With parallel execution, the output will not be deterministic. Sort it manually.
	sort.Slice(r.findings, func(i, j int) bool { return r.findings[i].Message < r.findings[j].Message })
	if diff := cmp.Diff(findings, r.findings); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_SCM_Git_Recursive_Symlink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Skipping symlink test on Windows")
	}
	// Tree content:
	//   shac.star
	//   a/
	//     shac.star -> ../shared/shac.star
	//   shared/
	//     shac.star
	root := resolvedTempDir(t)
	initGit(t, root)

	// Make an initial commit so HEAD~1 exists.
	writeFile(t, root, "README.txt", "initial")
	runGit(t, root, "add", "README.txt")
	runGit(t, root, "commit", "-m", "Initial commit")

	for _, p := range []string{"a", "shared"} {
		if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, root, "shared/shac.star",
		"def cb(ctx):",
		"  print(\"shared\")",
		"shac.register_check(cb)")

	// Create symlink a/shac.star -> ../shared/shac.star
	err := os.Symlink("../shared/shac.star", filepath.Join(root, "a", "shac.star"))
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"  print(\"root\")",
		"shac.register_check(cb)")

	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Second commit")

	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root, Recurse: true}
	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}

	want := "\n" +
		"[//a/shac.star:2] shared\n" +
		"[//shac.star:2] root\n" +
		"[//shared/shac.star:2] shared"

	// With parallel execution, the output will not be deterministic. Sort it manually.
	a := strings.Split(r.b.String(), "\n")
	sort.Strings(a)
	got := strings.Join(a, "\n")
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_SCM_Git_Recursive_Shared(t *testing.T) {
	t.Parallel()
	// Tree content:
	//   a/
	//     shac.star
	//     a.txt  (not affected)
	//     b.txt
	//   common/
	//     c.txt
	//     shared.star
	//     internal/
	//       internal.star
	//   d/
	//     shared2.star
	root := resolvedTempDir(t)
	initGit(t, root)
	for _, p := range [...]string{"a", "common", filepath.Join("common", "internal"), "d"} {
		if err := os.Mkdir(filepath.Join(root, p), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// a/a.txt is in the initial commit, thus is not affected in commit HEAD.
	writeFile(t, root, "a/a.txt", "content a")
	runGit(t, root, "add", "a/a.txt")
	runGit(t, root, "commit", "-m", "Initial commit")

	// The affected files:
	writeFile(t, root, "a/b.txt", "content b")
	writeFile(t, root, "a/shac.star",
		// Loads a file relative to the root.
		"load(\"//common/shared.star\", \"cb\")",
		"shac.register_check(cb)")
	writeFile(t, root, "common/shared.star",
		// Loads a file relative to the current directory.
		"load(\"internal/internal.star\", \"cbinner\")",
		"cb = cbinner")
	writeFile(t, root, "common/c.txt", "content c")
	writeFile(t, root, "common/internal/internal.star",
		// Loads a file relative to the current directory, going higher up.
		"load(\"../../d/shared2.star\", \"cb\")",
		"cbinner = cb")
	writeFile(t, root, "d/shared2.star",
		// This function sees the files affected from the perspective of the
		// importer, which is a/shac.star.
		"def cb(ctx):",
		"  for p, m in ctx.scm.affected_files().items():",
		"    if p.endswith(\".txt\"):",
		"      print(p + \"=\" + m.affected_lines()[0][1])",
		"      ctx.emit.finding(level=\"notice\", message=\"internal\", filepath=p)",
		"    else:",
		"      print(p)")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Second commit")
	r := reportEmitPrint{t: t}
	o := Options{Report: &r, Dir: root, Recurse: true}
	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	// a/a.txt is skipped because it was in the first commit.
	// a/shac.star only see files in a/.
	want := "\n" +
		"[//d/shared2.star:4] b.txt=content b\n" +
		"[//d/shared2.star:7] shac.star"
	// With parallel execution, the output will not be deterministic. Sort it manually.
	a := strings.Split(r.b.String(), "\n")
	sort.Strings(a)
	got := strings.Join(a, "\n")
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	findings := []finding{
		{
			Check:   "cb",
			Level:   "notice",
			Message: "internal",
			Root:    root,
			File:    "a/b.txt",
		},
	}
	// With parallel execution, the output will not be deterministic. Sort it manually.
	sort.Slice(r.findings, func(i, j int) bool { return r.findings[i].File < r.findings[j].File })
	if diff := cmp.Diff(findings, r.findings); diff != "" {
		t.Errorf("mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_CommitMessageFindings(t *testing.T) {
	t.Parallel()
	root := makeGit(t)
	// makeGit creates 2 commits. Let's set upstream to HEAD~1 to have 1 commit in range.
	runGit(t, root, "checkout", "-b", "up", "HEAD~1")
	runGit(t, root, "checkout", "master")
	runGit(t, root, "branch", "--set-upstream-to", "up")

	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"  commits = ctx.scm.commits()",
		"  if len(commits) != 1:",
		"    fail('expected 1 commit, got %d' % len(commits))",
		"  commit = commits[0]",
		"  ctx.emit.commit_message_finding(level='notice', message='found it', commit=commit, line=1)",
		"",
		"shac.register_check(cb)",
	)

	var r reportEmitNoPrint
	r.t = t
	o := Options{Report: &r, Dir: root, EntryPoint: "shac.star"}

	if err := Run(t.Context(), &o); err != nil {
		t.Fatal(err)
	}

	if len(r.commitMessageFindings) != 1 {
		t.Fatalf("expected 1 commit message finding, got %d", len(r.commitMessageFindings))
	}

	f := r.commitMessageFindings[0]
	if f.Check != "cb" {
		t.Errorf("expected check 'cb', got %q", f.Check)
	}
	if f.Level != "notice" {
		t.Errorf("expected level 'notice', got %q", f.Level)
	}
	if f.Message != "found it" {
		t.Errorf("expected message 'found it', got %q", f.Message)
	}
	// We don't know if it has trailing newline or not yet for sure,
	// let's check it containing "Second commit".
	if !strings.Contains(f.CommitMessage, "Second commit") {
		t.Errorf("expected commit message to contain 'Second commit', got %q", f.CommitMessage)
	}
	if f.Span.Start.Line != 1 {
		t.Errorf("expected span start line 1, got %d", f.Span.Start.Line)
	}

	// Test with 0 commits (upstream is at same HEAD)
	runGit(t, root, "checkout", "-b", "same", "master")
	runGit(t, root, "checkout", "master")
	runGit(t, root, "branch", "--set-upstream-to", "same")
	var r2 reportEmitNoPrint
	r2.t = t
	o2 := Options{Report: &r2, Dir: root, EntryPoint: "shac.star"}

	// Update shac.star to expect 0 commits
	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"  commits = ctx.scm.commits()",
		"  if len(commits) != 0:",
		"    fail('expected 0 commits, got %d' % len(commits))",
		"",
		"shac.register_check(cb)",
	)

	if err := Run(t.Context(), &o2); err != nil {
		t.Fatal(err)
	}

	if len(r2.commitMessageFindings) != 0 {
		t.Fatalf("expected 0 commit message findings, got %d", len(r2.commitMessageFindings))
	}
}

func TestRun_SCM_Git_RemoteBranches(t *testing.T) {
	t.Parallel()

	t.Run("at_or_behind_remote_branch", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)

		writeFile(t, root, "base.txt", "base content")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  commits = ctx.scm.commits()",
			"  if len(commits) != 0:",
			"    fail('expected 0 commits, got %d' % len(commits))",
			"  affected = [p for p in ctx.scm.affected_files()]",
			"  if len(affected) != 0:",
			"    fail('expected 0 affected files, got %s' % affected)",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "commit 1")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		// Detached HEAD at refs/remotes/origin/main.
		runGit(t, root, "checkout", "--detach", "HEAD")
		o := Options{Report: &reportNoPrint{t: t}, Dir: root, EntryPoint: "shac.star"}
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error when HEAD is at origin/main: %s", err)
		}

		// Advance refs/remotes/origin/main ahead of HEAD (e.g. JIRI_HEAD lagging
		// behind origin/main).
		writeFile(t, root, "ahead.txt", "ahead content")
		runGit(t, root, "add", "ahead.txt")
		runGit(t, root, "commit", "-m", "origin ahead commit")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		runGit(t, root, "checkout", "--detach", "HEAD~1")
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error when HEAD is behind origin/main: %s", err)
		}

		// Divergent release branch in refs/remotes/origin/releases/f1.
		writeFile(t, root, "release.txt", "release content")
		runGit(t, root, "add", "release.txt")
		runGit(t, root, "commit", "-m", "release commit")
		runGit(t, root, "update-ref", "refs/remotes/origin/releases/f1", "HEAD")
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error when HEAD is at a release branch: %s", err)
		}

		// Custom default branch pointed to by refs/remotes/origin/HEAD, checked
		// out as a local branch tracking refs/remotes/origin/trunk.
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")
		runGit(t, root, "checkout", "-b", "trunk")
		runGit(t, root, "update-ref", "refs/remotes/origin/trunk", "HEAD")
		runGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/trunk")
		runGit(t, root, "branch", "--set-upstream-to", "refs/remotes/origin/trunk")
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error when HEAD is on custom default branch: %s", err)
		}
	})

	t.Run("unsubmitted_commits_on_remote_branch", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")

		writeFile(t, root, "base.txt", "base content")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  commits = ctx.scm.commits()",
			"  if len(commits) != 2:",
			"    fail('expected 2 commits, got %d' % len(commits))",
			"  if not commits[0].message.startswith('local commit 2') or not commits[1].message.startswith('local commit 1'):",
			"    fail('unexpected commit messages: %s' % [c.message for c in commits])",
			"  affected = sorted([p for p in ctx.scm.affected_files()])",
			"  if affected != ['local1.txt', 'local2.txt']:",
			"    fail('expected [local1.txt, local2.txt], got %s' % affected)",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "fork point commit")

		// Advance refs/remotes/origin/main past the fork point.
		writeFile(t, root, "origin_only.txt", "origin only content")
		runGit(t, root, "add", "origin_only.txt")
		runGit(t, root, "commit", "-m", "origin commit")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		// Create a local branch from the fork point without @{u}.
		runGit(t, root, "checkout", "-b", "local-feature", "HEAD~1")
		writeFile(t, root, "local1.txt", "local 1 content")
		runGit(t, root, "add", "local1.txt")
		runGit(t, root, "commit", "-m", "local commit 1")

		writeFile(t, root, "local2.txt", "local 2 content")
		runGit(t, root, "add", "local2.txt")
		runGit(t, root, "commit", "-m", "local commit 2")

		o := Options{Report: &reportNoPrint{t: t}, Dir: root, EntryPoint: "shac.star"}
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error on diverged branch without @{u}: %s", err)
		}

		// Verify when @{u} is set to origin/main (which has advanced past the
		// fork point).
		runGit(t, root, "branch", "--set-upstream-to", "refs/remotes/origin/main")
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error on diverged branch with @{u}: %s", err)
		}

		// Verify when the feature branch has been pushed to a remote branch of
		// the same name (e.g. `git push -u origin local-feature` for a PR).
		runGit(t, root, "update-ref", "refs/remotes/origin/local-feature", "HEAD")
		runGit(t, root, "branch", "--set-upstream-to", "refs/remotes/origin/local-feature")
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error on pushed PR branch tracking origin/local-feature: %s", err)
		}

		// Verify detached HEAD at refs/remotes/origin/pull/42/merge and
		// refs/remotes/pull/42/merge (e.g. GitHub Actions actions/checkout
		// pull_request checkout).
		runGit(t, root, "update-ref", "-d", "refs/remotes/origin/local-feature")
		runGit(t, root, "update-ref", "refs/remotes/origin/pull/42/merge", "HEAD")
		runGit(t, root, "update-ref", "refs/remotes/pull/42/merge", "HEAD")
		runGit(t, root, "checkout", "--detach", "HEAD")
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error at pull/42/merge refs: %s", err)
		}

		// Verify a feature branch that merges upstream changes from origin/main
		// only reports changes relative to the merged origin/main commit, not
		// upstream commits that landed on origin/main since the initial fork
		// point. origin/main must be at least two commits ahead of the fork
		// point, because git lists the fork point as the first boundary commit
		// unless the merged commit is its direct child.
		runGit(t, root, "update-ref", "-d", "refs/remotes/origin/pull/42/merge")
		runGit(t, root, "update-ref", "-d", "refs/remotes/pull/42/merge")
		runGit(t, root, "checkout", "--detach", "refs/remotes/origin/main")
		writeFile(t, root, "origin_only2.txt", "origin only 2 content")
		runGit(t, root, "add", "origin_only2.txt")
		runGit(t, root, "commit", "-m", "origin commit 2")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		runGit(t, root, "checkout", "local-feature")
		runGit(t, root, "branch", "--unset-upstream")
		runGit(t, root, "merge", "--no-ff", "-m", "merge origin/main", "refs/remotes/origin/main")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  commits = ctx.scm.commits()",
			"  if len(commits) != 3:",
			"    fail('expected 3 commits, got %d: %s' % (len(commits), [c.message for c in commits]))",
			"  affected = sorted([p for p in ctx.scm.affected_files()])",
			"  if affected != ['local1.txt', 'local2.txt', 'shac.star']:",
			"    fail('expected [local1.txt, local2.txt, shac.star], got %s' % affected)",
			"",
			"shac.register_check(cb)",
		)
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error after merging origin/main into feature branch: %s", err)
		}
	})
}

func TestRun_SCM_Git_NoParent(t *testing.T) {
	t.Parallel()

	// The empty tree's hash differs between object formats.
	for _, objectFormat := range []string{"sha1", "sha256"} {
		t.Run("root_commit_"+objectFormat, func(t *testing.T) {
			t.Parallel()
			root := resolvedTempDir(t)
			if out, err := exec.Command("git", "init", "--object-format="+objectFormat, root).CombinedOutput(); err != nil {
				t.Skipf("git doesn't support --object-format=%s: %s\n%s", objectFormat, err, out)
			}
			initGit(t, root)
			writeFile(t, root, "base.txt", "line 1", "line 2", "")
			writeFile(t, root, "shac.star",
				"def cb(ctx):",
				"  commits = [c.message for c in ctx.scm.commits()]",
				"  if commits != ['initial commit\\n']:",
				"    fail('unexpected commits: %s' % commits)",
				"  affected = ctx.scm.affected_files()",
				"  if sorted(affected) != ['base.txt', 'shac.star']:",
				"    fail('unexpected affected files: %s' % sorted(affected))",
				"  meta = affected['base.txt']",
				"  if meta.action != 'A':",
				"    fail('expected action A, got %s' % meta.action)",
				"  lines = [n for n, _ in meta.affected_lines(changed_only = True)]",
				"  if lines != [1, 2]:",
				"    fail('expected lines [1, 2], got %s' % lines)",
				"",
				"shac.register_check(cb)",
			)
			runGit(t, root, "add", ".")
			runGit(t, root, "commit", "-m", "initial commit")

			o := Options{Report: &reportNoPrint{t: t}, Dir: root, EntryPoint: "shac.star"}
			if err := Run(t.Context(), &o); err != nil {
				t.Fatalf("unexpected error on root commit: %s", err)
			}
		})
	}

	t.Run("shallow_clone", func(t *testing.T) {
		t.Parallel()
		src := resolvedTempDir(t)
		initGit(t, src)
		writeFile(t, src, "base.txt", "base content")
		writeFile(t, src, "shac.star",
			"def cb(ctx):",
			"  pass",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, src, "add", ".")
		runGit(t, src, "commit", "-m", "base commit")
		writeFile(t, src, "pr.txt", "pr content")
		runGit(t, src, "add", "pr.txt")
		runGit(t, src, "commit", "-m", "pr commit")

		// Mimic GitHub Actions' actions/checkout for a pull_request event,
		// which by default fetches only the PR merge commit with depth 1.
		root := resolvedTempDir(t)
		initGit(t, root)
		srcURL := "file:///" + strings.TrimPrefix(filepath.ToSlash(src), "/")
		runGit(t, root, "fetch", "--depth=1", srcURL, "+HEAD:refs/remotes/pull/1/merge")
		runGit(t, root, "checkout", "--detach", "refs/remotes/pull/1/merge")

		o := Options{Report: &reportNoPrint{t: t}, Dir: root, EntryPoint: "shac.star"}
		err := Run(t.Context(), &o)
		if err == nil || !strings.Contains(err.Error(), "shallow clone") {
			t.Fatalf("expected shallow clone error, got: %s", err)
		}

		o.AllFiles = true
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error with AllFiles in shallow clone: %s", err)
		}

		// A genuine root commit in a shallow clone is diffed against the empty
		// tree rather than treated as missing its parent.
		runGit(t, root, "checkout", "--orphan", "orphan")
		runGit(t, root, "commit", "-m", "orphan commit")
		o.AllFiles = false
		if err := Run(t.Context(), &o); err != nil {
			t.Fatalf("unexpected error on orphan commit in shallow clone: %s", err)
		}
	})
}

func TestRun_SCM_Git_DiffBase(t *testing.T) {
	t.Parallel()

	setupStackedRepo := func(t *testing.T) string {
		t.Helper()
		root := resolvedTempDir(t)
		initGit(t, root)
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")

		writeFile(t, root, "shared.txt", "line 1\n")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  commits = [c.message.strip() for c in ctx.scm.commits()]",
			"  print('commits=%s' % commits)",
			"  affected = ctx.scm.affected_files()",
			"  for path, meta in sorted(affected.items()):",
			"    lines = [(n, l) for n, l in meta.affected_lines()]",
			"    changed = [(n, l) for n, l in meta.affected_lines(changed_only = True)]",
			"    print('%s action=%s lines=%s changed=%s' % (path, meta.action, lines, changed))",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "base commit")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		// First unsubmitted commit in stack.
		writeFile(t, root, "local1.txt", "local 1\n")
		writeFile(t, root, "shared.txt", "line 1\nfrom commit 1\n")
		runGit(t, root, "add", "local1.txt", "shared.txt")
		runGit(t, root, "commit", "-m", "local commit 1")

		// Second unsubmitted commit in stack.
		writeFile(t, root, "local2.txt", "local 2\n")
		writeFile(t, root, "shared.txt", "line 1\nfrom commit 1\nfrom commit 2\n")
		runGit(t, root, "add", "local2.txt", "shared.txt")
		runGit(t, root, "commit", "-m", "local commit 2")
		return root
	}

	t.Run("stacked_commits", func(t *testing.T) {
		t.Parallel()
		root := setupStackedRepo(t)

		cases := []struct {
			name     string
			diffBase string
			allFiles bool
			want     string
		}{
			{
				name: "auto_upstream",
				want: "[//shac.star:3] commits=[\"local commit 2\", \"local commit 1\"]\n" +
					"[//shac.star:8] local1.txt action=A lines=[(1, \"local 1\")] changed=[(1, \"local 1\")]\n" +
					"[//shac.star:8] local2.txt action=A lines=[(1, \"local 2\")] changed=[(1, \"local 2\")]\n" +
					"[//shac.star:8] shared.txt action=M lines=[(2, \"from commit 1\"), (3, \"from commit 2\")] changed=[(2, \"from commit 1\"), (3, \"from commit 2\")]\n",
			},
			{
				name:     "HEAD~1",
				diffBase: "HEAD~1",
				want: "[//shac.star:3] commits=[\"local commit 2\"]\n" +
					"[//shac.star:8] local2.txt action=A lines=[(1, \"local 2\")] changed=[(1, \"local 2\")]\n" +
					"[//shac.star:8] shared.txt action=M lines=[(3, \"from commit 2\")] changed=[(3, \"from commit 2\")]\n",
			},
			{
				name:     "all_files_with_HEAD~1",
				diffBase: "HEAD~1",
				allFiles: true,
				want: "[//shac.star:3] commits=[\"local commit 2\"]\n" +
					"[//shac.star:8] local1.txt action= lines=[(1, \"local 1\"), (2, \"\")] changed=[]\n" +
					"[//shac.star:8] local2.txt action=A lines=[(1, \"local 2\"), (2, \"\")] changed=[(1, \"local 2\")]\n" +
					"[//shac.star:8] shac.star action= lines=[(1, \"def cb(ctx):\"), (2, \"  commits = [c.message.strip() for c in ctx.scm.commits()]\"), (3, \"  print('commits=%s' % commits)\"), (4, \"  affected = ctx.scm.affected_files()\"), (5, \"  for path, meta in sorted(affected.items()):\"), (6, \"    lines = [(n, l) for n, l in meta.affected_lines()]\"), (7, \"    changed = [(n, l) for n, l in meta.affected_lines(changed_only = True)]\"), (8, \"    print('%s action=%s lines=%s changed=%s' % (path, meta.action, lines, changed))\"), (9, \"\"), (10, \"shac.register_check(cb)\")] changed=[]\n" +
					"[//shac.star:8] shared.txt action=M lines=[(1, \"line 1\"), (2, \"from commit 1\"), (3, \"from commit 2\"), (4, \"\")] changed=[(3, \"from commit 2\")]\n",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				r := reportPrint{t: t}
				if err := Run(t.Context(), &Options{Report: &r, Dir: root, DiffBase: tc.diffBase, AllFiles: tc.allFiles}); err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(tc.want, r.b.String()); diff != "" {
					t.Fatalf("mismatch (-want +got):\n%s", diff)
				}
			})
		}
	})

	t.Run("diverged_branch", func(t *testing.T) {
		t.Parallel()
		root := setupStackedRepo(t)

		// Advance refs/remotes/origin/main so it diverges from the feature
		// branch, and verify --diff-base=refs/remotes/origin/main uses the
		// merge-base rather than treating origin/main changes as local diffs.
		runGit(t, root, "checkout", "-b", "feature")
		runGit(t, root, "checkout", "--detach", "refs/remotes/origin/main")
		writeFile(t, root, "origin_only.txt", "origin only\n")
		runGit(t, root, "add", "origin_only.txt")
		runGit(t, root, "commit", "-m", "origin commit")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		runGit(t, root, "checkout", "feature")

		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: root, DiffBase: "refs/remotes/origin/main"}); err != nil {
			t.Fatal(err)
		}
		want := "[//shac.star:3] commits=[\"local commit 2\", \"local commit 1\"]\n" +
			"[//shac.star:8] local1.txt action=A lines=[(1, \"local 1\")] changed=[(1, \"local 1\")]\n" +
			"[//shac.star:8] local2.txt action=A lines=[(1, \"local 2\")] changed=[(1, \"local 2\")]\n" +
			"[//shac.star:8] shared.txt action=M lines=[(2, \"from commit 1\"), (3, \"from commit 2\")] changed=[(2, \"from commit 1\"), (3, \"from commit 2\")]\n"
		if diff := cmp.Diff(want, r.b.String()); diff != "" {
			t.Fatalf("diverged diff base mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		writeFile(t, root, "shac.star", "def cb(ctx): pass\nshac.register_check(cb)")
		runGit(t, root, "add", "shac.star")
		runGit(t, root, "commit", "-m", "initial")

		// Create an unrelated orphan branch to test merge-base failure.
		runGit(t, root, "branch", "orig")
		runGit(t, root, "checkout", "--orphan", "unrelated")
		runGit(t, root, "commit", "-m", "orphan")
		runGit(t, root, "checkout", "orig")

		errorCases := []struct {
			rev     string
			wantErr string
		}{
			{rev: "does-not-exist", wantErr: `invalid diff base revision "does-not-exist"`},
			{rev: "HEAD^{tree}", wantErr: `invalid diff base revision "HEAD^{tree}"`},
			{rev: "-invalid-flag", wantErr: `invalid diff base revision "-invalid-flag"`},
			{rev: "^HEAD", wantErr: `invalid diff base revision "^HEAD": leading '^' is not allowed`},
			{rev: "unrelated", wantErr: `failed to find merge-base between "unrelated" and HEAD`},
		}
		for _, tc := range errorCases {
			err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: root, DiffBase: tc.rev})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Run(DiffBase=%q) error = %v, want error containing %q", tc.rev, err, tc.wantErr)
			}
		}

		nonGit := t.TempDir()
		writeFile(t, nonGit, "shac.star", "def cb(ctx): pass\nshac.register_check(cb)")
		err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: nonGit, DiffBase: "HEAD~1"})
		if err == nil || !strings.Contains(err.Error(), "--diff-base requires a git repository") {
			t.Errorf("Run(non-git, DiffBase=HEAD~1) error = %v, want --diff-base requires a git repository", err)
		}
	})
}

// TestTestDataFailOrThrow runs all the files under testdata/fail_or_throw/.
//
// These test cases call fail() or throw an exception.
func TestTestDataFailOrThrow(t *testing.T) {
	t.Parallel()
	root, got := enumDir(t, "fail_or_throw")
	data := []struct {
		name  string
		err   string
		trace string
	}{
		{
			"backtrace.star",
			"fail: inner",
			"  //backtrace.star:21:4: in <toplevel>\n" +
				"  //backtrace.star:19:8: in fn1\n" +
				"  //backtrace.star:16:9: in fn2\n",
		},
		{
			"ctx-emit-artifact-dir.star",
			"ctx.emit.artifact: for parameter \"filepath\": \".\" is a directory",
			"  //ctx-emit-artifact-dir.star:16:22: in cb\n",
		},
		{
			"ctx-emit-artifact-inexistant.star",
			"ctx.emit.artifact: for parameter \"filepath\": \"inexistant\" not found",
			"  //ctx-emit-artifact-inexistant.star:16:22: in cb\n",
		},
		{
			"ctx-emit-artifact-kwarg.star",
			"ctx.emit.artifact: unexpected keyword argument \"foo\"",
			"  //ctx-emit-artifact-kwarg.star:16:22: in cb\n",
		},
		{
			"ctx-emit-artifact-type.star",
			"ctx.emit.artifact: for parameter \"content\": got int, want str or bytes",
			"  //ctx-emit-artifact-type.star:16:22: in cb\n",
		},
		{
			"ctx-emit-artifact-windows.star",
			"ctx.emit.artifact: for parameter \"filepath\": \"foo\\\\bar\" use POSIX style path",
			"  //ctx-emit-artifact-windows.star:16:22: in cb\n",
		},

		{
			"ctx-emit-commit_message_finding-commit-struct.star",
			"ctx.emit.commit_message_finding: for parameter \"commit\": got \"struct\", want commit object",
			"  //ctx-emit-commit_message_finding-commit-struct.star:16:36: in cb\n",
		},

		{
			"ctx-emit-commit_message_finding-commit-type.star",
			"ctx.emit.commit_message_finding: for parameter \"commit\": got int, want commit object",
			"  //ctx-emit-commit_message_finding-commit-type.star:16:36: in cb\n",
		},
		{
			"ctx-emit-commit_message_finding-level.star",
			"ctx.emit.commit_message_finding: for parameter \"level\": got \"invalid\", want one of \"notice\", \"warning\" or \"error\"",
			"  //ctx-emit-commit_message_finding-level.star:16:36: in cb\n",
		},

		{
			"ctx-emit-finding-col-line.star",
			"ctx.emit.finding: for parameter \"col\": \"line\" must be specified",
			"  //ctx-emit-finding-col-line.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-col.star",
			"ctx.emit.finding: for parameter \"col\": got -10, line are 1 based",
			"  //ctx-emit-finding-col.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-end_col-less-than-col.star",
			"ctx.emit.finding: for parameter \"end_col\": \"end_col\" (1) must be greater than or equal to \"col\" (2)",
			"  //ctx-emit-finding-end_col-less-than-col.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-end_col-requires-col.star",
			"ctx.emit.finding: for parameter \"end_col\": \"col\" must be specified",
			"  //ctx-emit-finding-end_col-requires-col.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-end_col.star",
			"ctx.emit.finding: for parameter \"end_col\": got -10, line are 1 based",
			"  //ctx-emit-finding-end_col.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-end_line-line-reverse.star",
			"ctx.emit.finding: for parameter \"end_line\": \"end_line\" (1) must be greater than or equal to \"line\" (2)",
			"  //ctx-emit-finding-end_line-line-reverse.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-end_line-line.star",
			"ctx.emit.finding: for parameter \"end_line\": \"line\" must be specified",
			"  //ctx-emit-finding-end_line-line.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-end_line.star",
			"ctx.emit.finding: for parameter \"end_line\": got -10, line are 1 based",
			"  //ctx-emit-finding-end_line.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-kwarg.star",
			"ctx.emit.finding: unexpected keyword argument \"foo\"",
			"  //ctx-emit-finding-kwarg.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-level.star",
			"ctx.emit.finding: for parameter \"level\": got \"invalid\", want one of \"notice\", \"warning\" or \"error\"",
			"  //ctx-emit-finding-level.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-line-no_file.star",
			"ctx.emit.finding: for parameter \"line\": \"filepath\" must be specified",
			"  //ctx-emit-finding-line-no_file.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-line.star",
			"ctx.emit.finding: for parameter \"line\": got -1, line are 1 based",
			"  //ctx-emit-finding-line.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-message.star",
			"ctx.emit.finding: for parameter \"message\": must not be empty",
			"  //ctx-emit-finding-message.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-properties-invalid-key-name.star",
			`ctx.emit.finding: for parameter "properties": key "fail-if-missing-label" not found in ` +
				`allowed_findings_properties`,
			"  //ctx-emit-finding-properties-invalid-key-name.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-properties-invalid-key-type.star",
			"ctx.emit.finding: for parameter \"properties\": dict key must be string, got int",
			"  //ctx-emit-finding-properties-invalid-key-type.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-properties-invalid-type.star",
			"ctx.emit.finding: for parameter \"properties\": got string, want dict",
			"  //ctx-emit-finding-properties-invalid-type.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-replacements-limit.star",
			"ctx.emit.finding: for parameter \"replacements\": excessive number (101) of replacements",
			"  //ctx-emit-finding-replacements-limit.star:17:21: in cb\n",
		},
		{
			"ctx-emit-finding-replacements-list.star",
			"ctx.emit.finding: for parameter \"replacements\": got list, want sequence of str",
			"  //ctx-emit-finding-replacements-list.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-replacements-no_file.star",
			"ctx.emit.finding: for parameter \"replacements\": \"filepath\" must be specified",
			"  //ctx-emit-finding-replacements-no_file.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-replacements-str.star",
			"ctx.emit.finding: for parameter \"replacements\": got string, want starlark.Sequence",
			"  //ctx-emit-finding-replacements-str.star:16:21: in cb\n",
		},
		{
			"ctx-emit-finding-replacements-tuple.star",
			"ctx.emit.finding: for parameter \"replacements\": got tuple, want sequence of str",
			"  //ctx-emit-finding-replacements-tuple.star:16:21: in cb\n",
		},
		{
			"ctx-immutable.star",
			"can't assign to .key field of struct",
			"  //ctx-immutable.star:17:8: in cb\n",
		},
		{
			"ctx-io-read_file-dir.star",
			"ctx.io.read_file: for parameter \"filepath\": \".\" is a directory",
			"  //ctx-io-read_file-dir.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-escape.star",
			"ctx.io.read_file: for parameter \"filepath\": \"../checks.go\" cannot escape root",
			"  //ctx-io-read_file-escape.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-inexistant.star",
			"ctx.io.read_file: for parameter \"filepath\": \"inexistant\" not found",
			"  //ctx-io-read_file-inexistant.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-missing_arg.star",
			"ctx.io.read_file: missing argument for filepath",
			"  //ctx-io-read_file-missing_arg.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-size_big.star",
			"ctx.io.read_file: for parameter \"size\": 36893488147419103232 is an invalid size",
			"  //ctx-io-read_file-size_big.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-size_type.star",
			"ctx.io.read_file: for parameter \"size\": got string, want int",
			"  //ctx-io-read_file-size_type.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-unclean.star",
			"ctx.io.read_file: for parameter \"filepath\": \"path/../file.txt\" pass cleaned path",
			"  //ctx-io-read_file-unclean.star:16:21: in cb\n",
		},
		{
			"ctx-io-read_file-windows.star",
			"ctx.io.read_file: for parameter \"filepath\": \"test\\\\data.txt\" use POSIX style path",
			"  //ctx-io-read_file-windows.star:16:21: in cb\n",
		},
		{
			"ctx-io-stat-escape.star",
			"ctx.io.stat: for parameter \"filepath\": \"../checks.go\" cannot escape root",
			"  //ctx-io-stat-escape.star:16:16: in cb\n",
		},
		{
			"ctx-io-stat-missing_arg.star",
			"ctx.io.stat: missing argument for filepath",
			"  //ctx-io-stat-missing_arg.star:16:16: in cb\n",
		},
		{
			"ctx-io-stat-unclean.star",
			"ctx.io.stat: for parameter \"filepath\": \"path/../file.txt\" pass cleaned path",
			"  //ctx-io-stat-unclean.star:16:16: in cb\n",
		},
		{
			"ctx-io-stat-windows.star",
			"ctx.io.stat: for parameter \"filepath\": \"test\\\\data.txt\" use POSIX style path",
			"  //ctx-io-stat-windows.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-10Mib-exceed.star",
			"wait: process returned too much stderr",
			"  //ctx-os-exec-10Mib-exceed.star:16:93: in cb\n",
		},
		{
			"ctx-os-exec-bad_arg.star",
			"ctx.os.exec: unexpected keyword argument \"unknown\"",
			"  //ctx-os-exec-bad_arg.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-bad_env_key.star",
			"ctx.os.exec: \"env\" key is not a string: 1",
			"  //ctx-os-exec-bad_env_key.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-bad_env_value.star",
			"ctx.os.exec: \"env\" value is not a string: 1",
			"  //ctx-os-exec-bad_env_value.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-bad_stdin_type.star",
			"ctx.os.exec: for parameter \"stdin\": got dict, want str or bytes",
			"  //ctx-os-exec-bad_stdin_type.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-bad_type_in_args.star",
			"ctx.os.exec: for parameter \"cmd\": got list, want sequence of str",
			"  //ctx-os-exec-bad_type_in_args.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-command_not_in_path.star",
			func() string {
				if runtime.GOOS == "windows" {
					return "ctx.os.exec: exec: \"this-command-does-not-exist\": executable file not found in %PATH%"
				}
				return "ctx.os.exec: exec: \"this-command-does-not-exist\": executable file not found in $PATH"
			}(),
			"  //ctx-os-exec-command_not_in_path.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-double_wait.star",
			"wait: wait was already called",
			"  //ctx-os-exec-double_wait.star:21:14: in cb\n",
		},
		{
			"ctx-os-exec-false.star",
			func() string {
				if runtime.GOOS == "windows" {
					return "wait: command failed with exit code 1: [cmd.exe /c exit 1]"
				}
				return "wait: command failed with exit code 1: [false]"
			}(),
			"  //ctx-os-exec-false.star:19:26: in cb\n",
		},
		{
			"ctx-os-exec-invalid_cwd.star",
			"ctx.os.exec: cannot escape root",
			"  //ctx-os-exec-invalid_cwd.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-mutate_result.star",
			"can't assign to .retcode field of struct",
			"  //ctx-os-exec-mutate_result.star:20:8: in cb\n",
		},
		{
			"ctx-os-exec-no_cmd.star",
			"ctx.os.exec: cmdline must not be an empty list",
			"  //ctx-os-exec-no_cmd.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-no_wait.star",
			func() string {
				cmd := "echo hello world"
				if runtime.GOOS == "windows" {
					cmd = "cmd.exe /c " + cmd
				}
				return "wait() was not called on <subprocess \"" + cmd + "\">"
			}(),
			"",
		},
		{
			"ctx-os-exec-ok_retcodes.star",
			func() string {
				if runtime.GOOS == "windows" {
					return "wait: command failed with exit code 0: [cmd.exe /c exit 0]"
				}
				return "wait: command failed with exit code 0: [true]"
			}(),
			"  //ctx-os-exec-ok_retcodes.star:28:45: in cb\n",
		},
		{
			"ctx-os-exec-ok_retcodes_invalid_element.star",
			"ctx.os.exec: for parameter \"ok_retcodes\": got [0, \"blah\"], wanted sequence of ints",
			"  //ctx-os-exec-ok_retcodes_invalid_element.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-ok_retcodes_invalid_type.star",
			"ctx.os.exec: for parameter \"ok_retcodes\": got \"blah\", wanted sequence of ints",
			"  //ctx-os-exec-ok_retcodes_invalid_type.star:16:16: in cb\n",
		},
		{
			"ctx-os-exec-result_unhashable.star",
			"unhashable type: subprocess",
			"  //ctx-os-exec-result_unhashable.star:20:16: in cb\n",
		},
		{
			"ctx-re-allmatches-no_arg.star",
			"ctx.re.allmatches: missing argument for pattern",
			"  //ctx-re-allmatches-no_arg.star:16:22: in cb\n",
		},
		{
			"ctx-re-match-bad_re.star",
			"ctx.re.match: error parsing regexp: missing closing ): `(`",
			"  //ctx-re-match-bad_re.star:16:17: in cb\n",
		},
		{
			"ctx-re-match-no_arg.star",
			"ctx.re.match: missing argument for pattern",
			"  //ctx-re-match-no_arg.star:16:17: in cb\n",
		},
		{
			"ctx-scm-affected_files-arg.star",
			"ctx.scm.affected_files: for parameter include_deleted: got string, want bool",
			"  //ctx-scm-affected_files-arg.star:16:27: in cb\n",
		},
		{
			"ctx-scm-affected_files-kwarg.star",
			"ctx.scm.affected_files: unexpected keyword argument \"unexpected\"",
			"  //ctx-scm-affected_files-kwarg.star:16:27: in cb\n",
		},
		{
			"ctx-scm-all_files-arg.star",
			"ctx.scm.all_files: for parameter include_deleted: got string, want bool",
			"  //ctx-scm-all_files-arg.star:16:22: in cb\n",
		},
		{
			"ctx-scm-all_files-kwarg.star",
			"ctx.scm.all_files: unexpected keyword argument \"unexpected\"",
			"  //ctx-scm-all_files-kwarg.star:16:22: in cb\n",
		},

		{
			"ctx-vars-empty.star",
			"ctx.vars.get: for parameter \"name\": must not be empty",
			"  //ctx-vars-empty.star:16:17: in cb\n",
		},
		{
			"ctx-vars-invalid.star",
			"ctx.vars.get: unknown variable \"invalid_var\"",
			"  //ctx-vars-invalid.star:16:17: in cb\n",
		},
		{
			"empty.star",
			"did you forget to call shac.register_check?",
			"",
		},
		{
			"exec-file.star",
			"fail: undefined: exec",
			"  //exec-file.star:15:1: in <toplevel>\n",
		},
		{
			"exec-statement.star",
			"fail: undefined: exec",
			"  //exec-statement.star:15:1: in <toplevel>\n",
		},
		{
			"fail-check.star",
			"fail: an  unexpected  failure  None\nfail: unexpected keyword argument \"unknown\"",
			"  //fail-check.star:16:9: in cb\n",
		},
		{
			"fail.star",
			"fail: an expected failure",
			"  //fail.star:15:5: in <toplevel>\n",
		},
		{
			"load-from_check.star",
			"fail: load statement within a function",
			// It's a bit sad that the function name is not printed out. This is
			// because this error happens at syntax parsing phase, not at execution
			// phase.
			"  //load-from_check.star:16:5: in <toplevel>\n",
		},
		{
			"load-inexistant.star",
			"cannot load ./inexistant.star: inexistant.star not found",
			"  //load-inexistant.star:15:1: in <toplevel>\n",
		},
		{
			"load-no_symbol.star",
			"//load-no_symbol.star:15:5: load statement must import at least 1 symbol",
			"",
		},
		{
			"load-pkg_inexistant.star",
			"cannot load @inexistant: package not found",
			"  //load-pkg_inexistant.star:15:1: in <toplevel>\n",
		},
		{
			"load-recurse.star",
			"cannot load ./load-recurse.star: //load-recurse.star was loaded in a cycle dependency graph",
			"  //load-recurse.star:15:1: in <toplevel>\n",
		},
		{
			"shac-check-star_args.star",
			"shac.check: \"impl\" must not accept *args",
			"  //shac-check-star_args.star:18:31: in <toplevel>\n",
		},
		{
			"shac-check-star_kwargs.star",
			"shac.check: \"impl\" must not accept **kwargs",
			"  //shac-check-star_kwargs.star:18:31: in <toplevel>\n",
		},
		{
			"shac-check-with_args-ctx.star",
			"with_args: \"ctx\" argument cannot be overridden",
			"  //shac-check-with_args-ctx.star:18:45: in <toplevel>\n",
		},
		{
			"shac-check-with_args-nonexistent_kwarg.star",
			"with_args: invalid argument \"nonexistent\", must be one of: (foo)",
			"  //shac-check-with_args-nonexistent_kwarg.star:18:45: in <toplevel>\n",
		},
		{
			"shac-check-with_args-positional_args.star",
			"with_args: only keyword arguments are allowed",
			"  //shac-check-with_args-positional_args.star:18:45: in <toplevel>\n",
		},
		{
			"shac-immutable.star",
			"can't assign to .key field of struct",
			"  //shac-immutable.star:16:5: in <toplevel>\n",
		},
		{
			"shac-register_check-bad_ctx_name.star",
			"shac.register_check: \"impl\"'s first parameter must be named \"ctx\"",
			"  //shac-register_check-bad_ctx_name.star:18:20: in <toplevel>\n",
		},
		{
			"shac-register_check-bad_type.star",
			"shac.register_check: \"check\" must be a function or shac.check object, got string",
			"  //shac-register_check-bad_type.star:15:20: in <toplevel>\n",
		},
		{
			"shac-register_check-builtin.star",
			"shac.register_check: \"impl\" must not be a built-in function",
			"  //shac-register_check-builtin.star:15:20: in <toplevel>\n",
		},
		{
			"shac-register_check-callback_without_arguments.star",
			"shac.register_check: \"impl\" must be a function accepting one \"ctx\" argument",
			"  //shac-register_check-callback_without_arguments.star:18:20: in <toplevel>\n",
		},
		{
			"shac-register_check-default_ctx.star",
			"shac.register_check: \"impl\" must not have a default value for the \"ctx\" parameter",
			"  //shac-register_check-default_ctx.star:18:20: in <toplevel>\n",
		},
		{
			"shac-register_check-kwarg.star",
			"shac.register_check: unexpected keyword argument \"invalid\"",
			"  //shac-register_check-kwarg.star:18:20: in <toplevel>\n",
		},
		{
			"shac-register_check-lambda.star",
			"shac.register_check: \"name\" must be set when \"impl\" is a lambda",
			"  //shac-register_check-lambda.star:18:20: in <toplevel>\n",
		},
		{
			"shac-register_check-multiple_required_args.star",
			"shac.register_check: \"impl\" cannot have required arguments besides \"ctx\"",
			"  //shac-register_check-multiple_required_args.star:18:20: in <toplevel>\n",
		},
		{
			"shac-register_check-no_arg.star",
			"shac.register_check: missing argument for check",
			"  //shac-register_check-no_arg.star:15:20: in <toplevel>\n",
		},
		{
			"shac-register_check-recursive.star",
			"shac.register_check: can't register checks after done loading",
			"  //shac-register_check-recursive.star:19:24: in cb1\n",
		},
		{
			"shac-register_check-return.star",
			"check \"cb\" returned an object of type string, expected None",
			"",
		},
		{
			"shac-register_check-twice.star",
			"shac.register_check: can't register two checks with the same name \"cb\"",
			"  //shac-register_check-twice.star:22:20: in <toplevel>\n",
		},
		{
			"syntax_error.star",
			"//syntax_error.star:15:1: got '//', want primary expression",
			"",
		},
		{
			"undefined_symbol.star",
			"fail: undefined: undefined_symbol",
			"  //undefined_symbol.star:15:1: in <toplevel>\n",
		},
	}
	want := make([]string, len(data))
	for i := range data {
		want[i] = data[i].name
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			o := Options{Report: &reportNoPrint{t: t}, Dir: root, EntryPoint: data[i].name}
			err := Run(t.Context(), &o)
			if err == nil {
				t.Fatal("expecting an error")
			}
			if diff := cmp.Diff(data[i].err, err.Error()); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
			expectTrace := data[i].trace != ""
			err2, ok := errors.AsType[BacktraceableError](err)
			if ok != expectTrace {
				if expectTrace {
					t.Fatal("expected BacktracableError")
				} else {
					t.Fatalf("unexpected BacktracableError: %s", err2.Backtrace())
				}
			}
			if expectTrace {
				if diff := cmp.Diff("Traceback (most recent call last):\n"+data[i].trace, err2.Backtrace()); diff != "" {
					t.Errorf("mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestRun_NetworkSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" &&
		!(runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")) {
		t.Skipf("Network sandboxing not supported on platform %s-%s", runtime.GOOS, runtime.GOARCH)
	}
	t.Parallel()

	responseBody := "Hello from the server!"
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, responseBody)
	})

	tmpl, err := template.New("shac.star").Parse(
		readFile(t, filepath.Join("testdata", "ctx-os-exec-network_sandbox.template.star")))
	if err != nil {
		t.Fatal(err)
	}

	data := []struct {
		name         string
		allowNetwork bool
		want         string
	}{
		{
			"network blocked",
			false,
			"[//shac.star:22] Exit code: 1\n" +
				"[//shac.star:23] Network unavailable\n\n",
		},
		{
			"network allowed",
			true,
			"[//shac.star:23] " + responseBody + "\n",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(handler)
			defer server.Close()

			var w strings.Builder
			tmpl.Execute(&w, struct {
				ServerURL    string
				AllowNetwork bool
			}{
				ServerURL:    server.URL,
				AllowNetwork: data[i].allowNetwork,
			})

			root := t.TempDir()
			writeFile(t, root, "shac.star", w.String())
			writeFile(t, root, "http_get.sh", readFile(t, filepath.Join("testdata", "http_get.sh")))
			if err := os.Chmod(filepath.Join(root, "http_get.sh"), 0o700); err != nil {
				t.Fatal(err)
			}
			testStarlarkPrint(t, root, "shac.star", false, false, data[i].want)
		})
	}
}

// TestTestDataEmit runs all the files under testdata/emit/.
func TestTestDataEmit(t *testing.T) {
	t.Parallel()
	root, got := enumDir(t, "emit")
	emitFindingProperties := map[string]string{
		"failIfMissingLabel": "Problem-Review",
		"str_key":            "str",
	}
	data := []struct {
		name      string
		findings  []finding
		artifacts []artifact
		err       string
	}{
		{
			"ctx-emit-artifact.star",
			nil,
			[]artifact{
				{
					Check:   "cb",
					File:    "file.txt",
					Content: []byte("content as str"),
				},
				{
					Check:   "cb",
					File:    "file.txt",
					Content: []byte("content as bytes"),
				},
				{
					Check: "cb",
					Root:  root,
					File:  "file.txt",
				},
			},
			"",
		},
		{
			"ctx-emit-finding-error.star",
			[]finding{
				{
					Check:        "cb",
					Level:        Error,
					Message:      "bad code",
					Root:         root,
					File:         "file.txt",
					Span:         Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 10, Col: 1}},
					Replacements: []string{"nothing", "broken code"},
				},
			},
			nil,
			"a check failed",
		},
		{
			"ctx-emit-finding-none.star",
			[]finding{
				{
					Check:   "cb",
					Level:   Error,
					Message: "bad code",
					Root:    root,
					File:    "file.txt",
				},
			},
			nil,
			"a check failed",
		},
		{
			"ctx-emit-finding.star",
			[]finding{
				{
					Check:        "cb",
					Level:        Warning,
					Message:      "please fix",
					Root:         root,
					File:         "file.txt",
					Span:         Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 10, Col: 1}},
					Replacements: []string{"a", "tuple"},
				},
				{
					Check:   "cb",
					Level:   Notice,
					Message: "great code",
					Root:    root,
					File:    "file.txt",
					Span:    Span{Start: Cursor{Line: 100, Col: 2}},
				}, {
					Check:   "cb",
					Level:   "notice",
					Message: "nice",
					Root:    root,
					File:    "file.txt",
					Span:    Span{Start: Cursor{Line: 100, Col: 2}, End: Cursor{Line: 100, Col: 3}},
				},
				{
					Check:        "cb",
					Level:        Warning,
					Message:      "please fix",
					Root:         root,
					File:         "file.txt",
					Span:         Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 10, Col: 1}},
					Replacements: []string{"a", "list"},
				},
				{
					Check:        "cb",
					Level:        "warning",
					Message:      "insert text here",
					Root:         root,
					File:         "file.txt",
					Span:         Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 1}},
					Replacements: []string{"a"},
				},
				{
					Check:        "cb",
					Level:        "warning",
					Message:      "weird",
					Root:         root,
					File:         "file.txt",
					Span:         Span{Start: Cursor{Line: 1}, End: Cursor{Line: 10}},
					Replacements: []string{"a", "dict"},
				},
				{
					Check:        "cb",
					Level:        "warning",
					Message:      "no span, full file",
					Root:         root,
					File:         "file.txt",
					Replacements: []string{"this text is a replacement\nfor the entire file\n"},
				},
				{
					Check:      "cb",
					Level:      "warning",
					Message:    "contains properties",
					Root:       root,
					File:       "file.txt",
					Properties: emitFindingProperties,
				},
			},
			nil,
			"",
		},
	}
	want := make([]string, len(data))
	for i := range data {
		want[i] = data[i].name
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	cmp_opts := []cmp.Option{
		protocmp.Transform(),
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			r := reportEmitNoPrint{t: t}
			o := Options{Report: &r, Dir: root, EntryPoint: data[i].name}
			err := Run(t.Context(), &o)
			if data[i].err != "" {
				if err == nil {
					t.Fatalf("expected error")
				}
				got := err.Error()
				if data[i].err != got {
					t.Fatal(got)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(data[i].findings, r.findings, cmp_opts...); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(data[i].artifacts, r.artifacts); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestRun_FormatterDefaultMessage checks that the default message emitted by
// formatters recommends a `shac fmt` command that will actually fix the
// findings.
func TestRun_FormatterDefaultMessage(t *testing.T) {
	t.Parallel()
	data := []struct {
		name            string
		allFiles        bool
		ignoreUntracked bool
		diffBase        string
		files           []string
		want            string
	}{
		{
			name: "affected files",
			want: "File not formatted. Run `shac fmt` to fix.",
		},
		{
			name:            "no untracked",
			ignoreUntracked: true,
			want:            "File not formatted. Run `shac fmt --no-untracked` to fix.",
		},
		{
			name:     "diff base",
			diffBase: "HEAD~1",
			want:     "File not formatted. Run `shac fmt --diff-base=HEAD~1` to fix.",
		},
		{
			name:     "all files",
			allFiles: true,
			want:     "File not formatted. Run `shac fmt --all` to fix.",
		},
		{
			name:            "all files and no untracked",
			allFiles:        true,
			ignoreUntracked: true,
			want:            "File not formatted. Run `shac fmt --all --no-untracked` to fix.",
		},
		{
			name:  "positional files",
			files: []string{"file.txt"},
			want:  "File not formatted. Run `shac fmt file.txt` to fix.",
		},
		{
			name:     "all files and positional files",
			allFiles: true,
			files:    []string{"file.txt"},
			want:     "File not formatted. Run `shac fmt --all file.txt` to fix.",
		},
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			root := resolvedTempDir(t)
			writeFile(t, root, "file.txt", "unformatted\n")
			writeFile(t, root, "shac.star",
				"def cb(ctx):",
				"    ctx.emit.finding(",
				"        level = \"error\",",
				"        filepath = \"file.txt\",",
				"        replacements = [\"formatted\\n\"],",
				"    )",
				"",
				"shac.register_check(shac.check(cb, formatter = True))",
			)
			if data[i].diffBase != "" {
				initGit(t, root)
				runGit(t, root, "add", "shac.star")
				runGit(t, root, "commit", "-m", "initial")
				runGit(t, root, "add", "file.txt")
				runGit(t, root, "commit", "-m", "add file.txt")
			}
			var files []string
			for _, f := range data[i].files {
				files = append(files, filepath.Join(root, f))
			}
			r := reportEmitNoPrint{t: t}
			o := Options{
				Report:          &r,
				Dir:             root,
				AllFiles:        data[i].allFiles,
				IgnoreUntracked: data[i].ignoreUntracked,
				DiffBase:        data[i].diffBase,
				Files:           files,
				EntryPoint:      "shac.star",
			}
			want := []finding{
				{
					Check:        "cb",
					Level:        Error,
					Message:      strings.ReplaceAll(data[i].want, "file.txt", filepath.Join(root, "file.txt")),
					Root:         root,
					File:         "file.txt",
					Replacements: []string{"formatted\n"},
				},
			}
			if err := Run(t.Context(), &o); err == nil {
				t.Fatal("expected the check to fail")
			} else if err.Error() != "a check failed" {
				t.Fatal(err)
			}
			if diff := cmp.Diff(want, r.findings); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

// TestTestDataPrint runs all the files under testdata/print/.
//
// These test cases call print().
func TestTestDataPrint(t *testing.T) {
	t.Parallel()
	p, got := enumDir(t, "print")
	v := fmt.Sprintf("(%d, %d, %d)", Version[0], Version[1], Version[2])
	data := []struct {
		name        string
		want        string
		ignoreOrder bool
	}{
		{
			name: "ctx-io-read_file-size.star",
			want: "[//ctx-io-read_file-size.star:16] {\n  \"key\":\n",
		},
		{
			name: "ctx-io-read_file.star",
			want: "[//ctx-io-read_file.star:17] {\"key\": \"value\"}\n",
		},
		{
			name: "ctx-io-stat.star",
			want: "[//ctx-io-stat.star:16] file: stat(is_dir = False, is_file = True)\n" +
				"[//ctx-io-stat.star:17] directory: stat(is_dir = True, is_file = False)\n" +
				"[//ctx-io-stat.star:18] missing: None\n" +
				"[//ctx-io-stat.star:19] parent is a file: None\n" +
				"[//ctx-io-stat.star:20] absolute file is_file: True\n" +
				"[//ctx-io-stat.star:21] absolute missing: None\n",
		},
		{
			name: "ctx-io-tempdir.star",
			want: func() string {
				if runtime.GOOS == "windows" {
					return "[//ctx-io-tempdir.star:16] \\0\\0\n" +
						"[//ctx-io-tempdir.star:17] \\0\\1\n" +
						"[//ctx-io-tempdir.star:18] \\0\\2\n"
				}
				return "[//ctx-io-tempdir.star:16] /0/0\n" +
					"[//ctx-io-tempdir.star:17] /0/1\n" +
					"[//ctx-io-tempdir.star:18] /0/2\n"
			}(),
		},
		{
			name: "ctx-io-tempfile.star",
			want: "[//ctx-io-tempfile.star:18] first\nfile\ncontents\n\n" +
				"[//ctx-io-tempfile.star:19] contents\nof\nsecond\nfile\n\n",
		},
		{
			name: "ctx-os-exec-10Mib.star",
			want: "[//ctx-os-exec-10Mib.star:17] 0\n",
		},
		{
			name: "ctx-os-exec-abspath.star",
			want: func() string {
				// TODO(maruel): Decide if we want to do CRLF translation automatically.
				if runtime.GOOS == "windows" {
					return "[//ctx-os-exec-abspath.star:17] Hello, world\r\n\n"
				}
				return "[//ctx-os-exec-abspath.star:17] Hello, world\n\n"
			}(),
		},
		{
			name: "ctx-os-exec-env.star",
			want: func() string {
				// TODO(maruel): Decide if we want to do CRLF translation automatically.
				if runtime.GOOS == "windows" {
					return "[//ctx-os-exec-env.star:24] FOO=foo-value\r\nBAR=bar-value\n"
				}
				return "[//ctx-os-exec-env.star:24] FOO=foo-value\nBAR=bar-value\n"
			}(),
		},
		{
			name: "ctx-os-exec-parallel.star",
			want: strings.Repeat("[//ctx-os-exec-parallel.star:32] Hello, world\n", 1000),
		},
		{
			name: "ctx-os-exec-relpath.star",
			want: func() string {
				// TODO(maruel): Decide if we want to do CRLF translation automatically.
				if runtime.GOOS == "windows" {
					return "[//ctx-os-exec-relpath.star:17] Hello from a nested file\r\n\n"
				}
				return "[//ctx-os-exec-relpath.star:17] Hello from a nested file\n\n"
			}(),
		},
		{
			name: "ctx-os-exec-stdin.star",
			want: "[//ctx-os-exec-stdin.star:30] stdout given NoneType for stdin:\n" +
				"\n" +
				"[//ctx-os-exec-stdin.star:30] stdout given string for stdin:\n" +
				"hello\nfrom\nstdin\nstring\n" +
				"[//ctx-os-exec-stdin.star:30] stdout given bytes for stdin:\n" +
				"hello\nfrom\nstdin\nbytes\n",
		},
		{
			name: "ctx-os-exec-success.star",
			want: "[//ctx-os-exec-success.star:21] retcode: 0\n" +
				"[//ctx-os-exec-success.star:22] stdout: hello from stdout\n" +
				"[//ctx-os-exec-success.star:23] stderr: hello from stderr\n",
		},
		{
			name: "ctx-platform.star",
			want: "[//ctx-platform.star:16] OS: " + runtime.GOOS + "\n" +
				"[//ctx-platform.star:17] Arch: " + runtime.GOARCH + "\n",
		},
		{
			name: "ctx-re-allmatches.star",
			want: "[//ctx-re-allmatches.star:17] ()\n" +
				"[//ctx-re-allmatches.star:20] (match(groups = (\"TODO(foo)\",), offset = 4), match(groups = (\"TODO(bar)\",), offset = 14))\n" +
				"[//ctx-re-allmatches.star:23] (match(groups = (\"anc\", \"n\", \"c\"), offset = 0),)\n",
		},
		{
			name: "ctx-re-match.star",
			want: "[//ctx-re-match.star:17] None\n" +
				"[//ctx-re-match.star:20] match(groups = (\"TODO(foo)\",), offset = 4)\n" +
				"[//ctx-re-match.star:23] match(groups = (\"anc\", \"n\", \"c\"), offset = 0)\n" +
				"[//ctx-re-match.star:26] match(groups = (\"a\", None), offset = 0)\n",
		},
		{
			name: "dir-ctx.star",
			want: "[//dir-ctx.star:16] [\"emit\", \"io\", \"os\", \"platform\", \"re\", \"scm\", \"vars\"]\n",
		},
		{
			name: "dir-shac.star",
			want: "[//dir-shac.star:15] [\"check\", \"commit_hash\", \"edit\", \"register_check\", \"version\"]\n",
		},
		{
			name: "load-diamond_dependency.star",
			want: "[//load-diamond_dependency.star:18] i am a constant\n" +
				"[//load-diamond_dependency.star:19] i am a constant #2\n",
		},
		{
			name: "optional-features.star",
			want: "[//optional-features.star:17] recursion complete\n" +
				"[//optional-features.star:23] set([\"foo\"])\n",
		},
		{
			name: "print-shac-version.star",
			want: "[//print-shac-version.star:15] " + v + "\n",
		},
		{
			name: "shac-check-with_args.star",
			want: "[//shac-check-with_args.star:33] print_hello_check: <check print_hello>\n" +
				"[//shac-check-with_args.star:34] print_goodbye_check: <check print_goodbye>\n" +
				"[//shac-check-with_args.star:35] print_hello_again_check: <check print_hello_again>\n" +
				"[//shac-check-with_args.star:16] hello again\n" +
				"[//shac-check-with_args.star:16] goodbye\n" +
				"[//shac-check-with_args.star:16] hello\n",
			// Ordering of output lines depends on the order in which checks are
			// run, which is nondeterministic and doesn't matter for the
			// purposes of this test.
			ignoreOrder: true,
		},
		{
			name: "shac-check.star",
			want: "[//shac-check.star:19] str(check): <check hello_world>\n" +
				"[//shac-check.star:20] type(check): shac.check\n" +
				"[//shac-check.star:21] bool(check): True\n" +
				"[//shac-check.star:26] hashed: set([<check hello_world>])\n",
		},
		{
			name: "shac-register_check-object.star",
			want: "[//shac-register_check-object.star:16] running from a check object\n",
		},
		{
			name: "shac-register_check-optional_param.star",
			want: "[//shac-register_check-optional_param.star:16] optional_param=\"optional-param-value\"\n",
		},
		{
			name: "shac-register_check.star",
			want: "[//shac-register_check.star:16] running\n",
		},
		{
			name: "subprocess.star",
			want: func() string {
				cmd := "echo hello world"
				if runtime.GOOS == "windows" {
					cmd = "cmd.exe /c " + cmd
				}
				return "[//subprocess.star:20] str(proc): <subprocess \"" + cmd + "\">\n" +
					"[//subprocess.star:21] type(proc): subprocess\n" +
					"[//subprocess.star:22] bool(proc): True\n" +
					"[//subprocess.star:23] dir(proc): [\"wait\"]\n"
			}(),
		},
		{
			name: "true.star",
			want: "[//true.star:15] True\n",
		},
	}
	want := make([]string, len(data))
	for i := range data {
		want[i] = data[i].name
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			testStarlarkPrint(t, p, data[i].name, false, data[i].ignoreOrder, data[i].want)
		})
	}
}

func TestRun_FilesystemSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" &&
		!(runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64")) {
		t.Skip("sandboxing is only supported on darwin and linux-{arm64,amd64}")
	}
	t.Parallel()

	// This file should appear to be nonexistent to commands run within the
	// sandbox on Linux.
	fileOutsideRoot := filepath.Join(t.TempDir(), "foo.txt")
	if err := os.WriteFile(fileOutsideRoot, []byte("foo"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()

	func() {
		execsupport.Mu.Lock()
		defer execsupport.Mu.Unlock()
		writeFileBytes(t, root, "sandbox_read.sh", []byte(""+
			"#!/bin/sh\n"+
			"set -e\n"+
			"cat \""+fileOutsideRoot+"\"\n"), 0o700)
		copyFile(t, root, filepath.Join("testdata", "sandbox_write.sh"))
	}()
	copyFile(t,
		root,
		filepath.Join("testdata", "ctx-os-exec-filesystem_sandbox.star"))

	want := "[//ctx-os-exec-filesystem_sandbox.star:17] sandbox_read.sh retcode: 1\n" +
		"[//ctx-os-exec-filesystem_sandbox.star:18] cat: " + fileOutsideRoot + ": No such file or directory\n" +
		"\n" +
		"[//ctx-os-exec-filesystem_sandbox.star:21] sandbox_write.sh retcode: 1\n" +
		"[//ctx-os-exec-filesystem_sandbox.star:22] touch: cannot touch 'file.txt': Read-only file system\n\n"
	if runtime.GOOS == "darwin" {
		want = "[//ctx-os-exec-filesystem_sandbox.star:17] sandbox_read.sh retcode: 0\n" +
			"[//ctx-os-exec-filesystem_sandbox.star:18] \n" +
			"[//ctx-os-exec-filesystem_sandbox.star:21] sandbox_write.sh retcode: 1\n" +
			"[//ctx-os-exec-filesystem_sandbox.star:22] touch: file.txt: Operation not permitted\n\n"
	}
	testStarlarkPrint(t, root, "ctx-os-exec-filesystem_sandbox.star", false, false, want)
}

func TestRun_CancelStopsStarlark(t *testing.T) {
	t.Parallel()
	loop := []string{
		"def loop():",
		"    while True:",
		"        pass",
		"",
	}
	data := []struct {
		name  string
		lines []string
		// wantErr is a substring of the expected error. If empty, Run is
		// expected to return context.Canceled.
		wantErr string
	}{
		{
			name: "during check",
			lines: []string{
				"def cb(ctx):",
				"    print(\"looping\")",
				"    loop()",
				"",
				"shac.register_check(cb)",
			},
		},
		{
			name: "during load",
			lines: []string{
				"print(\"looping\")",
				"loop()",
			},
		},
		{
			// When one check fails, the other checks get canceled. Register
			// the failing check first so this works even if only one check
			// can run at a time.
			name: "another check failed",
			lines: []string{
				"def failing(ctx):",
				"    fail(\"oh no\")",
				"",
				"def looping(ctx):",
				"    loop()",
				"",
				"shac.register_check(failing)",
				"shac.register_check(looping)",
			},
			wantErr: "oh no",
		},
	}
	for _, tc := range data {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "shac.star", append(slices.Clone(loop), tc.lines...)...)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			// Cancel once the Starlark code is running, the same as when a user
			// hits Ctrl-C. shac sends the output of Starlark print() calls to
			// the reporter's Print method, so reportCancelOnPrint cancels the
			// context when the Starlark code prints "looping" right before it
			// enters its infinite loop. That way the cancellation is guaranteed
			// to happen while the Starlark code is running, without relying on
			// timing. The "another check failed" case doesn't print, since the
			// failing check cancels the context instead.
			r := reportCancelOnPrint{t: t, cancel: cancel}
			err := runWithDeadline(t, func() error {
				return Run(ctx, &Options{Report: &r, Dir: root})
			})
			if tc.wantErr == "" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %s", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected an error containing %q, got %s", tc.wantErr, err)
			}
		})
	}
}

// runWithDeadline returns f's result, failing the test if f doesn't return
// within a minute. This keeps a regression that stops Starlark code from being
// canceled from hanging until the global `go test` timeout. The limit is
// generous because starting shac alone can take several seconds on a loaded
// machine.
func runWithDeadline(t *testing.T, f func() error) error {
	t.Helper()
	errs := make(chan error, 1)
	go func() {
		errs <- f()
	}()
	select {
	case err := <-errs:
		return err
	case <-time.After(time.Minute):
		t.Fatal("timed out waiting for Starlark code to be canceled")
		return nil
	}
}

func TestRun_Vendored(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyTree(t, dir, "testdata/vendored", nil)
	testStarlarkPrint(t, dir, "shac.star", false, false, "[//shac.star:17] True\n")
}

// Utilities

// testStarlarkPrint test a starlark file that calls print().
func testStarlarkPrint(t testing.TB, root, name string, all bool, ignoreOrder bool, want string, files ...string) {
	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root, AllFiles: all, EntryPoint: name, Files: files}
	if err := Run(t.Context(), &o); err != nil {
		t.Helper()
		t.Fatal(err)
	}
	got := r.b.String()
	if ignoreOrder {
		want = sortLines(want)
		got = sortLines(got)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Helper()
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func sortLines(str string) string {
	str = strings.TrimSuffix(str, "\n")
	lines := strings.Split(str, "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n") + "\n"
}

func enumDir(t *testing.T, name string) (string, []string) {
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	d, err := os.ReadDir(p)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(d))
	for i := range d {
		n := d[i].Name()
		if strings.HasSuffix(n, ".star") && !d[i].IsDir() {
			out = append(out, n)
		}
	}
	dest := t.TempDir()
	copyTree(t, dest, p, nil)
	return dest, out
}

func makeGit(t testing.TB) string {
	t.Helper()
	// scm.go requires two commits. Not really worth fixing yet, it's only
	// annoying in unit tests.
	root := resolvedTempDir(t)
	initGit(t, root)

	writeFile(t, root, "file.txt", "First file\nIt doesn't contain\na lot of lines.\n")
	runGit(t, root, "add", "file.txt")
	runGit(t, root, "commit", "-m", "Initial commit")

	runGit(t, root, "mv", "file.txt", "a.txt")
	writeFile(t, root, "a.txt", "First file\nIt contains\na lot of lines.\n")
	runGit(t, root, "add", "a.txt")
	writeFile(t, root, "z.txt", "Second file")
	runGit(t, root, "add", "z.txt")
	runGit(t, root, "commit", "-m", "Second commit")
	return root
}

func initGit(t testing.TB, dir string) {
	t.Helper()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "engine test")
}

func copySCM(t testing.TB, dst string) {
	m, err := filepath.Glob(filepath.Join("testdata", "scm", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range m {
		copyFile(t, dst, src)
	}
}

// resolvedTempDir creates a new test tempdir and resolves all symlinks. This is
// useful when creating a temp dir and passing into shac, then comparing some
// output, because shac internally resolves symlinks.
func resolvedTempDir(t testing.TB) string {
	d := t.TempDir()
	// Evaluate symlinks so that tests work on Mac, where t.TempDir() returns
	// path under /var, but /var is symlinked to /private/var and os.Getwd()
	// returns the path with symlinks resolved.
	d, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func copyFile(t testing.TB, dst, src string) {
	t.Helper()
	d, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	s, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	writeFileBytes(t, dst, filepath.Base(src), d, s.Mode()&0o700)
}

func writeFile(t testing.TB, root, path string, lines ...string) {
	t.Helper()
	content := strings.Join(lines, "\n")
	writeFileBytes(t, root, path, []byte(content), 0o600)
}

func writeFileBytes(t testing.TB, root, path string, content []byte, perm os.FileMode) {
	t.Helper()
	abs := filepath.Join(root, path)
	mkdirAll(t, filepath.Dir(abs))
	if err := os.WriteFile(abs, content, perm); err != nil {
		t.Fatal(err)
	}
}

func mkdirAll(t testing.TB, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func runGit(t testing.TB, root string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		// Make git versions before 2.32 skip home configuration.
		"GIT_CONFIG_NOGLOBAL=true",
		"HOME=",
		"GIT_CONFIG_NOSYSTEM=true",
		"XDG_CONFIG_HOME=",
		// The right way for more recent git versions to skip home configuration.
		"GIT_CONFIG_GLOBAL=",
		"GIT_CONFIG_SYSTEM=",
		"GIT_AUTHOR_DATE=2000-01-01T00:00:00",
		"GIT_COMMITTER_DATE=2000-01-01T00:00:00",
		"LANG=C")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Helper()
		t.Fatalf("failed to run git %s\n%s\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

type reportNoPrint struct {
	t testing.TB
}

func (r *reportNoPrint) EmitFinding(ctx context.Context, check string, level Level, message, root, file string, s Span, replacements []string, edits []Edit, props map[string]string) error {
	r.t.Errorf("unexpected finding: %s: %s, %q, %s, %s, %# v, %v, %v, %v", check, level, message, root, file, s, replacements, edits, props)
	return errors.New("not implemented")
}

func (r *reportNoPrint) EmitCommitMessageFinding(ctx context.Context, check string, level Level, message string, commitHash string, commitMessage string, s Span, props map[string]string) error {
	r.t.Errorf("unexpected commit message finding: %s: %s, %q, %s, %s, %# v", check, level, message, commitHash, commitMessage, s)
	return errors.New("not implemented")
}

func (r *reportNoPrint) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	r.t.Errorf("unexpected artifact: %s: %s", check, file)
	return errors.New("not implemented")
}

func (r *reportNoPrint) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, l Level, err error) {
}

func (r *reportNoPrint) Print(ctx context.Context, check, file string, line int, message string) {
	r.t.Errorf("unexpected print: %s %s(%d): %s", check, file, line, message)
}

// reportCancelOnPrint cancels a context when a check prints, so tests can
// cancel shac at a known point in the middle of a check.
type reportCancelOnPrint struct {
	reportNoPrint
	cancel context.CancelFunc
}

func (r *reportCancelOnPrint) Print(ctx context.Context, check, file string, line int, message string) {
	r.cancel()
}

type reportPrint struct {
	reportNoPrint
	mu sync.Mutex
	b  strings.Builder
}

func (r *reportPrint) Print(ctx context.Context, check, file string, line int, message string) {
	r.mu.Lock()
	fmt.Fprintf(&r.b, "[%s:%d] %s\n", file, line, message)
	r.mu.Unlock()
}

type finding struct {
	Check        string
	Level        Level
	Message      string
	Root         string
	File         string
	Span         Span
	Replacements []string
	Edits        []Edit
	Properties   map[string]string
}

type commitMessageFinding struct {
	Check         string
	Level         Level
	Message       string
	CommitHash    string
	CommitMessage string
	Span          Span
}

type artifact struct {
	Check   string
	Root    string
	File    string
	Content []byte
}

type reportEmitNoPrint struct {
	reportNoPrint
	mu                    sync.Mutex
	findings              []finding
	commitMessageFindings []commitMessageFinding
	artifacts             []artifact
}

func (r *reportEmitNoPrint) EmitFinding(ctx context.Context, check string, level Level, message, root, file string, s Span, replacements []string, edits []Edit, props map[string]string) error {
	r.mu.Lock()
	r.findings = append(r.findings, finding{
		Check:        check,
		Level:        level,
		Message:      message,
		Root:         root,
		File:         file,
		Span:         s,
		Replacements: replacements,
		Edits:        edits,
		Properties:   props,
	})
	r.mu.Unlock()
	return nil
}

func (r *reportEmitNoPrint) EmitCommitMessageFinding(ctx context.Context, check string, level Level, message string, commitHash string, commitMessage string, s Span, props map[string]string) error {
	r.mu.Lock()
	r.commitMessageFindings = append(r.commitMessageFindings, commitMessageFinding{
		Check:         check,
		Level:         level,
		Message:       message,
		CommitHash:    commitHash,
		CommitMessage: commitMessage,
		Span:          s,
	})
	r.mu.Unlock()
	return nil
}

func (r *reportEmitNoPrint) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	r.mu.Lock()
	r.artifacts = append(r.artifacts, artifact{Check: check, Root: root, File: file, Content: content})
	r.mu.Unlock()
	return nil
}

type reportEmitPrint struct {
	reportPrint
	findings  []finding
	artifacts []artifact
}

func (r *reportEmitPrint) EmitFinding(ctx context.Context, check string, level Level, message, root, file string, s Span, replacements []string, edits []Edit, props map[string]string) error {
	r.mu.Lock()
	r.findings = append(r.findings, finding{
		Check:        check,
		Level:        level,
		Message:      message,
		Root:         root,
		File:         file,
		Span:         s,
		Replacements: replacements,
		Edits:        edits,
		Properties:   props,
	})
	r.mu.Unlock()
	return nil
}

func (r *reportEmitPrint) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	r.mu.Lock()
	r.artifacts = append(r.artifacts, artifact{Check: check, Root: root, File: file, Content: content})
	r.mu.Unlock()
	return nil
}

func TestRun_SCM_Symlinks(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Skipping test on Windows")
	}
	root := resolvedTempDir(t)
	initGit(t, root)

	writeFile(t, root, "a.txt", "regular file")
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "dir/b.txt", "file in dir")

	if err := os.Symlink("a.txt", filepath.Join(root, "link_to_file")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", filepath.Join(root, "link_to_dir")); err != nil {
		t.Fatal(err)
	}

	runGit(t, root, "add", "a.txt", "dir/b.txt", "link_to_file", "link_to_dir")
	runGit(t, root, "commit", "-m", "Initial commit")

	// Make a second commit so HEAD~1 points to Initial commit.
	writeFile(t, root, "touch.txt", "touch")
	runGit(t, root, "add", "touch.txt")
	runGit(t, root, "commit", "-m", "Second commit")

	t.Run("all_files_default", func(t *testing.T) {
		t.Parallel()
		want := "[//test1.star:6] \n" +
			"a.txt: \n" +
			"dir/b.txt: \n" +
			"\n"

		writeFile(t, root, "test1.star", `def cb(ctx):
    out = "\n"
    for path, meta in ctx.scm.all_files().items():
        if path in ["a.txt", "dir/b.txt"]:
            out += path + ": " + meta.action + "\n"
    print(out)
shac.register_check(cb)`)
		testStarlarkPrint(t, root, "test1.star", false, true, want)
	})

	t.Run("all_files_include_symlinks", func(t *testing.T) {
		t.Parallel()
		want := "[//test2.star:6] \n" +
			"a.txt: \n" +
			"dir/b.txt: \n" +
			"link_to_file: \n" +
			"\n"

		writeFile(t, root, "test2.star", `def cb(ctx):
    out = "\n"
    for path, meta in ctx.scm.all_files(include_symlinks=True).items():
        if path in ["a.txt", "dir/b.txt", "link_to_file", "link_to_dir"]:
            out += path + ": " + meta.action + "\n"
    print(out)
shac.register_check(cb)`)
		testStarlarkPrint(t, root, "test2.star", false, true, want)
	})
}

func TestRun_PropertiesValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		shac_textproto string
		star           string
		wantErr        string
		wantFinding    bool
	}{
		{
			name:           "omitted schema disallows any property",
			shac_textproto: ``,
			star: `
def cb(ctx):
    ctx.emit.finding(level = "notice", message = "foo", properties = {"any_prop": "val"})
shac.register_check(cb)
`,
			wantErr: ` for parameter "properties": no properties are supported in allowed_findings_properties field`,
		},
		{
			name: "empty schema allows no properties",
			shac_textproto: `
allowed_findings_properties: {}
`,
			star: `
def cb(ctx):
    ctx.emit.finding(level = "notice", message = "foo", properties = {"any_prop": "val"})
shac.register_check(cb)
`,
			wantErr: ` for parameter "properties": no properties are supported in allowed_findings_properties field`,
		},
		{
			name: "empty schema allows empty properties",
			shac_textproto: `
allowed_findings_properties: {}
`,
			star: `
def cb(ctx):
    ctx.emit.finding(level = "notice", message = "foo", properties = {})
shac.register_check(cb)
`,
			wantFinding: true,
		},
		{
			name: "empty schema allows omitted properties",
			shac_textproto: `
allowed_findings_properties: {}
`,
			star: `
def cb(ctx):
    ctx.emit.finding(level = "notice", message = "foo")
shac.register_check(cb)
`,
			wantFinding: true,
		},
		{
			name: "validated properties success",
			shac_textproto: `
allowed_findings_properties: {
  properties: [
    {
      name: "str_prop"
    }
  ]
}
`,
			star: `
def cb(ctx):
    ctx.emit.finding(level = "notice", message = "foo", properties = {"str_prop": "val"})
shac.register_check(cb)
`,
			wantFinding: true,
		},
		{
			name: "validated properties invalid key",
			shac_textproto: `
allowed_findings_properties: {
  properties: [
    {
      name: "str_prop"
    }
  ]
}
`,
			star: `
def cb(ctx):
    ctx.emit.finding(level = "notice", message = "foo", properties = {"invalid_prop": "val"})
shac.register_check(cb)
`,
			wantErr: `key "invalid_prop" not found in allowed_findings_properties`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "shac.star", tc.star)
			writeFile(t, root, "shac.textproto", tc.shac_textproto)
			var report reportEmitNoPrint
			o := Options{
				Dir:        root,
				Report:     &report,
				EntryPoint: "shac.star",
			}
			err := Run(t.Context(), &o)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("expected error to contain %q, got %q", tc.wantErr, err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if tc.wantFinding {
					report.mu.Lock()
					findingsLen := len(report.findings)
					report.mu.Unlock()
					if findingsLen == 0 {
						t.Error("expected a finding to be emitted, got none")
					}
				}
			}
		})
	}
}

func TestResolveRoot_StopsAtShacTextprotoInsideGitRepo(t *testing.T) {
	t.Parallel()
	outerRepo := resolvedTempDir(t)
	initGit(t, outerRepo)
	writeFile(t, outerRepo, "shac.textproto", "")

	stagedDir := filepath.Join(outerRepo, "out", "runfiles")
	writeFile(t, stagedDir, "shac.textproto", "")

	got, err := resolveRoot(t.Context(), stagedDir)
	if err != nil {
		t.Fatalf("resolveRoot failed: %v", err)
	}
	want := strings.ReplaceAll(filepath.Clean(stagedDir), string(os.PathSeparator), "/")
	if got != want {
		t.Fatalf("resolveRoot(%q) = %q, want %q", stagedDir, got, want)
	}

	// A subdirectory without shac.textproto should still walk up to outerRepo.
	subDir := filepath.Join(outerRepo, "subdir")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	gotSub, err := resolveRoot(t.Context(), subDir)
	if err != nil {
		t.Fatalf("resolveRoot failed: %v", err)
	}
	wantOuter := strings.ReplaceAll(filepath.Clean(outerRepo), string(os.PathSeparator), "/")
	if gotSub != wantOuter {
		t.Fatalf("resolveRoot(%q) = %q, want %q", subDir, gotSub, wantOuter)
	}
}

func TestRun_OverridesShacFileDirs(t *testing.T) {
	t.Parallel()

	root := makeGit(t)

	writeFile(t, root, "shac.star",
		"def check_root(ctx):",
		"  print(\"root check\")",
		"shac.register_check(check_root)")
	writeFile(t, root, filepath.Join("a", "shac.star"),
		"def check_a(ctx):",
		"  print(\"a check\")",
		"shac.register_check(check_a)")
	writeFile(t, root, filepath.Join("a", "b.txt"), "hello")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Add test files")

	r := reportPrint{t: t}
	o := Options{Report: &r, Dir: root, Files: []string{filepath.Join(root, "a", "b.txt")}, Recurse: true}

	if err := Run(t.Context(), &o); err != nil {
		t.Fatalf("Run(%+v) failed: %s", o, err)
	}

	gotLines := strings.Split(strings.TrimSpace(r.b.String()), "\n")
	slices.Sort(gotLines)
	wantLines := []string{
		"[//a/shac.star:2] a check",
		"[//shac.star:2] root check",
	}

	if diff := cmp.Diff(wantLines, gotLines); diff != "" {
		t.Errorf("Run(%+v) output mismatch (-want +got):\n%s", o, diff)
	}
}

func TestRun_ShacFileDirs_IgnorePatterns(t *testing.T) {
	t.Parallel()

	root := makeGit(t)
	writeFile(t, root, ".gitignore", "/a/git_ignored/\n")
	writeFile(t, root, "shac.textproto", prototext.Format(&Document{
		Ignore: []string{
			"/a/ignored/",
		},
	}))

	writeFile(t, root, "shac.star",
		"def check_root(ctx):",
		"  print(\"root check\")",
		"shac.register_check(check_root)")
	writeFile(t, root, filepath.Join("a", "shac.star"),
		"def check_a(ctx):",
		"  print(\"a check\")",
		"shac.register_check(check_a)")
	writeFile(t, root, filepath.Join("a", "ignored", "shac.star"),
		"def check_ignored(ctx):",
		"  print(\"ignored check\")",
		"shac.register_check(check_ignored)")
	writeFile(t, root, filepath.Join("a", "ignored", "nested", "shac.star"),
		"def check_ignored_nested(ctx):",
		"  print(\"ignored nested check\")",
		"shac.register_check(check_ignored_nested)")
	writeFile(t, root, filepath.Join("a", "git_ignored", "shac.star"),
		"def check_git_ignored(ctx):",
		"  print(\"git ignored check\")",
		"shac.register_check(check_git_ignored)")
	writeFile(t, root, filepath.Join("a", "b.txt"), "hello")
	writeFile(t, root, filepath.Join("a", "ignored", "c.txt"), "hello")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "Add test files")

	tests := []struct {
		name      string
		files     []string
		wantLines []string
	}{
		{
			name:  "ignore_pattern_filters_directory",
			files: []string{filepath.Join(root, "a")},
			wantLines: []string{
				"[//a/shac.star:2] a check",
				"[//shac.star:2] root check",
			},
		},
		{
			name:  "explicit_cli_argument_exempts_directory",
			files: []string{filepath.Join(root, "a", "ignored")},
			wantLines: []string{
				"[//a/ignored/nested/shac.star:2] ignored nested check",
				"[//a/ignored/shac.star:2] ignored check",
				"[//a/shac.star:2] a check",
				"[//shac.star:2] root check",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := reportPrint{t: t}
			o := Options{Report: &r, Dir: root, Files: tc.files, Recurse: true}

			if err := Run(t.Context(), &o); err != nil {
				t.Fatalf("Run(%+v) failed: %s", o, err)
			}

			gotLines := strings.Split(strings.TrimSpace(r.b.String()), "\n")
			slices.Sort(gotLines)
			if diff := cmp.Diff(tc.wantLines, gotLines); diff != "" {
				t.Errorf("Run(%+v) output mismatch (-want +got):\n%s", o, diff)
			}
		})
	}
}

func init() {
	// Silence logging.
	log.SetOutput(io.Discard)
}

func TestRun_FailLevel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "file.txt", "content\n")
	writeFile(t, root, "shac.star", ""+
		"def warn(ctx):\n"+
		"    ctx.emit.finding(level = \"warning\", message = \"a warning\")\n"+
		"\n"+
		"shac.register_check(warn)\n")

	data := []struct {
		level   Level
		wantErr error
	}{
		{Nothing, nil},
		{Error, nil},
		{Warning, ErrCheckFailed},
		{Notice, ErrCheckFailed},
	}
	for _, d := range data {
		t.Run(string(d.level), func(t *testing.T) {
			t.Parallel()
			o := Options{
				Report:    &reportEmitNoPrint{t: t},
				Dir:       root,
				FailLevel: d.level,
				config:    "../config/valid.textproto",
			}
			if err := Run(t.Context(), &o); !errors.Is(err, d.wantErr) {
				t.Fatalf("Run() error = %v, want %v", err, d.wantErr)
			}
		})
	}
}

func TestRun_InvalidFailLevel(t *testing.T) {
	t.Parallel()
	o := Options{Dir: t.TempDir(), FailLevel: "fatal"}
	err := Run(t.Context(), &o)
	if err == nil || err.Error() != `invalid fail level "fatal"` {
		t.Fatalf("Run() error = %v, want invalid fail level error", err)
	}
}

func TestRun_StdinErrors(t *testing.T) {
	t.Parallel()
	root := resolvedTempDir(t)
	subdir := filepath.Join(root, "sub")
	mkdirAll(t, subdir)

	data := []struct {
		name    string
		files   []string
		wantErr string
	}{
		{
			name:    "no files",
			wantErr: "analyzing stdin requires exactly one file",
		},
		{
			name:    "multiple files",
			files:   []string{"a.txt", "b.txt"},
			wantErr: "analyzing stdin requires exactly one file",
		},
		{
			name:    "directory",
			files:   []string{subdir},
			wantErr: fmt.Sprintf("is a directory: %s", subdir),
		},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			o := Options{
				Dir:   root,
				Files: d.files,
				Stdin: []byte("content\n"),
			}
			err := Run(t.Context(), &o)
			if err == nil {
				t.Fatalf("Run() succeeded, want error %q", d.wantErr)
			}
			if err.Error() != d.wantErr {
				t.Fatalf("Run() error = %q, want %q", err.Error(), d.wantErr)
			}
		})
	}
}

func TestLevelAtLeast(t *testing.T) {
	t.Parallel()
	data := []struct {
		l, min Level
		want   bool
	}{
		{Error, Error, true},
		{Error, Warning, true},
		{Warning, Error, false},
		{Warning, Notice, true},
		{Notice, Warning, false},
		{Notice, Nothing, true},
		{Nothing, Nothing, false},
		{Nothing, Notice, false},
	}
	for _, d := range data {
		if got := d.l.AtLeast(d.min); got != d.want {
			t.Errorf("%q.AtLeast(%q) = %t, want %t", d.l, d.min, got, d.want)
		}
	}
}

func TestRun_SCM_Git_CommitInspection(t *testing.T) {
	t.Parallel()

	t.Run("stacked_and_uncommitted", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")

		writeFile(t, root, "base.txt", "line1\nline2\nline3\n")
		writeFile(t, root, "to_delete.txt", "bye\n")
		writeFile(t, root, "to_rename.txt", "r1\nr2\nr3\nr4\nr5\n")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  for c in ctx.scm.commits(include_uncommitted = True):",
			"    label = c.message.strip() if c.hash else 'UNCOMMITTED'",
			"    files = c.changed_files(include_deleted = True)",
			"    for p, meta in sorted(files.items()):",
			"      body = '<deleted>' if meta.action == 'D' else str(c.read_file(p, size = None))",
			"      old = meta.old_content()",
			"      old_str = '<none>' if old == None else str(old)",
			"      print('%s|%s|%s|%r|old=%r|lines=%s' % (label, p, meta.action, body, old_str, meta.affected_lines()))",
			"  # Verify positional glob and size truncation.",
			"  c0 = ctx.scm.commits(include_uncommitted = True)[0]",
			"  print('glob=%s' % sorted(c0.changed_files('c*.txt').keys()))",
			"  print('trunc=%r' % str(c0.read_file('base.txt', size = 5)))",
			"  print('old_trunc=%r' % str(c0.changed_files()['base.txt'].old_content(size = 5)))",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "base")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		// Commit 1: edit base.txt (delete line2), rename+edit to_rename.txt, and delete to_delete.txt.
		writeFile(t, root, "base.txt", "line1\nline3\n")
		if err := os.Remove(filepath.Join(root, "to_delete.txt")); err != nil {
			t.Fatalf("remove failed: %s", err)
		}
		if err := os.Remove(filepath.Join(root, "to_rename.txt")); err != nil {
			t.Fatalf("remove failed: %s", err)
		}
		writeFile(t, root, "renamed.txt", "r1\nr2-mod\nr3\nr4\nr5\n")
		runGit(t, root, "add", "-A")
		runGit(t, root, "commit", "-m", "commit 1")

		// Commit 2: edit base.txt again (append line4) and add c2.txt.
		writeFile(t, root, "base.txt", "line1\nline3\nline4\n")
		writeFile(t, root, "c2.txt", "hello\n")
		runGit(t, root, "add", "-A")
		runGit(t, root, "commit", "-m", "commit 2")

		// Clean working tree: include_uncommitted=True should not prepend an
		// empty synthetic commit.
		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: root}); err != nil {
			t.Fatalf("clean run failed: %s", err)
		}
		wantClean := "" +
			"[//shac.star:9] commit 2|base.txt|M|\"line1\\nline3\\nline4\\n\"|old=\"line1\\nline3\\n\"|lines=((3, \"line4\"),)\n" +
			"[//shac.star:9] commit 2|c2.txt|A|\"hello\\n\"|old=\"<none>\"|lines=((1, \"hello\"),)\n" +
			"[//shac.star:9] commit 1|base.txt|M|\"line1\\nline3\\n\"|old=\"line1\\nline2\\nline3\\n\"|lines=()\n" +
			"[//shac.star:9] commit 1|renamed.txt|R|\"r1\\nr2-mod\\nr3\\nr4\\nr5\\n\"|old=\"r1\\nr2\\nr3\\nr4\\nr5\\n\"|lines=((2, \"r2-mod\"),)\n" +
			"[//shac.star:9] commit 1|to_delete.txt|D|\"<deleted>\"|old=\"bye\\n\"|lines=()\n" +
			"[//shac.star:12] glob=[\"c2.txt\"]\n" +
			"[//shac.star:13] trunc=\"line1\"\n" +
			"[//shac.star:14] old_trunc=\"line1\"\n"
		if diff := cmp.Diff(wantClean, r.b.String()); diff != "" {
			t.Fatalf("clean run mismatch (-want +got):\n%s", diff)
		}

		// With --all and explicit file args, commit.changed_files() must stay
		// scoped strictly to each commit.
		rAll := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rAll, Dir: root, AllFiles: true}); err != nil {
			t.Fatalf("--all run failed: %s", err)
		}
		if diff := cmp.Diff(wantClean, rAll.b.String()); diff != "" {
			t.Fatalf("--all run mismatch (-want +got):\n%s", diff)
		}
		rFiles := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rFiles, Dir: root, Files: []string{filepath.Join(root, "c2.txt")}}); err != nil {
			t.Fatalf("explicit files run failed: %s", err)
		}
		if diff := cmp.Diff(wantClean, rFiles.b.String()); diff != "" {
			t.Fatalf("explicit files run mismatch (-want +got):\n%s", diff)
		}

		// Add uncommitted tracked edit and untracked file.
		writeFile(t, root, "base.txt", "line1\nline3\nline4\nwork\n")
		writeFile(t, root, "untracked.txt", "new\n")
		rDirty := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rDirty, Dir: root}); err != nil {
			t.Fatalf("dirty run failed: %s", err)
		}
		wantDirty := "" +
			"[//shac.star:9] UNCOMMITTED|base.txt|M|\"line1\\nline3\\nline4\\nwork\\n\"|old=\"line1\\nline3\\nline4\\n\"|lines=((4, \"work\"),)\n" +
			"[//shac.star:9] UNCOMMITTED|untracked.txt|A|\"new\\n\"|old=\"<none>\"|lines=((1, \"new\"), (2, \"\"))\n" +
			strings.Replace(wantClean, "[//shac.star:12] glob=[\"c2.txt\"]\n", "[//shac.star:12] glob=[]\n", 1)
		if diff := cmp.Diff(wantDirty, rDirty.b.String()); diff != "" {
			t.Fatalf("dirty run mismatch (-want +got):\n%s", diff)
		}

		// With --no-untracked, untracked.txt is excluded from UNCOMMITTED.
		rNoUntracked := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rNoUntracked, Dir: root, IgnoreUntracked: true}); err != nil {
			t.Fatalf("--no-untracked run failed: %s", err)
		}
		wantNoUntracked := "" +
			"[//shac.star:9] UNCOMMITTED|base.txt|M|\"line1\\nline3\\nline4\\nwork\\n\"|old=\"line1\\nline3\\nline4\\n\"|lines=((4, \"work\"),)\n" +
			strings.Replace(wantClean, "[//shac.star:12] glob=[\"c2.txt\"]\n", "[//shac.star:12] glob=[]\n", 1)
		if diff := cmp.Diff(wantNoUntracked, rNoUntracked.b.String()); diff != "" {
			t.Fatalf("--no-untracked run mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("synthetic_commit_rejected_by_commit_message_finding", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  c = ctx.scm.commits(include_uncommitted = True)[0]",
			"  ctx.emit.commit_message_finding(level = 'error', message = 'bad', commit = c)",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "initial")
		writeFile(t, root, "dirty.txt", "dirty\n")

		err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: root})
		if err == nil || !strings.Contains(err.Error(), "cannot emit commit message finding for uncommitted changes") {
			t.Fatalf("expected synthetic commit rejection, got: %s", err)
		}
	})

	t.Run("root_and_merge_commits", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)

		writeFile(t, root, "base.txt", "1\n2\n3\n")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  for c in ctx.scm.commits():",
			"    files = c.changed_files()",
			"    print('%s|merge=%s|%s' % (c.message.strip(), c.is_merge, sorted(files.keys())))",
			"    for p, meta in sorted(files.items()):",
			"      old = meta.old_content()",
			"      print('  %s:old=%r lines=%s' % (p, None if old == None else str(old), meta.affected_lines()))",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "root commit")

		// Verify root commit diffs against empty tree.
		rRoot := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rRoot, Dir: root}); err != nil {
			t.Fatalf("root commit run failed: %s", err)
		}
		if !strings.Contains(rRoot.b.String(), `root commit|merge=False|["base.txt", "shac.star"]`) {
			t.Fatalf("unexpected root commit output:\n%s", rRoot.b.String())
		}

		// Create diverged upstream branch and merge it with a conflict
		// resolution in base.txt; upstream_only.txt must not be blamed on the
		// merge commit.
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		runGit(t, root, "checkout", "-b", "feat")
		writeFile(t, root, "feat.txt", "f\n")
		writeFile(t, root, "base.txt", "1\n2-feat\n3\n")
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "feat commit")

		runGit(t, root, "checkout", "main")
		writeFile(t, root, "upstream_only.txt", "u\n")
		writeFile(t, root, "base.txt", "1\n2-main\n3\n")
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "upstream commit")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		runGit(t, root, "checkout", "feat")
		cmd := exec.CommandContext(t.Context(), "git", "merge", "--no-ff", "main")
		cmd.Dir = root
		cmd.Env = gitEnv()
		outMerge, mergeErr := cmd.CombinedOutput()
		if mergeErr == nil || !strings.Contains(string(outMerge), "CONFLICT") {
			t.Fatalf("expected merge conflict in base.txt, err=%v out=%s", mergeErr, outMerge)
		}
		writeFile(t, root, "base.txt", "1\n2-resolved\n3\n")
		runGit(t, root, "add", "base.txt")
		runGit(t, root, "commit", "-m", "merge main")
		if parents := strings.Fields(runGit(t, root, "rev-list", "--parents", "-n", "1", "HEAD")); len(parents) != 3 {
			t.Fatalf("expected merge commit with 2 parents, got: %v", parents)
		}

		rMerge := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rMerge, Dir: root}); err != nil {
			t.Fatalf("merge commit run failed: %s", err)
		}
		out := rMerge.b.String()
		if !strings.Contains(out, `merge main|merge=True|["base.txt"]`) {
			t.Fatalf("expected merge commit to only include base.txt, got:\n%s", out)
		}
		if !strings.Contains(out, `feat commit|merge=False|`) {
			t.Fatalf("expected feat commit to have is_merge=False, got:\n%s", out)
		}
		if strings.Contains(out, "upstream_only.txt") {
			t.Fatalf("merge commit should not blame upstream_only.txt, got:\n%s", out)
		}
		if !strings.Contains(out, `base.txt:old="1\n2-feat\n3\n" lines=((2, "2-resolved"),)`) {
			t.Fatalf("expected merge commit old_content and affected_lines vs first parent, got:\n%s", out)
		}
	})

	t.Run("filtered_and_subdir", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")

		writeFile(t, root, "shac.textproto", "ignore: \"/ignored/\"\n")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  for c in ctx.scm.commits(include_uncommitted = True):",
			"    label = c.message.strip() if c.hash else 'UNCOMMITTED'",
			"    print('root:%s|%s' % (label, sorted(c.changed_files().keys())))",
			"",
			"shac.register_check(cb)",
		)
		writeFile(t, root, "sub/shac.star",
			"def cb(ctx):",
			"  for c in ctx.scm.commits(include_uncommitted = True):",
			"    label = c.message.strip() if c.hash else 'UNCOMMITTED'",
			"    files = c.changed_files()",
			"    print('%s|%s' % (label, sorted(files.keys())))",
			"    for p, meta in sorted(files.items()):",
			"      print('  read:%s=%r old=%r' % (p, str(c.read_file(p)), str(meta.old_content())))",
			"",
			"shac.register_check(cb)",
		)
		writeFile(t, root, "sub/a.txt", "v0\n")
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "base")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		writeFile(t, root, "sub/a.txt", "v1\n")
		writeFile(t, root, "outside.txt", "out\n")
		writeFile(t, root, "ignored/x.txt", "ign\n")
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "c1")

		// Uncommitted change ONLY in ignored/: neither root nor sub/ should see
		// a synthetic UNCOMMITTED commit, and ignored/x.txt must stay ignored
		// even when passed explicitly on the command line.
		writeFile(t, root, "ignored/x.txt", "ign2\n")

		wantLines := []string{
			`[//shac.star:4] root:c1|["outside.txt", "sub/a.txt"]`,
			`[//sub/shac.star:5] c1|["a.txt"]`,
			`[//sub/shac.star:7]   read:a.txt="v1\n" old="v0\n"`,
		}
		checkOutput := func(t *testing.T, label string, got string) {
			t.Helper()
			gotLines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
			slices.Sort(gotLines)
			if diff := cmp.Diff(wantLines, gotLines); diff != "" {
				t.Fatalf("%s mismatch (-want +got):\n%s", label, diff)
			}
		}

		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: root, Recurse: true}); err != nil {
			t.Fatalf("subdir run failed: %s", err)
		}
		checkOutput(t, "ignored-only dirty run", r.b.String())

		// Explicit CLI file argument pointing at an ignored file must not
		// un-ignore it in commit.changed_files().
		rExplicitIgnored := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rExplicitIgnored, Dir: root, Recurse: true, Files: []string{filepath.Join(root, "ignored/x.txt"), filepath.Join(root, "sub/a.txt")}}); err != nil {
			t.Fatalf("explicit ignored run failed: %s", err)
		}
		checkOutput(t, "explicit ignored run", rExplicitIgnored.b.String())

		// Dirtying outside.txt should prepend UNCOMMITTED for root but still
		// not for sub/.
		writeFile(t, root, "outside.txt", "out2\n")
		rOutside := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &rOutside, Dir: root, Recurse: true}); err != nil {
			t.Fatalf("outside dirty run failed: %s", err)
		}
		wantOutside := append([]string{`[//shac.star:4] root:UNCOMMITTED|["outside.txt"]`}, wantLines...)
		slices.Sort(wantOutside)
		gotOutside := strings.Split(strings.TrimSuffix(rOutside.b.String(), "\n"), "\n")
		slices.Sort(gotOutside)
		if diff := cmp.Diff(wantOutside, gotOutside); diff != "" {
			t.Fatalf("outside dirty run mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("outside_git", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  print('commits=%s' % (ctx.scm.commits(include_uncommitted = True),))",
			"  for p, meta in sorted(ctx.scm.affected_files().items()):",
			"    print('%s|%s' % (p, meta.old_content()))",
			"",
			"shac.register_check(cb)",
		)
		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: root}); err != nil {
			t.Fatalf("non-git run failed: %s", err)
		}
		want := "[//shac.star:2] commits=()\n[//shac.star:4] shac.star|None\n"
		if diff := cmp.Diff(want, r.b.String()); diff != "" {
			t.Fatalf("non-git run mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("symlinks", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks require elevated privileges on Windows")
		}
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")
		writeFile(t, root, "target.txt", "secret target contents\n")
		writeFile(t, root, "shac.star",
			"def cb(ctx):",
			"  for c in ctx.scm.commits(include_uncommitted = True):",
			"    tag = 'UNCOMMITTED' if c.hash == '' else c.message.splitlines()[0]",
			"    default_keys = sorted(c.changed_files().keys())",
			"    with_links = c.changed_files(include_symlinks = True)",
			"    print('%s|default=%s|links=%s' % (tag, default_keys, sorted(with_links.keys())))",
			"    for p in sorted(with_links.keys()):",
			"      print('  read:%s=%r' % (p, str(c.read_file(p))))",
			"",
			"shac.register_check(cb)",
		)
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "base")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

		if err := os.Symlink("target.txt", filepath.Join(root, "committed_link")); err != nil {
			t.Fatalf("symlink failed: %s", err)
		}
		runGit(t, root, "add", "committed_link")
		runGit(t, root, "commit", "-m", "add_link")

		if err := os.Symlink("target.txt", filepath.Join(root, "uncommitted_link")); err != nil {
			t.Fatalf("symlink failed: %s", err)
		}
		// Add a symlink loop and an in-repo symlink directory to verify
		// uncommitted listing doesn't crash on ELOOP and read_file doesn't
		// traverse symlinked parent directories.
		if err := os.Symlink("loop_a", filepath.Join(root, "loop_a")); err != nil {
			t.Fatalf("symlink loop failed: %s", err)
		}
		writeFile(t, root, "real_dir/child.txt", "inside\n")
		if err := os.Symlink("real_dir", filepath.Join(root, "dir_link")); err != nil {
			t.Fatalf("dir symlink failed: %s", err)
		}

		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: root}); err != nil {
			t.Fatalf("Run failed: %s", err)
		}
		want := "" +
			"[//shac.star:6] UNCOMMITTED|default=[\"real_dir/child.txt\"]|links=[\"real_dir/child.txt\", \"uncommitted_link\"]\n" +
			"[//shac.star:8]   read:real_dir/child.txt=\"inside\\n\"\n" +
			"[//shac.star:8]   read:uncommitted_link=\"target.txt\"\n" +
			"[//shac.star:6] add_link|default=[]|links=[\"committed_link\"]\n" +
			"[//shac.star:8]   read:committed_link=\"target.txt\"\n"
		if diff := cmp.Diff(want, r.b.String()); diff != "" {
			t.Fatalf("symlink commit inspection mismatch (-want +got):\n%s", diff)
		}

		// Reading through a symlinked parent directory or symlink loop on the
		// synthetic uncommitted commit must fail with "not found", matching
		// git cat-file blob on real commits.
		for _, badPath := range []string{"dir_link/child.txt", "loop_a/child.txt"} {
			writeFile(t, root, "shac.star",
				"def cb(ctx):",
				"  c = ctx.scm.commits(include_uncommitted = True)[0]",
				fmt.Sprintf("  c.read_file(%q)", badPath),
				"",
				"shac.register_check(cb)",
			)
			err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: root})
			if err == nil || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("read_file(%q) error = %s, want not found", badPath, err)
			}
		}
	})

	t.Run("read_file_errors", func(t *testing.T) {
		t.Parallel()
		root := resolvedTempDir(t)
		initGit(t, root)
		runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")
		writeFile(t, root, "sub/a.txt", "hi\n")
		runGit(t, root, "add", ".")
		runGit(t, root, "commit", "-m", "base")
		runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")
		// Use an OID absent from the superproject's object database, matching a
		// real git submodule entry.
		const externalSubmodOID = "0123456789abcdef0123456789abcdef01234567"
		runGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+externalSubmodOID+",submod")
		runGit(t, root, "commit", "-m", "add submod")
		writeFile(t, root, "dirty.txt", "uncommitted\n")

		errCases := []struct {
			name    string
			setup   string
			expr    string
			wantErr string
		}{
			{name: "missing", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file("missing.txt")`, wantErr: `not found`},
			{name: "dir", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file("sub")`, wantErr: `is a directory`},
			{name: "dot", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file(".")`, wantErr: `is a directory`},
			{name: "submodule", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file("submod")`, wantErr: `is a submodule`},
			{name: "enotdir_commit", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file("sub/a.txt/child")`, wantErr: `not found`},
			{name: "enotdir_uncommitted", setup: `c = ctx.scm.commits(include_uncommitted = True)[0]`, expr: `c.read_file("sub/a.txt/child")`, wantErr: `not found`},
			{name: "dir_uncommitted", setup: `c = ctx.scm.commits(include_uncommitted = True)[0]`, expr: `c.read_file("sub")`, wantErr: `is a directory`},
			{name: "escape", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file("../a.txt")`, wantErr: `cannot escape root`},
			{name: "abs", setup: `c = ctx.scm.commits()[0]`, expr: `c.read_file("/etc/passwd")`, wantErr: `do not use absolute path`},
			{name: "positional_bool", setup: ``, expr: `ctx.scm.commits(True)`, wantErr: `unexpected positional arguments`},
		}
		for _, tc := range errCases {
			t.Run(tc.name, func(t *testing.T) {
				lines := []string{"def cb(ctx):"}
				if tc.setup != "" {
					lines = append(lines, "  "+tc.setup)
				}
				lines = append(lines, "  "+tc.expr, "", "shac.register_check(cb)")
				writeFile(t, root, "shac.star", lines...)
				err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: root})
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Run(%s) error = %s, want substring %q", tc.name, err, tc.wantErr)
				}
				if strings.Contains(err.Error(), root) {
					t.Fatalf("Run(%s) error leaked host root %q: %s", tc.name, root, err)
				}
			})
		}
	})
}

func TestRun_SCM_Git_OldContent(t *testing.T) {
	t.Parallel()
	root := resolvedTempDir(t)
	initGit(t, root)
	runGit(t, root, "remote", "add", "origin", "https://example.com/repo.git")

	writeFile(t, root, ".gitignore", "ignored.txt\n")
	writeFile(t, root, "unchanged.txt", "same\n")
	writeFile(t, root, "renamed_same.txt", "move me\n")
	writeFile(t, root, "deleted.txt", "gone\n")
	writeFile(t, root, "shac.star",
		"def cb(ctx):",
		"  for p, meta in sorted(ctx.scm.all_files(include_deleted = True).items()):",
		"    if p == 'shac.star':",
		"      continue",
		"    old = meta.old_content()",
		"    print('%s|%s|%r' % (p, meta.action, None if old == None else str(old)))",
		"",
		"shac.register_check(cb)",
	)
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "base")
	// Add a gitlink (submodule) entry pointing at an OID outside the
	// superproject's object database so we verify replacing it with a regular
	// file (action "T") returns None from old_content().
	const externalSubmodOID = "0123456789abcdef0123456789abcdef01234567"
	runGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+externalSubmodOID+",submod")
	runGit(t, root, "commit", "-m", "add submod")
	runGit(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

	runGit(t, root, "mv", "renamed_same.txt", "renamed_same_dst.txt")
	if err := os.Remove(filepath.Join(root, "deleted.txt")); err != nil {
		t.Fatalf("remove failed: %s", err)
	}
	runGit(t, root, "rm", "--cached", "submod")
	writeFile(t, root, "submod", "now a regular file\n")
	runGit(t, root, "add", "submod")
	writeFile(t, root, "untracked_text.txt", "u1\nu2\n")
	writeFile(t, root, "ignored.txt", "ignored contents\n")

	for _, allFiles := range []bool{false, true} {
		t.Run(fmt.Sprintf("all=%t", allFiles), func(t *testing.T) {
			r := reportPrint{t: t}
			if err := Run(t.Context(), &Options{Report: &r, Dir: root, AllFiles: allFiles}); err != nil {
				t.Fatalf("Run(AllFiles=%t) failed: %s", allFiles, err)
			}
			want := "" +
				"[//shac.star:6] .gitignore||\"ignored.txt\\n\"\n" +
				"[//shac.star:6] deleted.txt|D|\"gone\\n\"\n" +
				"[//shac.star:6] renamed_same_dst.txt|R|\"move me\\n\"\n" +
				"[//shac.star:6] submod|T|None\n" +
				"[//shac.star:6] unchanged.txt||\"same\\n\"\n" +
				"[//shac.star:6] untracked_text.txt|A|None\n"
			if diff := cmp.Diff(want, r.b.String()); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("stdin", func(t *testing.T) {
		r := reportPrint{t: t}
		err := Run(t.Context(), &Options{
			Report: &r,
			Dir:    root,
			Files:  []string{filepath.Join(root, "unchanged.txt")},
			Stdin:  []byte("from stdin\n"),
		})
		if err != nil {
			t.Fatalf("Run(Stdin) failed: %s", err)
		}
		want := "[//shac.star:6] unchanged.txt||None\n"
		if diff := cmp.Diff(want, r.b.String()); diff != "" {
			t.Fatalf("stdin mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("gitignored_explicit_file", func(t *testing.T) {
		r := reportPrint{t: t}
		err := Run(t.Context(), &Options{
			Report: &r,
			Dir:    root,
			Files:  []string{filepath.Join(root, "ignored.txt")},
		})
		if err != nil {
			t.Fatalf("Run(ignored.txt) failed: %s", err)
		}
		want := "" +
			"[//shac.star:6] .gitignore||\"ignored.txt\\n\"\n" +
			"[//shac.star:6] deleted.txt|D|\"gone\\n\"\n" +
			"[//shac.star:6] ignored.txt||None\n" +
			"[//shac.star:6] renamed_same_dst.txt|R|\"move me\\n\"\n" +
			"[//shac.star:6] submod|T|None\n" +
			"[//shac.star:6] unchanged.txt||\"same\\n\"\n" +
			"[//shac.star:6] untracked_text.txt|A|None\n"
		if diff := cmp.Diff(want, r.b.String()); diff != "" {
			t.Fatalf("gitignored explicit file mismatch (-want +got):\n%s", diff)
		}
	})
}
