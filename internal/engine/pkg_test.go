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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestMain(m *testing.M) {
	// Prevent tests from fetching remote packages over the network or
	// reading/polluting the host's shac package cache.
	if err := os.Setenv("GIT_ALLOW_PROTOCOL", "file"); err != nil {
		panic(err)
	}
	cacheDir, err := os.MkdirTemp("", "shac-test-cache-*")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("SHAC_CACHE_DIR", cacheDir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.RemoveAll(cacheDir)
	os.Exit(code)
}

func copyTree(t *testing.T, dstDir, srcDir string, renamings map[string]string) {
	t.Helper()
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		if newName, ok := renamings[rel]; ok {
			rel = newName
		}
		dest := filepath.Join(dstDir, rel)
		fi, err := os.Stat(path)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		return os.WriteFile(dest, b, fi.Mode())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPackageManager(t *testing.T) {
	t.Parallel()
	const (
		sha1 = "0123456789abcdef0123456789abcdef01234567"
		sha2 = "abcdef0123456789abcdef0123456789abcdef01"
	)
	root := t.TempDir()
	var cmds []string
	var lastCheckedOut string
	p := packageManager{
		root: root,
		gitCommand: func(ctx context.Context, d string, args ...string) (string, error) {
			if !strings.HasPrefix(d, root) {
				t.Errorf("%s doesn't have prefix %s", d, root)
			}
			// Normalize the random staging directory basename for deterministic assertions.
			rel := strings.ReplaceAll(d[len(root):], "\\", "/")
			if idx := strings.Index(rel, "/.tmp-"); idx != -1 {
				rel = rel[:idx] + "/.tmp"
			}
			cmds = append(cmds, fmt.Sprintf("%s %s", rel, strings.Join(args, " ")))
			if len(args) == 3 && args[0] == "checkout" && args[1] == "--detach" {
				lastCheckedOut = args[2]
			}
			if len(args) == 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
				return lastCheckedOut + "\n", nil
			}
			return "", nil
		},
		pkgConcurrency: 1,
	}
	doc := Document{
		Requirements: &Requirements{
			Direct: []*Dependency{
				{
					Url:     "example.com/foo",
					Version: sha1,
				},
			},
			Indirect: []*Dependency{
				{
					Url:     "example.com/bar",
					Version: sha2,
				},
			},
		},
	}

	if _, err := p.retrievePackages(t.Context(), root, &doc); err != nil {
		t.Fatalf("first retrievePackages failed: %s", err)
	}
	want := []string{
		"/example.com/foo/.tmp init",
		"/example.com/foo/.tmp fetch --depth=1 https://example.com/foo " + sha1,
		"/example.com/foo/.tmp checkout --detach " + sha1,
		"/example.com/foo/.tmp rev-parse HEAD",
		"/example.com/bar/.tmp init",
		"/example.com/bar/.tmp fetch --depth=1 https://example.com/bar " + sha2,
		"/example.com/bar/.tmp checkout --detach " + sha2,
		"/example.com/bar/.tmp rev-parse HEAD",
	}
	if diff := cmp.Diff(want, cmds); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}

	// Second call must hit the persistent cache without invoking git at all.
	cmds = nil
	if _, err := p.retrievePackages(t.Context(), root, &doc); err != nil {
		t.Fatalf("cached retrievePackages failed: %s", err)
	}
	if len(cmds) != 0 {
		t.Fatalf("expected 0 git commands on cache hit, got: %v", cmds)
	}
}

func TestPackageManager_ShallowFetchFallback(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	root := t.TempDir()
	var cmds []string
	p := packageManager{
		root: root,
		gitCommand: func(ctx context.Context, d string, args ...string) (string, error) {
			cmds = append(cmds, strings.Join(args, " "))
			if len(args) >= 2 && args[0] == "fetch" && args[1] == "--depth=1" {
				return "", errors.New("server does not allow request for unadvertised object")
			}
			if len(args) == 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
				return sha + "\n", nil
			}
			return "", nil
		},
		pkgConcurrency: 1,
	}
	doc := Document{
		Requirements: &Requirements{
			Direct: []*Dependency{{Url: "example.com/bar", Version: sha}},
		},
	}

	if _, err := p.retrievePackages(t.Context(), root, &doc); err != nil {
		t.Fatalf("retrievePackages failed: %s", err)
	}
	want := []string{
		"init",
		"fetch --depth=1 https://example.com/bar " + sha,
		"fetch --tags https://example.com/bar +refs/heads/*:refs/remotes/origin/*",
		"checkout --detach " + sha,
		"rev-parse HEAD",
	}
	if diff := cmp.Diff(want, cmds); diff != "" {
		t.Fatalf("fallback git commands mismatch (-want +got):\n%s", diff)
	}
}

