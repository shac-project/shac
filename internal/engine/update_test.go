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
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestUpdate_EndToEndGit(t *testing.T) {
	// Not parallel because this test sets GIT_CONFIG_* environment variables.
	depRepo := t.TempDir()
	initGit(t, depRepo)
	runGit(t, depRepo, "checkout", "-b", "main")
	writeFile(t, depRepo, "check.star", "VAL = 1\n")
	runGit(t, depRepo, "add", "check.star")
	runGit(t, depRepo, "commit", "-m", "initial")
	sha1 := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "HEAD"))

	writeFile(t, depRepo, "check.star", "VAL = 2\n")
	runGit(t, depRepo, "add", "check.star")
	runGit(t, depRepo, "commit", "-m", "second")
	sha2 := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "HEAD"))
	// Create an annotated tag pointing at sha2 so we verify peeling to the
	// underlying commit SHA (not the tag object SHA).
	runGit(t, depRepo, "tag", "-a", "v1.0", "-m", "release v1.0")

	runGit(t, depRepo, "checkout", "-b", "other", sha1)
	writeFile(t, depRepo, "check.star", "VAL = 3\n")
	runGit(t, depRepo, "add", "check.star")
	runGit(t, depRepo, "commit", "-m", "other branch")
	shaOther := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "HEAD"))
	// Create both a branch and a tag named "collide" to verify ambiguity detection.
	runGit(t, depRepo, "branch", "collide", sha1)
	runGit(t, depRepo, "tag", "collide", sha2)
	runGit(t, depRepo, "checkout", "main")

	root := t.TempDir()
	const commentHeader = "# Keep this header comment intact.\n"
	writeFile(t, root, "shac.textproto", ""+
		commentHeader+
		"requirements {\n"+
		"  direct {\n"+
		"    # Keep this inline comment too.\n"+
		"    url: \"example.com/foo\"\n"+
		"    alias: \"foo\"\n"+
		"    version: \""+sha1+"\" # trailing comment\n"+
		"  }\n"+
		"}\n")

	t.Setenv("GIT_CONFIG_GLOBAL", "")
	t.Setenv("GIT_CONFIG_SYSTEM", "")
	t.Setenv("GIT_CONFIG_NOGLOBAL", "true")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "true")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+depRepo+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://example.com/foo")

	updates, err := Update(t.Context(), &UpdateOptions{Dir: root})
	if err != nil {
		t.Fatalf("Update failed: %s", err)
	}
	want := []DependencyUpdate{
		{
			URL:        "example.com/foo",
			Alias:      "foo",
			OldVersion: sha1,
			NewVersion: sha2,
		},
	}
	if diff := cmp.Diff(want, updates); diff != "" {
		t.Fatalf("unexpected updates (-want +got):\n%s", diff)
	}

	gotBytes, err := os.ReadFile(filepath.Join(root, "shac.textproto"))
	if err != nil {
		t.Fatal(err)
	}
	wantText := "" +
		commentHeader +
		"requirements {\n" +
		"  direct {\n" +
		"    # Keep this inline comment too.\n" +
		"    url: \"example.com/foo\"\n" +
		"    alias: \"foo\"\n" +
		"    version: \"" + sha2 + "\" # trailing comment\n" +
		"  }\n" +
		"}\n"
	if diff := cmp.Diff(wantText, string(gotBytes)); diff != "" {
		t.Fatalf("unexpected shac.textproto (-want +got):\n%s", diff)
	}

	// Running Update again with --ref other updates by alias to the other branch.
	updates, err = Update(t.Context(), &UpdateOptions{
		Dir:  root,
		Deps: []string{"foo"},
		Ref:  "other",
	})
	if err != nil {
		t.Fatalf("Update --ref other failed: %s", err)
	}
	wantOther := []DependencyUpdate{
		{
			URL:        "example.com/foo",
			Alias:      "foo",
			OldVersion: sha2,
			NewVersion: shaOther,
		},
	}
	if diff := cmp.Diff(wantOther, updates); diff != "" {
		t.Fatalf("unexpected updates for --ref other (-want +got):\n%s", diff)
	}

	// Annotated tag must peel to commit SHA sha2 (not the tag object SHA) and
	// be fetchable by packageManager.ensureGitPkg.
	updates, err = Update(t.Context(), &UpdateOptions{
		Dir:  root,
		Deps: []string{"foo"},
		Ref:  "v1.0",
	})
	if err != nil {
		t.Fatalf("Update --ref v1.0 failed: %s", err)
	}
	if len(updates) != 1 || updates[0].NewVersion != sha2 {
		t.Fatalf("annotated tag v1.0 resolved to %+v, want commit SHA %s", updates, sha2)
	}
	if _, err := newPackageManager(t.TempDir()).ensureGitPkg(t.Context(), "example.com/foo", updates[0].NewVersion); err != nil {
		t.Fatalf("ensureGitPkg failed for annotated tag commit SHA: %s", err)
	}

	// Full ref path for annotated tag also peels to commit SHA.
	updates, err = Update(t.Context(), &UpdateOptions{
		Dir:  root,
		Deps: []string{"foo"},
		Ref:  "refs/tags/v1.0",
	})
	if err != nil {
		t.Fatalf("Update --ref refs/tags/v1.0 failed: %s", err)
	}
	if len(updates) != 1 || updates[0].NewVersion != sha2 {
		t.Fatalf("annotated tag refs/tags/v1.0 resolved to %+v, want commit SHA %s", updates, sha2)
	}

	// Branch + tag with the same short name must error as ambiguous.
	if _, err := Update(t.Context(), &UpdateOptions{Dir: root, Deps: []string{"foo"}, Ref: "collide"}); err == nil || !strings.Contains(err.Error(), `ambiguous ref "collide"`) {
		t.Fatalf("expected ambiguous ref error for branch+tag collision, got: %s", err)
	}
}

