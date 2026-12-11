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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"go.fuchsia.dev/shac-project/shac/internal/execsupport"
	"golang.org/x/sync/errgroup"
)

func ensureCacheDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", err
	}
	return abs, nil
}

// resolvePkgCacheDir returns the package cache directory. Explicit overrides
// (override or $SHAC_CACHE_DIR) fail fast if they cannot be created; only the
// default os.UserCacheDir() lookup falls back to fallback when unavailable.
func resolvePkgCacheDir(override, fallback string) (string, error) {
	if override != "" {
		abs, err := ensureCacheDir(override)
		if err != nil {
			return "", fmt.Errorf("cache dir %q: %w", override, err)
		}
		return abs, nil
	}
	if env := os.Getenv("SHAC_CACHE_DIR"); env != "" {
		abs, err := ensureCacheDir(filepath.Join(env, "pkgs"))
		if err != nil {
			return "", fmt.Errorf("SHAC_CACHE_DIR %q: %w", env, err)
		}
		return abs, nil
	}
	if userCache, err := os.UserCacheDir(); err == nil {
		if dir, err := ensureCacheDir(filepath.Join(userCache, "shac", "pkgs")); err == nil {
			return dir, nil
		}
	}
	return fallback, nil
}

func (doc *Document) allDependencies() []*Dependency {
	if doc.Requirements == nil {
		return nil
	}
	deps := make([]*Dependency, 0, len(doc.Requirements.Direct)+len(doc.Requirements.Indirect))
	deps = append(deps, doc.Requirements.Direct...)
	deps = append(deps, doc.Requirements.Indirect...)
	return deps
}

func hasRemoteDeps(doc *Document) bool {
	if doc.VendorPath != "" {
		return false
	}
	for _, d := range doc.allDependencies() {
		if d.LocalPath == "" {
			return true
		}
	}
	return false
}

func resolveLocalDep(root, vendorPath string, d *Dependency) (fs.FS, bool, error) {
	if d.LocalPath != "" {
		dir := filepath.Join(root, filepath.FromSlash(d.LocalPath))
		if err := isDir(dir); err != nil {
			return nil, true, fmt.Errorf("local_path for %s: %w", d.Url, err)
		}
		return os.DirFS(dir), true, nil
	}
	if vendorPath != "" {
		vendorRoot := filepath.Join(root, filepath.FromSlash(vendorPath))
		dir := filepath.Join(vendorRoot, filepath.FromSlash(d.Url))
		rel, err := filepath.Rel(vendorRoot, dir)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, true, fmt.Errorf("vendored path for %s escapes vendor_path", d.Url)
		}
		if err := isDir(dir); err != nil {
			return nil, true, fmt.Errorf("vendored %w", err)
		}
		return os.DirFS(dir), true, nil
	}
	return nil, false, nil
}

func retrievePackagesForRoot(ctx context.Context, root, cacheDir, tmpdir string, doc *Document) (map[string]fs.FS, error) {
	if len(doc.allDependencies()) == 0 {
		return map[string]fs.FS{"__main__": os.DirFS(root)}, nil
	}
	pkgCache := tmpdir
	if hasRemoteDeps(doc) {
		var err error
		pkgCache, err = resolvePkgCacheDir(cacheDir, tmpdir)
		if err != nil {
			return nil, err
		}
	}
	return newPackageManager(pkgCache).retrievePackages(ctx, root, doc)
}

type lazyPkgEntry struct {
	dep  *Dependency
	once sync.Once
	fsys fs.FS
	err  error
}

// newLazyPackageLoader returns a loadPackage callback that resolves declared
// external packages on first load() instead of eagerly at startup. This lets
// `shac test` run in minimal checkouts (or offline) when a test file does not
// load a declared dependency.
func newLazyPackageLoader(root, cacheDir, tmpdir string, doc *Document) func(ctx context.Context, pkg string) (fs.FS, error) {
	deps := doc.allDependencies()
	if len(deps) == 0 {
		return nil
	}
	byName := make(map[string]*lazyPkgEntry, len(deps)*2)
	for _, d := range deps {
		entry := &lazyPkgEntry{dep: d}
		byName[d.Url] = entry
		if d.Alias != "" {
			byName[d.Alias] = entry
		}
	}
	getMgr := sync.OnceValues(func() (*packageManager, error) {
		pkgCache, err := resolvePkgCacheDir(cacheDir, tmpdir)
		if err != nil {
			return nil, err
		}
		return newPackageManager(pkgCache), nil
	})
	return func(ctx context.Context, pkg string) (fs.FS, error) {
		entry := byName[pkg]
		if entry == nil {
			return nil, nil
		}
		entry.once.Do(func() {
			fsys, isLocal, err := resolveLocalDep(root, doc.VendorPath, entry.dep)
			if !isLocal {
				var pm *packageManager
				pm, err = getMgr()
				if err == nil {
					fsys, err = pm.ensureGitPkg(ctx, entry.dep.Url, entry.dep.Version)
					if err != nil {
						err = fmt.Errorf("%s couldn't be fetched: %w", entry.dep.Url, err)
					}
				}
			}
			entry.fsys = fsys
			entry.err = err
		})
		return entry.fsys, entry.err
	}
}