func TestPackageManager_HeadMismatch(t *testing.T) {
	t.Parallel()
	const (
		wantSHA = "0123456789abcdef0123456789abcdef01234567"
		gotSHA  = "fedcba9876543210fedcba9876543210fedcba98"
	)
	root := t.TempDir()
	p := packageManager{
		root: root,
		gitCommand: func(ctx context.Context, d string, args ...string) (string, error) {
			if len(args) == 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
				return gotSHA + "\n", nil
			}
			return "", nil
		},
		pkgConcurrency: 1,
	}
	doc := Document{
		Requirements: &Requirements{
			Direct: []*Dependency{{Url: "example.com/bar", Version: wantSHA}},
		},
	}

	_, err := p.retrievePackages(t.Context(), root, &doc)
	if err == nil || !strings.Contains(err.Error(), "checked out commit") {
		t.Fatalf("expected HEAD mismatch error, got: %s", err)
	}
	// A failed verification must not publish into the cache directory.
	cacheEntry := filepath.Join(root, "example.com", "bar", wantSHA)
	if _, statErr := os.Stat(cacheEntry); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("expected no cache entry at %s, got stat err: %s", cacheEntry, statErr)
	}
}

func TestPackageManager_CancelSkipsFallback(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	root := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	var cmds []string
	p := packageManager{
		root: root,
		gitCommand: func(ctx context.Context, d string, args ...string) (string, error) {
			cmds = append(cmds, strings.Join(args, " "))
			if len(args) >= 2 && args[0] == "fetch" && args[1] == "--depth=1" {
				cancel()
				return "", context.Canceled
			}
			return "", nil
		},
		pkgConcurrency: 1,
	}
	doc := Document{
		Requirements: &Requirements{
			Direct: []*Dependency{{Url: "example.com/bar", Version: sha}},
		},
	}

	if _, err := p.retrievePackages(ctx, root, &doc); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %s", err)
	}
	want := []string{
		"init",
		"fetch --depth=1 https://example.com/bar " + sha,
	}
	if diff := cmp.Diff(want, cmds); diff != "" {
		t.Fatalf("commands mismatch (-want +got):\n%s", diff)
	}
}

func TestPackageManager_ConcurrentPublishRace(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	root := t.TempDir()
	cacheEntry := filepath.Join(root, "example.com", "bar", sha)
	p := packageManager{
		root: root,
		gitCommand: func(ctx context.Context, d string, args ...string) (string, error) {
			if len(args) == 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
				// Simulate another process publishing the immutable cache entry
				// right before ensureGitPkg renames stageDir into place.
				if err := os.MkdirAll(cacheEntry, 0o700); err != nil {
					return "", err
				}
				if err := os.WriteFile(filepath.Join(cacheEntry, "api.star"), []byte("WINNER = True\n"), 0o600); err != nil {
					return "", err
				}
				return sha + "\n", nil
			}
			return "", nil
		},
		pkgConcurrency: 1,
	}
	doc := Document{
		Requirements: &Requirements{
			Direct: []*Dependency{{Url: "example.com/bar", Version: sha}},
		},
	}

	pkgs, err := p.retrievePackages(t.Context(), root, &doc)
	if err != nil {
		t.Fatalf("retrievePackages failed on concurrent publish race: %s", err)
	}
	got, err := fs.ReadFile(pkgs["example.com/bar"], "api.star")
	if err != nil {
		t.Fatalf("failed reading published package: %s", err)
	}
	if diff := cmp.Diff("WINNER = True\n", string(got)); diff != "" {
		t.Fatalf("content mismatch (-want +got):\n%s", diff)
	}
}