func TestUpdate_PreservesFormattingAndHandlesMultipleDeps(t *testing.T) {
	t.Parallel()
	const (
		oldSHA1 = "1111111111111111111111111111111111111111"
		oldSHA2 = "2222222222222222222222222222222222222222"
		oldSHA3 = "3333333333333333333333333333333333333333"
		newSHA1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newSHA2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		newSHA3 = "cccccccccccccccccccccccccccccccccccccccc"
		bogus   = "dddddddddddddddddddddddddddddddddddddddd"
	)
	makeConfig := func(v1, v2, v3 string) string {
		return "" +
			"# Comment mentioning old SHA unquoted: " + oldSHA1 + "\n" +
			"requirements: {\n" +
			"  direct: [\n" +
			"    {\n" +
			"      # version before url\n" +
			"      version: \"" + v1 + "\"\n" +
			"      url: \"example.com/first\"\n" +
			"      alias: \"first\"\n" +
			"    },\n" +
			"    <\n" +
			"      url: \"example.com/second\"\n" +
			"      alias: \"second\"\n" +
			"      version: '" + v2 + "'\n" +
			"    >,\n" +
			"    {\n" +
			"      url: \"example.com/local\"\n" +
			"      local_path: \"third_party/local\"\n" +
			"    }\n" +
			"  ]\n" +
			"  indirect <\n" +
			"    url: \"example.com/indirect\"\n" +
			"    version: \"" + v3 + "\"\n" +
			"  >\n" +
			"}\n"
	}

	root := t.TempDir()
	writeFile(t, root, "shac.textproto", makeConfig(oldSHA1, oldSHA2, oldSHA3))

	fakeGit := func(_ context.Context, _ string, args ...string) (string, error) {
		if len(args) >= 4 && args[0] == "ls-remote" && args[1] == "--" {
			switch args[2] {
			case "https://example.com/first":
				// Include a refs/remotes/origin/HEAD line with a different SHA
				// to verify exact-match lookup picks HEAD, not suffix matches.
				return bogus + "\trefs/remotes/origin/HEAD\n" + newSHA1 + "\tHEAD\n", nil
			case "https://example.com/second":
				return newSHA2 + "\tHEAD\n", nil
			case "https://example.com/indirect":
				return newSHA3 + "\tHEAD\n", nil
			}
		}
		return "", fmt.Errorf("unexpected git args: %v", args)
	}

	// Update only "first" (deduplicating URL + alias).
	updates, err := Update(t.Context(), &UpdateOptions{
		Dir:        root,
		Deps:       []string{"first", "example.com/first"},
		gitCommand: fakeGit,
	})
	if err != nil {
		t.Fatalf("Update(first) failed: %s", err)
	}
	wantFirst := []DependencyUpdate{
		{URL: "example.com/first", Alias: "first", OldVersion: oldSHA1, NewVersion: newSHA1},
	}
	if diff := cmp.Diff(wantFirst, updates); diff != "" {
		t.Fatalf("unexpected updates (-want +got):\n%s", diff)
	}

	// Second dep, indirect dep, and comment mentioning oldSHA1 must be untouched.
	gotBytes, err := os.ReadFile(filepath.Join(root, "shac.textproto"))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(makeConfig(newSHA1, oldSHA2, oldSHA3), string(gotBytes)); diff != "" {
		t.Fatalf("unexpected shac.textproto after Update(first) (-want +got):\n%s", diff)
	}

	// Update all remaining remote deps (direct + indirect, skipping local_path).
	updates, err = Update(t.Context(), &UpdateOptions{
		Dir:        root,
		gitCommand: fakeGit,
	})
	if err != nil {
		t.Fatalf("Update(all) failed: %s", err)
	}
	wantAll := []DependencyUpdate{
		{URL: "example.com/first", Alias: "first", OldVersion: newSHA1, NewVersion: newSHA1},
		{URL: "example.com/second", Alias: "second", OldVersion: oldSHA2, NewVersion: newSHA2},
		{URL: "example.com/indirect", OldVersion: oldSHA3, NewVersion: newSHA3},
	}
	if diff := cmp.Diff(wantAll, updates); diff != "" {
		t.Fatalf("unexpected updates (-want +got):\n%s", diff)
	}
	gotBytes, err = os.ReadFile(filepath.Join(root, "shac.textproto"))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(makeConfig(newSHA1, newSHA2, newSHA3), string(gotBytes)); diff != "" {
		t.Fatalf("unexpected shac.textproto after Update(all) (-want +got):\n%s", diff)
	}
}