func newPackageManager(cacheRoot string) *packageManager {
	return &packageManager{
		root: cacheRoot,
		// Overridden in unit testing.
		gitCommand:     gitReal,
		pkgConcurrency: 8,
	}
}

// packageManager manages Starlark package dependencies, fetching remote
// repositories pinned by commit SHA into a persistent cache.
type packageManager struct {
	// root is the directory where remote dependencies are cached.
	root           string
	gitCommand     func(ctx context.Context, d string, args ...string) (string, error)
	pkgConcurrency int
}

// retrievePackages retrieves all packages declared in doc in parallel, up to
// pkgConcurrency threads.
func (p *packageManager) retrievePackages(ctx context.Context, root string, doc *Document) (map[string]fs.FS, error) {
	if !filepath.IsAbs(p.root) {
		return nil, fmt.Errorf("path %s is not absolute", p.root)
	}
	if err := isDir(p.root); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) {
		return nil, fmt.Errorf("path %s is not absolute", root)
	}
	if err := isDir(root); err != nil {
		return nil, err
	}
	mu := sync.Mutex{}
	packages := map[string]fs.FS{"__main__": os.DirFS(root)}
	deps := doc.allDependencies()
	if len(deps) == 0 {
		return packages, nil
	}

	var remoteDeps []*Dependency
	for _, d := range deps {
		f, isLocal, err := resolveLocalDep(root, doc.VendorPath, d)
		if err != nil {
			return nil, err
		}
		if isLocal {
			packages[d.Url] = f
			if d.Alias != "" {
				packages[d.Alias] = f
			}
			continue
		}
		remoteDeps = append(remoteDeps, d)
	}
	if len(remoteDeps) == 0 {
		return packages, nil
	}

	eg, ctx := errgroup.WithContext(ctx)
	eg.SetLimit(p.pkgConcurrency)
	for _, d := range remoteDeps {
		eg.Go(func() error {
			f, err := p.ensureGitPkg(ctx, d.Url, d.Version)
			if err != nil {
				return fmt.Errorf("%s couldn't be fetched: %w", d.Url, err)
			}
			mu.Lock()
			packages[d.Url] = f
			if d.Alias != "" {
				packages[d.Alias] = f
			}
			mu.Unlock()
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	return packages, nil
}

// pkgCacheDir returns the cache directory for a package at a specific
// (url, commitSHA). Because commit SHAs are immutable, published cache entries
// are never overwritten or deleted while other processes may be reading them.
func (p *packageManager) pkgCacheDir(url, version string) (string, error) {
	if err := validateVersion(version); err != nil {
		return "", err
	}
	depdir := filepath.Join(p.root, filepath.FromSlash(url), version)
	rel, err := filepath.Rel(p.root, depdir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("cache path for %s escapes cache root", url)
	}
	return depdir, nil
}

// ensureGitPkg returns an fs.FS for the dependency at commit SHA version,
// fetching from its git remote into the persistent cache on a miss.
func (p *packageManager) ensureGitPkg(ctx context.Context, url, version string) (fs.FS, error) {
	fullURL, err := cleanURL(url)
	if err != nil {
		return nil, err
	}
	depdir, err := p.pkgCacheDir(url, version)
	if err != nil {
		return nil, err
	}
	if isDir(depdir) == nil {
		return os.DirFS(depdir), nil
	}

	// Stage into a sibling temp directory under the package directory so the
	// final rename into depdir stays on the same filesystem and is atomic.
	pkgParent := filepath.Dir(depdir)
	if err = os.MkdirAll(pkgParent, 0o700); err != nil {
		return nil, err
	}
	stageDir, err := os.MkdirTemp(pkgParent, ".tmp-*")
	if err != nil {
		return nil, err
	}
	defer removeAll(stageDir)

	if err = p.fetchGitInto(ctx, stageDir, fullURL, version); err != nil {
		return nil, err
	}
	// Drop .git before caching; the cached tree is read-only Starlark sources
	// and is never passed to git again.
	if err = removeAll(filepath.Join(stageDir, ".git")); err != nil {
		return nil, fmt.Errorf("failed removing .git before caching: %w", err)
	}

	if renameErr := os.Rename(stageDir, depdir); renameErr != nil {
		// Another process may have already published this immutable commit SHA.
		if isDir(depdir) == nil {
			return os.DirFS(depdir), nil
		}
		return nil, fmt.Errorf("failed publishing cache entry %s: %w", depdir, renameErr)
	}
	return os.DirFS(depdir), nil
}

func (p *packageManager) fetchGitInto(ctx context.Context, dir, fullURL, version string) error {
	if _, err := p.gitCommand(ctx, dir, "init"); err != nil {
		return err
	}
	if _, err := p.gitCommand(ctx, dir, "fetch", "--depth=1", fullURL, version); err != nil {
		if ctx.Err() != nil {
			return err
		}
		// Some git servers reject fetching an arbitrary commit SHA with
		// --depth=1; fall back to fetching all branches and tags without
		// relying on localized stderr text.
		if _, fallbackErr := p.gitCommand(ctx, dir, "fetch", "--tags", fullURL, "+refs/heads/*:refs/remotes/origin/*"); fallbackErr != nil {
			return fmt.Errorf("shallow fetch failed (%w); fallback fetch failed: %w", err, fallbackErr)
		}
	}
	if _, err := p.gitCommand(ctx, dir, "checkout", "--detach", version); err != nil {
		return err
	}
	out, err := p.gitCommand(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(out); got != version {
		return fmt.Errorf("checked out commit %q, expected %q", got, version)
	}
	return nil
}

// removeAll removes path, clearing read-only permissions (e.g. git packfiles
// on Windows) if an initial os.RemoveAll fails.
func removeAll(path string) error {
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	r, openErr := os.OpenRoot(path)
	if openErr != nil {
		return err
	}
	defer r.Close()
	_ = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || p == "." {
			return nil
		}
		if d.IsDir() {
			// #nosec G302 -- directory requires execute permission to traverse and unlink entries.
			_ = r.Chmod(p, 0o700)
		} else if d.Type().IsRegular() {
			_ = r.Chmod(p, 0o600)
		}
		return nil
	})
	_ = r.Close()
	return os.RemoveAll(path)
}

// gitReal runs git for package fetching.
//
// Unlike runtime_ctx_scm.go operations, this preserves the user's git config
// and auth environment (GIT_CONFIG_*, HOME, SSH_AUTH_SOCK) so URL rewrites and
// credential helpers work, while overriding side-effecting config keys,
// stripping repo-scoping GIT_* variables so git hooks cannot redirect package
// fetches onto the caller's repository, and setting GIT_TERMINAL_PROMPT=0 so
// headless runs never hang waiting on a tty.
func gitReal(ctx context.Context, d string, args ...string) (string, error) {
	fullArgs := append([]string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "init.templateDir=",
		"-c", "core.fsmonitor=false",
		"-c", "gc.auto=0",
		"-c", "maintenance.auto=false",
		"-c", "init.defaultObjectFormat=sha1",
	}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	cmd.Dir = d
	cmd.Env = gitFetchEnv(os.Environ())
	stdout := buffers.get()
	stderr := buffers.get()
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := execsupport.Run(ctx, cmd)
	outStr := stdout.String()
	errStr := stderr.String()
	buffers.push(stdout)
	buffers.push(stderr)
	if err != nil {
		combined := strings.TrimSpace(outStr + "\n" + errStr)
		return "", fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, combined)
	}
	return outStr, nil
}