func TestResolvePkgCacheDir(t *testing.T) {
	// Not parallel because this test modifies SHAC_CACHE_DIR.
	fallback := t.TempDir()

	override := filepath.Join(t.TempDir(), "custom-cache")
	got, err := resolvePkgCacheDir(override, fallback)
	if err != nil {
		t.Fatalf("resolvePkgCacheDir(override) failed: %s", err)
	}
	if got != override {
		t.Fatalf("got %q, want %q", got, override)
	}

	// An unwritable/non-directory explicit override must error rather than
	// silently falling back.
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolvePkgCacheDir(filepath.Join(blockingFile, "sub"), fallback); err == nil {
		t.Fatal("expected error for invalid explicit override")
	}

	envRoot := filepath.Join(t.TempDir(), "env-cache")
	t.Setenv("SHAC_CACHE_DIR", envRoot)
	got, err = resolvePkgCacheDir("", fallback)
	if err != nil {
		t.Fatalf("resolvePkgCacheDir(SHAC_CACHE_DIR) failed: %s", err)
	}
	if want := filepath.Join(envRoot, "pkgs"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	t.Setenv("SHAC_CACHE_DIR", filepath.Join(blockingFile, "sub"))
	if _, err := resolvePkgCacheDir("", fallback); err == nil {
		t.Fatal("expected error for invalid SHAC_CACHE_DIR")
	}

	// Default os.UserCacheDir() lookup and fallback when unavailable.
	if runtime.GOOS == "linux" {
		t.Setenv("SHAC_CACHE_DIR", "")
		xdg := filepath.Join(t.TempDir(), "xdg-cache")
		t.Setenv("XDG_CACHE_HOME", xdg)
		got, err = resolvePkgCacheDir("", fallback)
		if err != nil {
			t.Fatalf("resolvePkgCacheDir(XDG_CACHE_HOME) failed: %s", err)
		}
		if want := filepath.Join(xdg, "shac", "pkgs"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}

		t.Setenv("XDG_CACHE_HOME", filepath.Join(blockingFile, "sub"))
		got, err = resolvePkgCacheDir("", fallback)
		if err != nil {
			t.Fatalf("resolvePkgCacheDir(fallback) failed: %s", err)
		}
		if got != fallback {
			t.Fatalf("got %q, want fallback %q", got, fallback)
		}
	}
}

func TestPackageManager_Err(t *testing.T) {
	doc := Document{}
	d := t.TempDir()
	p := newPackageManager("foo")
	if _, err := p.retrievePackages(t.Context(), d, &doc); err == nil {
		t.Fatal("expected error; path is not absolute")
	}
	p = newPackageManager(filepath.Join(d, "non_existent"))
	if _, err := p.retrievePackages(t.Context(), d, &doc); err == nil {
		t.Fatal("expected error")
	}
	p = newPackageManager(d)
	if _, err := p.retrievePackages(t.Context(), "foo", &doc); err == nil {
		t.Fatal("expected error; path is not absolute")
	}
	if _, err := p.retrievePackages(t.Context(), filepath.Join(d, "non_existent"), &doc); err == nil {
		t.Fatal("expected error")
	}
}

func TestRun_RemotePackageEndToEnd(t *testing.T) {
	// Not parallel because this test sets GIT_CONFIG_* env vars to rewrite
	// https://example.com/foo to a local temporary git repository.
	depRepo := resolvedTempDir(t)
	initGit(t, depRepo)
	writeFile(t, depRepo, "api.star", "GREETING = 'hello from dep'\n")
	runGit(t, depRepo, "add", ".")
	runGit(t, depRepo, "commit", "-m", "initial")
	depSHA := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "HEAD"))

	// Isolate from host gitconfig while still exercising gitReal's preservation
	// of GIT_CONFIG_COUNT/KEY_0/VALUE_0.
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	t.Setenv("GIT_CONFIG_SYSTEM", "")
	t.Setenv("GIT_CONFIG_NOGLOBAL", "true")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "true")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+depRepo+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://example.com/foo")

	projectDir := resolvedTempDir(t)
	cacheDir := resolvedTempDir(t)
	writeFile(t, projectDir, "shac.textproto",
		"requirements {",
		"  direct {",
		"    url: \"example.com/foo\"",
		"    alias: \"foo\"",
		"    version: \""+depSHA+"\"",
		"  }",
		"}",
	)
	writeFile(t, projectDir, "shac.star",
		"load(\"@foo\", \"GREETING\")",
		"print(GREETING)",
	)

	r := reportPrint{t: t}
	if err := Run(t.Context(), &Options{Report: &r, Dir: projectDir, cacheDir: cacheDir}); err != nil {
		t.Fatalf("Run failed: %s", err)
	}
	if diff := cmp.Diff("[//shac.star:2] hello from dep\n", r.b.String()); diff != "" {
		t.Fatalf("output mismatch (-want +got):\n%s", diff)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "example.com", "foo", depSHA, ".git")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected .git to be stripped from cached checkout, stat err: %s", err)
	}

	// Verify checking out a non-tip commit SHA on a non-default branch works.
	runGit(t, depRepo, "checkout", "-b", "other-branch")
	writeFile(t, depRepo, "api.star", "GREETING = 'hello from other branch'\n")
	runGit(t, depRepo, "add", ".")
	runGit(t, depRepo, "commit", "-m", "other branch commit")
	branchSHA := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "HEAD"))
	writeFile(t, depRepo, "api.star", "GREETING = 'hello from newer tip'\n")
	runGit(t, depRepo, "add", ".")
	runGit(t, depRepo, "commit", "-m", "newer commit on other branch")
	runGit(t, depRepo, "checkout", "-")
	writeFile(t, projectDir, "shac.textproto",
		"requirements {",
		"  direct {",
		"    url: \"example.com/foo\"",
		"    alias: \"foo\"",
		"    version: \""+branchSHA+"\"",
		"  }",
		"}",
	)
	// Also verify caller-inherited GIT_DIR/GIT_WORK_TREE (e.g. from git hooks)
	// cannot redirect package fetching onto an unrelated repository.
	callerRepo := resolvedTempDir(t)
	initGit(t, callerRepo)
	writeFile(t, callerRepo, "keep.txt", "caller content\n")
	runGit(t, callerRepo, "add", ".")
	runGit(t, callerRepo, "commit", "-m", "caller commit")
	callerHeadBefore := strings.TrimSpace(runGit(t, callerRepo, "rev-parse", "HEAD"))

	t.Run("caller_git_env", func(t *testing.T) {
		t.Setenv("GIT_DIR", filepath.Join(callerRepo, ".git"))
		t.Setenv("GIT_WORK_TREE", callerRepo)
		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: projectDir, cacheDir: cacheDir}); err != nil {
			t.Fatalf("Run(other branch SHA) failed: %s", err)
		}
		if diff := cmp.Diff("[//shac.star:2] hello from other branch\n", r.b.String()); diff != "" {
			t.Fatalf("other branch output mismatch (-want +got):\n%s", diff)
		}
	})
	if callerHeadAfter := strings.TrimSpace(runGit(t, callerRepo, "rev-parse", "HEAD")); callerHeadAfter != callerHeadBefore {
		t.Fatalf("caller repo HEAD changed from %s to %s", callerHeadBefore, callerHeadAfter)
	}
	if status := strings.TrimSpace(runGit(t, callerRepo, "status", "--porcelain")); status != "" {
		t.Fatalf("caller repo working tree was modified:\n%s", status)
	}

	// Force real git through the full-branch fallback fetch by disabling
	// protocol v2 when fetching an unadvertised non-tip commit SHA.
	t.Run("fallback_protocol_v0", func(t *testing.T) {
		fallbackCache := resolvedTempDir(t)
		t.Setenv("GIT_CONFIG_COUNT", "2")
		t.Setenv("GIT_CONFIG_KEY_1", "protocol.version")
		t.Setenv("GIT_CONFIG_VALUE_1", "0")
		r := reportPrint{t: t}
		if err := Run(t.Context(), &Options{Report: &r, Dir: projectDir, cacheDir: fallbackCache}); err != nil {
			t.Fatalf("Run(protocol.version=0 fallback) failed: %s", err)
		}
		if diff := cmp.Diff("[//shac.star:2] hello from other branch\n", r.b.String()); diff != "" {
			t.Fatalf("fallback output mismatch (-want +got):\n%s", diff)
		}
	})

	// Verify a spoofed branch named like a 40-char commit SHA is rejected and
	// does not publish a cache entry.
	const spoofedSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	runGit(t, depRepo, "branch", spoofedSHA)
	writeFile(t, projectDir, "shac.textproto",
		"requirements {",
		"  direct {",
		"    url: \"example.com/foo\"",
		"    alias: \"foo\"",
		"    version: \""+spoofedSHA+"\"",
		"  }",
		"}",
	)
	if err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: projectDir, cacheDir: cacheDir}); err == nil {
		t.Fatal("expected spoofed branch name matching commit SHA syntax to fail")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "example.com", "foo", spoofedSHA)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected no cache entry for spoofedSHA, stat err: %s", err)
	}

	// Verify pinning an annotated tag's object SHA fails the rev-parse HEAD
	// verification against real git and publishes no cache entry.
	runGit(t, depRepo, "tag", "-a", "v1", "-m", "annotated tag")
	tagObjSHA := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "v1"))
	writeFile(t, projectDir, "shac.textproto",
		"requirements {",
		"  direct {",
		"    url: \"example.com/foo\"",
		"    alias: \"foo\"",
		"    version: \""+tagObjSHA+"\"",
		"  }",
		"}",
	)
	if err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: projectDir, cacheDir: cacheDir}); err == nil || !strings.Contains(err.Error(), "checked out commit") {
		t.Fatalf("expected checked out commit mismatch for annotated tag OID, got: %s", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "example.com", "foo", tagObjSHA)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected no cache entry for tagObjSHA, stat err: %s", err)
	}

	// Remove the upstream repository; Run must succeed offline from cacheDir.
	writeFile(t, projectDir, "shac.textproto",
		"requirements {",
		"  direct {",
		"    url: \"example.com/foo\"",
		"    alias: \"foo\"",
		"    version: \""+branchSHA+"\"",
		"  }",
		"}",
	)
	if err := os.RemoveAll(depRepo); err != nil {
		t.Fatalf("failed removing depRepo: %s", err)
	}
	r = reportPrint{t: t}
	if err := Run(t.Context(), &Options{Report: &r, Dir: projectDir, cacheDir: cacheDir}); err != nil {
		t.Fatalf("cached Run failed after removing upstream repo: %s", err)
	}
	if diff := cmp.Diff("[//shac.star:2] hello from other branch\n", r.b.String()); diff != "" {
		t.Fatalf("cached output mismatch (-want +got):\n%s", diff)
	}
}