func TestUpdate_VendorPathAndAlreadyUpToDate(t *testing.T) {
	t.Parallel()
	const sha = "1111111111111111111111111111111111111111"

	t.Run("vendor_path_no_args_is_noop", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "shac.textproto", ""+
			"vendor_path: \"vendor\"\n"+
			"requirements {\n"+
			"  direct {\n"+
			"    url: \"example.com/foo\"\n"+
			"    version: \""+sha+"\"\n"+
			"  }\n"+
			"}\n")
		updates, err := Update(t.Context(), &UpdateOptions{Dir: root})
		if err != nil {
			t.Fatalf("Update failed: %s", err)
		}
		if len(updates) != 0 {
			t.Fatalf("expected no updates for vendor_path config, got: %+v", updates)
		}
		if _, err := Update(t.Context(), &UpdateOptions{Dir: root, Deps: []string{"example.com/foo"}}); err == nil || !strings.Contains(err.Error(), "is vendored (vendor_path is set) and cannot be updated") {
			t.Fatalf("expected vendored dep error for vendor_path explicit arg, got: %s", err)
		}
		if _, err := Update(t.Context(), &UpdateOptions{Dir: root, Version: sha}); err == nil || !strings.Contains(err.Error(), "matched 0") {
			t.Fatalf("expected matched 0 error for --version with vendor_path, got: %s", err)
		}
	})

	t.Run("already_up_to_date_does_not_rewrite", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cfgPath := filepath.Join(root, "shac.textproto")
		writeFile(t, root, "shac.textproto", ""+
			"requirements {\n"+
			"  direct {\n"+
			"    url: \"example.com/foo\"\n"+
			"    version: \""+sha+"\"\n"+
			"  }\n"+
			"}\n")
		fixedTime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
		if err := os.Chtimes(cfgPath, fixedTime, fixedTime); err != nil {
			t.Fatal(err)
		}

		updates, err := Update(t.Context(), &UpdateOptions{
			Dir:     root,
			Version: sha,
		})
		if err != nil {
			t.Fatalf("Update failed when already up to date: %s", err)
		}
		fi, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(fixedTime) {
			t.Fatalf("shac.textproto mtime changed from %s to %s when already up to date", fixedTime, fi.ModTime())
		}
		want := []DependencyUpdate{
			{URL: "example.com/foo", OldVersion: sha, NewVersion: sha},
		}
		if diff := cmp.Diff(want, updates); diff != "" {
			t.Fatalf("unexpected updates (-want +got):\n%s", diff)
		}
	})
}