// gitFetchEnv filters out repository-scoping and init-affecting GIT_*
// variables inherited from callers such as git hooks, while preserving config
// and auth variables.
func gitFetchEnv(environ []string) []string {
	filtered := make([]string, 0, len(environ)+1)
	for _, kv := range environ {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "GIT_DIR",
			"GIT_WORK_TREE",
			"GIT_INDEX_FILE",
			"GIT_OBJECT_DIRECTORY",
			"GIT_ALTERNATE_OBJECT_DIRECTORIES",
			"GIT_COMMON_DIR",
			"GIT_PREFIX",
			"GIT_SUPER_PREFIX",
			"GIT_QUARANTINE_PATH",
			"GIT_DEFAULT_HASH",
			"GIT_TEMPLATE_DIR",
			"GIT_CONFIG",
			"GIT_GRAFT_FILE",
			"GIT_SHALLOW_FILE",
			"GIT_IMPLICIT_WORK_TREE",
			"GIT_NO_REPLACE_OBJECTS",
			"GIT_REPLACE_REF_BASE",
			"GIT_NAMESPACE":
			continue
		}
		filtered = append(filtered, kv)
	}
	return append(filtered, "GIT_TERMINAL_PROMPT=0")
}

// isDir returns an error if the path is not a directory.
func isDir(d string) error {
	s, err := os.Stat(d)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("path %s is missing", d)
	}
	if err != nil {
		return err
	}
	if !s.IsDir() {
		return fmt.Errorf("path %s is not a directory", d)
	}
	return nil
}