func TestRun_VendoredPackage(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	copyTree(t, dir, "testdata/vendored", nil)

	// Vendored deps load without specifying version.
	testStarlarkPrint(t, dir, "shac.star", false, false, "[//shac.star:17] True\n")

	// Specifying a valid commit SHA version with vendor_path is also allowed.
	writeFile(t, dir, "shac.textproto",
		"min_shac_version: \"0.0.0\"",
		"vendor_path: \"vendor\"",
		"requirements {",
		"  direct {",
		"    url: \"example.com/foo\"",
		"    version: \"0123456789abcdef0123456789abcdef01234567\"",
		"  }",
		"}",
	)
	testStarlarkPrint(t, dir, "shac.star", false, false, "[//shac.star:17] True\n")
}

func TestRun_LocalPathPackage(t *testing.T) {
	t.Parallel()
	// Place a shared package outside a nested subrepo, mirroring
	// vendor/google loading ../../third_party/shac-project/generic-checks/src.
	t.Run("root_and_parent_traversal", func(t *testing.T) {
		t.Parallel()
		parent := t.TempDir()
		writeFile(t, parent, "third_party/pkg/src/api.star",
			"load(\"./helper.star\", \"VAL\")",
			"GREETING = \"hello \" + VAL",
		)
		writeFile(t, parent, "third_party/pkg/src/helper.star",
			"VAL = \"world\"",
		)
		writeFile(t, parent, "shac.textproto",
			"requirements {",
			"  direct {",
			"    url: \"example.com/pkg\"",
			"    alias: \"pkg\"",
			"    local_path: \"third_party/pkg/src\"",
			"  }",
			"}",
		)
		writeFile(t, parent, "shac.star",
			"load(\"@pkg//api.star\", \"GREETING\")",
			"load(\"@example.com/pkg//helper.star\", \"VAL\")",
			"print(GREETING + \":\" + VAL)",
		)
		testStarlarkPrint(t, parent, "shac.star", false, false, "[//shac.star:3] hello world:world\n")

		subrepo := filepath.Join(parent, "vendor", "sub")
		if err := os.MkdirAll(subrepo, 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, subrepo, "shac.textproto",
			"requirements {",
			"  direct {",
			"    url: \"example.com/pkg\"",
			"    alias: \"pkg\"",
			"    local_path: \"../../third_party/pkg/src\"",
			"  }",
			"}",
		)
		writeFile(t, subrepo, "shac.star",
			"load(\"@pkg//api.star\", \"GREETING\")",
			"print(GREETING)",
		)
		testStarlarkPrint(t, subrepo, "shac.star", false, false, "[//shac.star:2] hello world\n")
	})

	t.Run("overrides_vendor_path", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeFile(t, dir, "third_party/pkg/src/api.star", "GREETING = \"from_local_path\"")
		writeFile(t, dir, "vendor/example.com/pkg/api.star", "GREETING = \"from_vendor\"")
		writeFile(t, dir, "vendor/example.com/other/api.star", "OTHER = \"from_vendor\"")
		writeFile(t, dir, "shac.textproto",
			"vendor_path: \"vendor\"",
			"requirements {",
			"  direct {",
			"    url: \"example.com/pkg\"",
			"    alias: \"pkg\"",
			"    local_path: \"third_party/pkg/src\"",
			"  }",
			"  direct {",
			"    url: \"example.com/other\"",
			"    alias: \"other\"",
			"  }",
			"}",
		)
		writeFile(t, dir, "shac.star",
			"load(\"@pkg//api.star\", \"GREETING\")",
			"load(\"@other//api.star\", \"OTHER\")",
			"print(GREETING + \":\" + OTHER)",
		)
		testStarlarkPrint(t, dir, "shac.star", false, false, "[//shac.star:3] from_local_path:from_vendor\n")
	})

	t.Run("missing_local_path", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		writeFile(t, dir, "shac.textproto",
			"requirements {",
			"  direct {",
			"    url: \"example.com/missing\"",
			"    alias: \"missing\"",
			"    local_path: \"does/not/exist\"",
			"  }",
			"}",
		)
		writeFile(t, dir, "shac.star", "")
		if err := Run(t.Context(), &Options{Report: &reportNoPrint{t: t}, Dir: dir}); err == nil || !strings.Contains(err.Error(), "local_path for example.com/missing") {
			t.Fatalf("expected missing local_path error, got: %s", err)
		}
	})

	t.Run("mixed_local_path_and_remote", func(t *testing.T) {
		t.Parallel()
		const sha = "0123456789abcdef0123456789abcdef01234567"
		root := t.TempDir()
		cacheRoot := t.TempDir()
		writeFile(t, root, "local_dep/api.star", "LOCAL = 1")
		var fetched []string
		p := packageManager{
			root: cacheRoot,
			gitCommand: func(ctx context.Context, d string, args ...string) (string, error) {
				if len(args) >= 3 && args[0] == "fetch" {
					fetched = append(fetched, args[2])
				}
				if len(args) == 2 && args[0] == "rev-parse" && args[1] == "HEAD" {
					return sha + "\n", nil
				}
				return "", nil
			},
			pkgConcurrency: 1,
		}
		doc := Document{
			Requirements: &Requirements{
				Direct: []*Dependency{
					{
						Url:       "example.com/local",
						Alias:     "local",
						Version:   sha,
						LocalPath: "local_dep",
					},
					{
						Url:     "example.com/remote",
						Alias:   "remote",
						Version: sha,
					},
				},
			},
		}
		if !hasRemoteDeps(&doc) {
			t.Fatal("expected hasRemoteDeps to be true for mixed local_path and remote deps")
		}
		pkgs, err := p.retrievePackages(t.Context(), root, &doc)
		if err != nil {
			t.Fatalf("retrievePackages failed: %s", err)
		}
		if diff := cmp.Diff([]string{"https://example.com/remote"}, fetched); diff != "" {
			t.Fatalf("unexpected remote fetches (-want +got):\n%s", diff)
		}
		if pkgs["local"] == nil || pkgs["remote"] == nil {
			t.Fatalf("expected both local and remote packages to be populated, got keys: %v", pkgs)
		}
	})

	t.Run("skips_cache_dir_for_local_only", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "local_dep/api.star", "LOCAL = 1")
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blockingFile, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		doc := Document{
			Requirements: &Requirements{
				Direct: []*Dependency{
					{
						Url:       "example.com/local",
						Alias:     "local",
						LocalPath: "local_dep",
					},
				},
			},
		}
		if hasRemoteDeps(&doc) {
			t.Fatal("expected hasRemoteDeps to be false for local_path-only deps")
		}
		pkgs, err := retrievePackagesForRoot(t.Context(), root, filepath.Join(blockingFile, "sub"), t.TempDir(), &doc)
		if err != nil {
			t.Fatalf("retrievePackagesForRoot should skip cache dir for local_path-only deps, got: %s", err)
		}
		if pkgs["local"] == nil {
			t.Fatalf("expected local package to be populated, got keys: %v", pkgs)
		}
	})
}