func TestUpdate_ExplicitVersionAndErrors(t *testing.T) {
	t.Parallel()
	const (
		oldSHA = "1111111111111111111111111111111111111111"
		newSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	t.Run("explicit_version", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "shac.textproto", ""+
			"requirements {\n"+
			"  direct {\n"+
			"    url: \"example.com/foo\"\n"+
			"    version: \""+oldSHA+"\"\n"+
			"  }\n"+
			"}\n")
		updates, err := Update(t.Context(), &UpdateOptions{
			Dir:     root,
			Version: newSHA,
			gitCommand: func(context.Context, string, ...string) (string, error) {
				return "", fmt.Errorf("git should not be invoked when --version is set")
			},
		})
		if err != nil {
			t.Fatalf("Update(--version) failed: %s", err)
		}
		want := []DependencyUpdate{
			{URL: "example.com/foo", OldVersion: oldSHA, NewVersion: newSHA},
		}
		if diff := cmp.Diff(want, updates); diff != "" {
			t.Fatalf("unexpected updates (-want +got):\n%s", diff)
		}
	})

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "shac.textproto", ""+
			"requirements {\n"+
			"  direct {\n"+
			"    url: \"example.com/a\"\n"+
			"    version: \""+oldSHA+"\"\n"+
			"  }\n"+
			"  direct {\n"+
			"    url: \"example.com/b\"\n"+
			"    version: \""+oldSHA+"\"\n"+
			"  }\n"+
			"  direct {\n"+
			"    url: \"example.com/local\"\n"+
			"    local_path: \"local\"\n"+
			"  }\n"+
			"}\n")

		emptyRoot := t.TempDir()
		writeFile(t, emptyRoot, "shac.textproto", "")

		dupRoot := t.TempDir()
		dupConfig := "" +
			"# Previous pin: \"" + oldSHA + "\"\n" +
			"requirements {\n" +
			"  direct {\n" +
			"    url: \"example.com/a\"\n" +
			"    version: \"" + oldSHA + "\"\n" +
			"  }\n" +
			"}\n"
		writeFile(t, dupRoot, "shac.textproto", dupConfig)

		futureVersionRoot := t.TempDir()
		writeFile(t, futureVersionRoot, "shac.textproto", ""+
			"min_shac_version: \"0.9.0\"\n"+
			"future_unknown_field: true\n")

		cases := []struct {
			name    string
			opts    UpdateOptions
			wantErr string
		}{
			{
				name:    "ref_and_version",
				opts:    UpdateOptions{Dir: root, Ref: "main", Version: newSHA},
				wantErr: "cannot specify both --ref and --version",
			},
			{
				name:    "invalid_version",
				opts:    UpdateOptions{Dir: root, Version: "not-a-sha"},
				wantErr: "invalid --version",
			},
			{
				name:    "version_with_zero_deps",
				opts:    UpdateOptions{Dir: emptyRoot, Version: newSHA},
				wantErr: "--version can only be used when updating a single dependency (matched 0)",
			},
			{
				name:    "version_with_multiple_deps",
				opts:    UpdateOptions{Dir: root, Version: newSHA},
				wantErr: "--version can only be used when updating a single dependency (matched 2)",
			},
			{
				name:    "unknown_dep",
				opts:    UpdateOptions{Dir: root, Deps: []string{"nope"}},
				wantErr: `unknown dependency "nope"`,
			},
			{
				name:    "local_dep_explicit",
				opts:    UpdateOptions{Dir: root, Deps: []string{"example.com/local"}},
				wantErr: `dependency "example.com/local" uses local_path and cannot be updated`,
			},
			{
				name:    "missing_config",
				opts:    UpdateOptions{Dir: t.TempDir()},
				wantErr: "shac.textproto not found",
			},
			{
				name:    "duplicate_quoted_sha",
				opts:    UpdateOptions{Dir: dupRoot, Version: newSHA},
				wantErr: "update it by hand",
			},
			{
				name:    "unsupported_min_shac_version",
				opts:    UpdateOptions{Dir: futureVersionRoot},
				wantErr: "min_shac_version specifies unsupported version",
			},
			{
				name: "ref_not_found",
				opts: UpdateOptions{
					Dir:  root,
					Deps: []string{"example.com/a"},
					Ref:  "does-not-exist",
					gitCommand: func(context.Context, string, ...string) (string, error) {
						return "", nil
					},
				},
				wantErr: `ref "does-not-exist" not found`,
			},
			{
				name: "ambiguous_ref",
				opts: UpdateOptions{
					Dir:  root,
					Deps: []string{"example.com/a"},
					Ref:  "v1",
					gitCommand: func(context.Context, string, ...string) (string, error) {
						return oldSHA + "\trefs/heads/v1\n" + newSHA + "\trefs/tags/v1\n", nil
					},
				},
				wantErr: `ambiguous ref "v1"`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := Update(t.Context(), &tc.opts)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got err %s, want substring %q", err, tc.wantErr)
				}
			})
		}
	})
}
