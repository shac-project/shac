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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"go.starlark.net/starlark"
)

// TODO(maruel): Would eventually support other source controls. For now all
// the projects we care about are on git.

// commitRef represents a commit.
type commitRef struct {
	// hash is the commit hash. It is normally a hex encoded SHA-1 digest for git
	// and mercurial until they switch algorithm.
	hash string
	// reference, which can be a git tag, branch name or other human readable
	// reference as relevant to the SCM.
	ref string
}

type scmCommit struct {
	hash    string
	message string
	isMerge bool
}

func (c *scmCommit) getMetadata() starlark.Value {
	hash := c.hash
	// Make sure to update //doc/stdlib.star whenever this function is modified.
	val := toValue("commit", starlark.StringDict{
		"hash":     starlark.String(c.hash),
		"message":  starlark.String(c.message),
		"is_merge": starlark.Bool(c.isMerge),
		"changed_files": newBuiltin("changed_files", func(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var argglob starlark.Value
			var argincludeDeleted starlark.Bool
			var argincludeSymlinks starlark.Bool
			if err := starlark.UnpackArgs(name, args, kwargs,
				"glob??", &argglob,
				"include_deleted?", &argincludeDeleted,
				"include_symlinks?", &argincludeSymlinks,
			); err != nil {
				return nil, err
			}
			patterns, hasGlob, _, err := parseGlobPatterns(argglob)
			if err != nil {
				return nil, err
			}
			filter := fileFilter{
				includeDeleted:  bool(argincludeDeleted),
				includeSymlinks: bool(argincludeSymlinks),
			}
			files, err := s.scm.commitChangedFiles(ctx, hash, filter)
			if err != nil {
				return nil, err
			}
			if hasGlob {
				files = filterFilesByGlob(files, patterns)
			}
			return ctxScmFilesReturnValue(files), nil
		}),
		"read_file": newBuiltin("read_file", func(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var argfilepath starlark.String
			var argsize starlark.Int
			if err := starlark.UnpackArgs(name, args, kwargs,
				"filepath", &argfilepath,
				"size??", &argsize,
			); err != nil {
				return nil, err
			}
			size, ok := argsize.Int64()
			if !ok {
				return nil, fmt.Errorf("for parameter \"size\": %s is an invalid size", argsize)
			}
			relPath := string(argfilepath)
			if err := validateRelPath(relPath); err != nil {
				return nil, fmt.Errorf("for parameter \"filepath\": %s %w", argfilepath, err)
			}
			if relPath == "." {
				return nil, fmt.Errorf("for parameter \"filepath\": %s is a directory", argfilepath)
			}
			b, err := s.scm.commitReadFile(ctx, hash, relPath, size)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil, fmt.Errorf("for parameter \"filepath\": %s not found", argfilepath)
				}
				return nil, fmt.Errorf("for parameter \"filepath\": %s %w", argfilepath, err)
			}
			return starlark.Bytes(unsafeString(b)), nil
		}),
	})
	val.Freeze()
	return val
}

type file interface {
	// rootedpath is the path relative to the project root.
	rootedpath() string
	// relpath is the path relative to the directory of the shac.star file being
	// executed.
	relpath() string
	action() string
	getMetadata() starlark.Value
}

// fileImpl is one tracked file.
type fileImpl struct {
	// Immutable.
	// path is the relative path of the file, POSIX style.
	path string
	// action is one of "A", "M", etc.
	a string
	// src is the path the file was renamed or copied from, POSIX style, if
	// the action is "R" or "C".
	src string
	// commitHash, if non-empty, scopes diffs to this specific commit vs. its
	// parent. If uncommittedOnly is true, diffs are scoped to HEAD..working_tree.
	commitHash      string
	uncommittedOnly bool
	isSymlink       bool

	// Mutable. Lazy loaded.
	mu               sync.Mutex
	metadata         starlark.Value
	lines            starlark.Value
	linesErr         error
	changedOnlyLines starlark.Value
	changedOnlyErr   error
}

func (f *fileImpl) rootedpath() string {
	return f.path
}

func (f *fileImpl) relpath() string {
	return f.path
}

func (f *fileImpl) action() string {
	return f.a
}

// getMetadata lazy loads the metadata and caches it.
//
// It also lazy load the affected lines and caches them.
func (f *fileImpl) getMetadata() starlark.Value {
	f.mu.Lock()
	if f.metadata == nil {
		// Make sure to update //doc/stdlib.star whenever this function is modified.
		f.metadata = toValue("file", starlark.StringDict{
			"action": starlark.String(f.a),
			"affected_lines": newBuiltin("affected_lines", func(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				// Require changed_only to be passed by keyword, since a bare
				// boolean is unreadable at call sites.
				if len(args) > 0 {
					return nil, fmt.Errorf("%s: unexpected positional arguments", name)
				}
				var changedOnly starlark.Bool
				if err := starlark.UnpackArgs(name, args, kwargs, "changed_only?", &changedOnly); err != nil {
					return nil, err
				}
				return f.affectedLines(ctx, s, bool(changedOnly))
			}),
			"old_content": newBuiltin("old_content", func(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var argsize starlark.Int
				if err := starlark.UnpackArgs(name, args, kwargs, "size??", &argsize); err != nil {
					return nil, err
				}
				size, ok := argsize.Int64()
				if !ok {
					return nil, fmt.Errorf("for parameter \"size\": %s is an invalid size", argsize)
				}
				b, found, err := s.scm.oldContent(ctx, f, size)
				if err != nil {
					return nil, err
				}
				if !found {
					return starlark.None, nil
				}
				return starlark.Bytes(unsafeString(b)), nil
			}),
		})
		// Freeze the metadata immediately after creation while holding the
		// lock. This prevents data races later when builtinWrapper calls
		// Freeze() on dictionaries containing this shared struct instance from
		// concurrent checks. Starlark's Struct.Freeze() is not thread-safe for
		// concurrent calls on non-frozen objects.
		f.metadata.Freeze()
	}
	m := f.metadata
	f.mu.Unlock()
	return m
}

func (f *fileImpl) affectedLines(ctx context.Context, s *shacState, changedOnly bool) (starlark.Value, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	lines, err := &f.lines, &f.linesErr
	if changedOnly {
		lines, err = &f.changedOnlyLines, &f.changedOnlyErr
	}
	if *lines == nil && *err == nil {
		*lines, *err = s.scm.affectedLines(ctx, f, changedOnly)
	}
	return *lines, *err
}

// fileSubdirImpl is one tracked file reported as a subdirectory.
type fileSubdirImpl struct {
	file
	rel string
}

func (f *fileSubdirImpl) relpath() string {
	return f.rel
}

// fileFilter contains options for filtering files returned by SCM methods.
type fileFilter struct {
	includeDeleted  bool
	includeSymlinks bool
}

// scmCheckout is the generic interface for version controlled sources.
//
// Returned files must be sorted.
type scmCheckout interface {
	// affectedFiles returns the list of files that are modified or untracked
	// in the current checkout, relative to the comparison base.
	affectedFiles(ctx context.Context, filter fileFilter) ([]file, error)

	// allFiles returns all files in the checkout that shac cares about. It
	// should always return all files even when a specific file set is provided.
	allFiles(ctx context.Context, filter fileFilter) ([]file, error)

	// affectedLines returns a Starlark tuple of tuples representing the lines
	// in the file that checks should consider. If changedOnly is true, only lines
	// added or modified relative to upstream are returned, even with --all.
	affectedLines(ctx context.Context, f file, changedOnly bool) (starlark.Value, error)

	// oldContent returns the file's contents at the comparison base (following
	// renames/copies to their source path), truncated to maxSize bytes if
	// maxSize > 0. found is false if the file did not exist at the comparison
	// base.
	oldContent(ctx context.Context, f file, maxSize int64) (content []byte, found bool, err error)

	// commits returns commits in reverse chronological order. If
	// includeUncommitted is true and there are uncommitted changes in a git
	// repository, a synthetic commit with empty hash and message is prepended.
	commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error)

	// commitChangedFiles returns files changed in the specified commit (or
	// uncommitted changes relative to HEAD when hash is "").
	commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error)

	// commitReadFile returns the contents of relPath (relative to this SCM's
	// root) at the specified commit (or on disk when hash is ""), truncated to
	// maxSize bytes if maxSize > 0.
	commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error)
}

// filteredSCM is an scmCheckout that filters files based on a
// gitignore.Matcher, in support of the `ignore` field in shac.textproto.
type filteredSCM struct {
	matcher     gitignore.Matcher
	exemptPaths []string
	scm         scmCheckout
}

var _ overridesShacFileDirs = (*filteredSCM)(nil)

func (f *filteredSCM) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	files, err := f.scm.affectedFiles(ctx, filter)
	return f.filter(files), err
}

func (f *filteredSCM) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	files, err := f.scm.allFiles(ctx, filter)
	return f.filter(files), err
}

func (f *filteredSCM) affectedLines(ctx context.Context, fi file, changedOnly bool) (starlark.Value, error) {
	return f.scm.affectedLines(ctx, fi, changedOnly)
}

func (f *filteredSCM) oldContent(ctx context.Context, fi file, maxSize int64) ([]byte, bool, error) {
	return f.scm.oldContent(ctx, fi, maxSize)
}

func stripEmptyUncommittedCommit(ctx context.Context, scm scmCheckout, commits []scmCommit) ([]scmCommit, error) {
	if len(commits) == 0 || commits[0].hash != "" {
		return commits, nil
	}
	files, err := scm.commitChangedFiles(ctx, "", fileFilter{includeDeleted: true, includeSymlinks: true})
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return commits[1:], nil
	}
	return commits, nil
}

func (f *filteredSCM) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	commits, err := f.scm.commits(ctx, includeUncommitted)
	if err != nil {
		return nil, err
	}
	if includeUncommitted {
		return stripEmptyUncommittedCommit(ctx, f, commits)
	}
	return commits, nil
}

func (f *filteredSCM) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	files, err := f.scm.commitChangedFiles(ctx, hash, filter)
	// Per-commit inspection is independent of explicit CLI file arguments, so
	// do not consult f.exemptPaths here.
	return f.filterIgnored(files), err
}

func (f *filteredSCM) commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error) {
	return f.scm.commitReadFile(ctx, hash, relPath, maxSize)
}

func (f *filteredSCM) shacFileDirs(ctx context.Context, basename string) ([]string, error) {
	raw, err := shacFileDirs(ctx, f.scm, basename)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, d := range raw {
		if !f.isDirExempt(d) {
			if d != "" && f.matcher.Match(strings.Split(d, "/"), true) {
				continue
			}
			if f.matcher.Match(strings.Split(path.Join(d, basename), "/"), false) {
				continue
			}
		}
		dirs = append(dirs, d)
	}
	return dirs, nil
}

// isDirExempt reports whether directory d (relative to the root, POSIX style)
// is exempt from ignore patterns because an explicit CLI path argument is an
// ancestor of, equal to, or inside d.
func (f *filteredSCM) isDirExempt(d string) bool {
	if d == "" {
		return len(f.exemptPaths) > 0
	}
	for _, exempt := range f.exemptPaths {
		cleanExempt := strings.TrimSuffix(exempt, "/")
		isAncestor := strings.HasPrefix(cleanExempt, d+"/")
		isDescendant := isDirPath(exempt) && strings.HasPrefix(d, exempt)
		if cleanExempt == d || isAncestor || isDescendant {
			return true
		}
	}
	return false
}

// filter returns a new slice containing only files that do not match any of the
// ignore patterns.
func (f *filteredSCM) filter(files []file) []file {
	res := make([]file, 0, len(files))
	for _, fi := range files {
		p := fi.rootedpath()
		if matchesPathSpecs(f.exemptPaths, p) || !f.matcher.Match(strings.Split(p, "/"), false) {
			res = append(res, fi)
		}
	}
	return res
}

func (f *filteredSCM) filterIgnored(files []file) []file {
	res := make([]file, 0, len(files))
	for _, fi := range files {
		p := fi.rootedpath()
		if !f.matcher.Match(strings.Split(p, "/"), false) {
			res = append(res, fi)
		}
	}
	return res
}

// overridesShacFileDirs may be implemented by scm implementations that wish to
// override the mechanism whereby shac.star files are discovered. Normally, only
// shac.star files that are included in the files returned by the scm's
// allFiles() method will be considered, but in some cases we want to have the
// scm contain a smaller set of files but still consider shac.star files that
// aren't in the scm.
type overridesShacFileDirs interface {
	scmCheckout
	// shacFileDirs returns the relative paths to directories that contain a
	// shac starlark file with the given basename.
	shacFileDirs(ctx context.Context, basename string) ([]string, error)
}

// shacFileDirs returns the relative paths to directories that contain a shac
// starlark file with the given basename, using overridesShacFileDirs when
// implemented by scm to avoid a full `git ls-files` when only specific files
// were requested on the command line.
func shacFileDirs(ctx context.Context, scm scmCheckout, basename string) ([]string, error) {
	if v, ok := scm.(overridesShacFileDirs); ok {
		return v.shacFileDirs(ctx, basename)
	}
	return shacFileDirsFromAllFiles(ctx, scm, basename)
}

func shacFileDirsFromAllFiles(ctx context.Context, scm scmCheckout, basename string) ([]string, error) {
	files, err := scm.allFiles(ctx, fileFilter{includeSymlinks: true})
	if err != nil {
		return nil, err
	}
	var subdirs []string
	for _, f := range files {
		n := f.rootedpath()
		if path.Base(n) == basename {
			subdir := path.Dir(n)
			if subdir == "." {
				subdir = ""
			}
			subdirs = append(subdirs, subdir)
		}
	}
	return subdirs, nil
}

type inMemoryFile struct {
	data       []byte
	targetFile file
	root       string
	base       scmCheckout
}

var _ overridesShacFileDirs = (*inMemoryFile)(nil)

func (s *inMemoryFile) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	return []file{s.targetFile}, nil
}

func (s *inMemoryFile) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	return []file{s.targetFile}, nil
}

func (s *inMemoryFile) shacFileDirs(ctx context.Context, basename string) ([]string, error) {
	if s.base != nil {
		return shacFileDirs(ctx, s.base, basename)
	}
	return nil, nil
}

func (s *inMemoryFile) affectedLines(ctx context.Context, f file, changedOnly bool) (starlark.Value, error) {
	if f.rootedpath() != s.targetFile.rootedpath() {
		return nil, fmt.Errorf("file %q is not managed", f.rootedpath())
	}
	return affectedLinesWholeBytes(s.data)
}

func (s *inMemoryFile) oldContent(ctx context.Context, f file, maxSize int64) ([]byte, bool, error) {
	return nil, false, nil
}

func (s *inMemoryFile) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	return nil, nil
}

func (s *inMemoryFile) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	return nil, nil
}

func (s *inMemoryFile) commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error) {
	return nil, fs.ErrNotExist
}

// specifiedFilesOnly is an scm that filters affected files to a specified set
// of files and directories while keeping explicit file arguments available even
// if unmodified or ignored.
type specifiedFilesOnly struct {
	paths []string
	root  string
	base  scmCheckout
}

var _ overridesShacFileDirs = (*specifiedFilesOnly)(nil)

// addExplicitFiles returns files with any explicitly specified file arguments
// from s.paths that are not already present (e.g. because they are unmodified
// in git or excluded by .gitignore) inserted in sorted order.
func (s *specifiedFilesOnly) addExplicitFiles(files []file) []file {
	cloned := false
	for _, candidate := range s.paths {
		if isDirPath(candidate) {
			continue
		}
		idx, found := slices.BinarySearchFunc(files, candidate, func(f file, target string) int {
			return strings.Compare(f.rootedpath(), target)
		})
		if !found {
			if !cloned {
				files = slices.Clone(files)
				cloned = true
			}
			files = slices.Insert(files, idx, file(&fileImpl{path: candidate}))
		}
	}
	return files
}

func (s *specifiedFilesOnly) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	affected, err := s.base.affectedFiles(ctx, filter)
	if err != nil {
		return nil, err
	}
	var filtered []file
	for _, af := range affected {
		if matchesPathSpecs(s.paths, af.rootedpath()) {
			filtered = append(filtered, af)
		}
	}
	return s.addExplicitFiles(filtered), nil
}

func (s *specifiedFilesOnly) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	all, err := s.base.allFiles(ctx, filter)
	if err != nil {
		return nil, err
	}
	return s.addExplicitFiles(all), nil
}

func (s *specifiedFilesOnly) affectedLines(ctx context.Context, f file, changedOnly bool) (starlark.Value, error) {
	return s.base.affectedLines(ctx, f, changedOnly)
}

func (s *specifiedFilesOnly) oldContent(ctx context.Context, f file, maxSize int64) ([]byte, bool, error) {
	return s.base.oldContent(ctx, f, maxSize)
}

func (s *specifiedFilesOnly) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	return s.base.commits(ctx, includeUncommitted)
}

func (s *specifiedFilesOnly) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	return s.base.commitChangedFiles(ctx, hash, filter)
}

func (s *specifiedFilesOnly) commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error) {
	return s.base.commitReadFile(ctx, hash, relPath, maxSize)
}

// shacFileDirs returns all directories containing shac.star files that apply to
// any of the listed files or directories.
func (s *specifiedFilesOnly) shacFileDirs(ctx context.Context, basename string) ([]string, error) {
	ancestorDirs := make(map[string]bool)
	hasDirSpecs := false
	for _, spec := range s.paths {
		if isDirPath(spec) {
			hasDirSpecs = true
		}
		// Directory specs have a trailing slash (or are ""), so path.Dir(spec)
		// is the directory itself for directory specs and the parent directory
		// for file specs.
		for cur := path.Dir(spec); ; cur = path.Dir(cur) {
			if cur == "." {
				ancestorDirs[""] = true
				break
			}
			ancestorDirs[cur] = true
		}
	}

	tf, hasTrackedFilter := s.base.(trackedPathFilter)
	ignoresUntracked := hasTrackedFilter && tf.ignoresUntracked()

	dirs := make(map[string]bool)
	if hasDirSpecs {
		// When any directory is specified, discover both ancestor and
		// descendant shac.star files via the SCM rather than walking the
		// filesystem directly, so git-ignored directories, submodules, and
		// (when untracked files are excluded) untracked shac.star files are
		// not loaded.
		allDirs, err := shacFileDirsFromAllFiles(ctx, s, basename)
		if err != nil {
			return nil, err
		}
		for _, d := range allDirs {
			if ancestorDirs[d] || matchesPathSpecs(s.paths, path.Join(d, basename)) {
				dirs[d] = true
			}
		}
		return slices.Sorted(maps.Keys(dirs)), nil
	}

	var explicitFiles map[string]bool
	if ignoresUntracked {
		explicitFiles = make(map[string]bool, len(s.paths))
		for _, spec := range s.paths {
			explicitFiles[spec] = true
		}
	}

	var candidateDirs, candidatePaths []string
	for d := range ancestorDirs {
		// Check whether the shac.star file exists on disk for ancestor
		// directories so that when only explicit files are specified we
		// avoid a full `git ls-files` call.
		fi, err := os.Stat(filepath.Join(s.root, filepath.FromSlash(d), basename))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if fi.IsDir() {
			continue
		}
		relPath := path.Join(d, basename)
		if ignoresUntracked && !explicitFiles[relPath] {
			candidateDirs = append(candidateDirs, d)
			candidatePaths = append(candidatePaths, relPath)
		} else {
			dirs[d] = true
		}
	}

	if len(candidatePaths) > 0 {
		tracked, err := tf.filterTrackedPaths(ctx, candidatePaths)
		if err != nil {
			return nil, err
		}
		for i, d := range candidateDirs {
			if tracked == nil || tracked[candidatePaths[i]] {
				dirs[d] = true
			}
		}
	}

	return slices.Sorted(maps.Keys(dirs)), nil
}

// trackedPathFilter may be implemented by scm implementations that can
// efficiently filter a small set of candidate relative paths to only those
// tracked by the SCM when untracked files are excluded.
type trackedPathFilter interface {
	ignoresUntracked() bool
	// filterTrackedPaths returns the subset of POSIX relative paths in
	// candidates that are tracked by the SCM, or nil if untracked files are
	// not excluded.
	filterTrackedPaths(ctx context.Context, candidates []string) (map[string]bool, error)
}

// subdirSCM is a scmCheckout that only reports files from a subdirectory.
type subdirSCM struct {
	// Immutable.
	s scmCheckout
	// subdir is the subdirectory to filter on. It must be a POSIX path.
	// It must be non-empty and end with "/".
	subdir string
}

func (s *subdirSCM) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	affected, err := s.s.affectedFiles(ctx, filter)
	affected = s.filterFiles(affected)
	return affected, err
}

func (s *subdirSCM) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	all, err := s.s.allFiles(ctx, filter)
	all = s.filterFiles(all)
	return all, err
}

// filterFiles returns the list of files that are applicable for this subdir.
func (s *subdirSCM) filterFiles(files []file) []file {
	c := 0
	for _, f := range files {
		if strings.HasPrefix(f.rootedpath(), s.subdir) {
			c++
		}
	}
	out := make([]file, 0, c)
	l := len(s.subdir)
	for _, f := range files {
		if r := f.rootedpath(); strings.HasPrefix(r, s.subdir) {
			out = append(out, &fileSubdirImpl{file: f, rel: r[l:]})
		}
	}
	return out
}

func (s *subdirSCM) affectedLines(ctx context.Context, f file, changedOnly bool) (starlark.Value, error) {
	return s.s.affectedLines(ctx, f, changedOnly)
}

func (s *subdirSCM) oldContent(ctx context.Context, f file, maxSize int64) ([]byte, bool, error) {
	return s.s.oldContent(ctx, f, maxSize)
}

func (s *subdirSCM) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	commits, err := s.s.commits(ctx, includeUncommitted)
	if err != nil {
		return nil, err
	}
	if includeUncommitted {
		return stripEmptyUncommittedCommit(ctx, s, commits)
	}
	return commits, nil
}

func (s *subdirSCM) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	files, err := s.s.commitChangedFiles(ctx, hash, filter)
	return s.filterFiles(files), err
}

func (s *subdirSCM) commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error) {
	return s.s.commitReadFile(ctx, hash, s.subdir+relPath, maxSize)
}

// Git support.

// getSCM returns the scmCheckout implementation relevant for directory root.
//
// root is must be a clean path.
func getSCM(ctx context.Context, root string, allFiles bool, ignoreUntracked bool, diffBase string) (scmCheckout, error) {
	// Flip to POSIX style path.
	root = strings.ReplaceAll(root, string(os.PathSeparator), "/")
	g := &gitCheckout{returnAll: allFiles, ignoreUntracked: ignoreUntracked, diffBase: diffBase, checkoutRoot: root}
	err := g.init(ctx)
	if err == nil {
		if g.checkoutRoot != root {
			if !strings.HasPrefix(root, g.checkoutRoot) {
				// Fix both of these issues:
				// - macOS, where $TMPDIR is a symlink or path case is different.
				// - Windows, where path case is different.
				if root, err = filepath.EvalSymlinks(root); err != nil {
					return nil, err
				}
				if g.checkoutRoot, err = filepath.EvalSymlinks(g.checkoutRoot); err != nil {
					return nil, err
				}
			}
			// Offset accordingly.
			if g.checkoutRoot != root {
				// The API and git talks POSIX path, so use that.
				subdir := root[len(g.checkoutRoot)+1:] + "/"
				return &subdirSCM{s: g, subdir: subdir}, nil
			}
		}
		return g, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		if diffBase != "" {
			return nil, fmt.Errorf("--diff-base requires git: %w", err)
		}
		log.Printf("git not detected on $PATH")
	} else if strings.Contains(err.Error(), "not a git repository") {
		if diffBase != "" {
			return nil, errors.New("--diff-base requires a git repository")
		}
		log.Printf("current working directory is not a git repository")
	} else {
		// Any other error is fatal, `g.err` will be set and cause execution to
		// stop the next time `g.run` is called.
		return nil, g.err
	}
	// TODO(maruel): Add the scm of your choice.
	return &rawTree{root: root}, nil
}

type commitFilesCacheKey struct {
	hash   string
	filter fileFilter
}

type commitsCacheEntry struct {
	ready bool
	val   []scmCommit
	err   error
}

// cachingSCM wraps any other scmCheckout and memoizes return values.
type cachingSCM struct {
	scm scmCheckout

	mu sync.Mutex
	// Mutable. Lazy loaded.
	affected                  map[fileFilter][]file
	all                       map[fileFilter][]file
	commitFiles               map[commitFilesCacheKey][]file
	commitsWithUncommitted    commitsCacheEntry
	commitsWithoutUncommitted commitsCacheEntry
}

var _ overridesShacFileDirs = (*cachingSCM)(nil)

func (c *cachingSCM) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.affected == nil {
		c.affected = make(map[fileFilter][]file)
	}
	var err error
	if _, ok := c.affected[filter]; !ok {
		c.affected[filter], err = c.scm.affectedFiles(ctx, filter)
	}
	return c.affected[filter], err
}

func (c *cachingSCM) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.all == nil {
		c.all = make(map[fileFilter][]file)
	}
	var err error
	if _, ok := c.all[filter]; !ok {
		c.all[filter], err = c.scm.allFiles(ctx, filter)
	}
	return c.all[filter], err
}

func (c *cachingSCM) affectedLines(ctx context.Context, fi file, changedOnly bool) (starlark.Value, error) {
	return c.scm.affectedLines(ctx, fi, changedOnly)
}

func (c *cachingSCM) oldContent(ctx context.Context, fi file, maxSize int64) ([]byte, bool, error) {
	return c.scm.oldContent(ctx, fi, maxSize)
}

func (c *cachingSCM) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := &c.commitsWithoutUncommitted
	if includeUncommitted {
		entry = &c.commitsWithUncommitted
	}
	if !entry.ready {
		if !includeUncommitted && c.commitsWithUncommitted.ready && c.commitsWithUncommitted.err == nil {
			withUncommitted := c.commitsWithUncommitted.val
			if len(withUncommitted) > 0 && withUncommitted[0].hash == "" {
				entry.val = withUncommitted[1:]
			} else {
				entry.val = withUncommitted
			}
			entry.ready = true
			return entry.val, nil
		}
		entry.val, entry.err = c.scm.commits(ctx, includeUncommitted)
		entry.ready = true
	}
	return entry.val, entry.err
}

func (c *cachingSCM) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.commitFiles == nil {
		c.commitFiles = make(map[commitFilesCacheKey][]file)
	}
	key := commitFilesCacheKey{hash: hash, filter: filter}
	if files, ok := c.commitFiles[key]; ok {
		return files, nil
	}
	files, err := c.scm.commitChangedFiles(ctx, hash, filter)
	if err != nil {
		return nil, err
	}
	c.commitFiles[key] = files
	return files, nil
}

func (c *cachingSCM) commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error) {
	return c.scm.commitReadFile(ctx, hash, relPath, maxSize)
}

func (c *cachingSCM) shacFileDirs(ctx context.Context, basename string) ([]string, error) {
	if v, ok := c.scm.(overridesShacFileDirs); ok {
		return v.shacFileDirs(ctx, basename)
	}
	return shacFileDirsFromAllFiles(ctx, c, basename)
}

func (c *cachingSCM) ignoresUntracked() bool {
	tf, ok := c.scm.(trackedPathFilter)
	return ok && tf.ignoresUntracked()
}

func (c *cachingSCM) filterTrackedPaths(ctx context.Context, candidates []string) (map[string]bool, error) {
	if tf, ok := c.scm.(trackedPathFilter); ok {
		return tf.filterTrackedPaths(ctx, candidates)
	}
	return nil, nil
}

const (
	// gitModeSymlink is the object mode string that git uses to represent a
	// symlink.
	gitModeSymlink = "120000"
	// gitModeSubmodule is the object mode string that git uses to represent a
	// submodule.
	gitModeSubmodule = "160000"
)

// gitCheckout represents a git checkout.
type gitCheckout struct {
	// Configuration.
	returnAll       bool
	ignoreUntracked bool
	diffBase        string

	// Detected environment at initialization.
	// checkoutRoot is a POSIX path.
	checkoutRoot string
	head         commitRef
	upstream     commitRef
	// upstreamIsEmptyTree is set if HEAD is a root commit, in which case
	// upstream.hash is git's empty tree rather than a commit.
	upstreamIsEmptyTree bool

	mu               sync.Mutex
	err              error // save error.
	emptyTree        string
	commitParents    map[string][]string
	uncommittedAll   []file
	uncommittedReady bool
}

func (g *gitCheckout) init(ctx context.Context) error {
	g.head.hash = g.run(ctx, "rev-parse", "HEAD")
	g.head.ref = g.run(ctx, "rev-parse", "--abbrev-ref=strict", "--symbolic-full-name", "HEAD")
	if g.err != nil {
		// Not worth continuing.
		return g.err
	}
	if g.diffBase != "" {
		if strings.HasPrefix(g.diffBase, "^") {
			g.err = fmt.Errorf("invalid diff base revision %q: leading '^' is not allowed", g.diffBase)
			return g.err
		}
		hash, err := runGitCmd(ctx, g.checkoutRoot, "rev-parse", "--verify", "--end-of-options", g.diffBase+"^{commit}")
		if err != nil {
			g.err = fmt.Errorf("invalid diff base revision %q: %w", g.diffBase, err)
			return g.err
		}
		// Compare against the merge-base with the diff base revision rather
		// than the revision directly so commits that landed on a diverged
		// branch are not treated as local changes.
		mergeBase, err := runGitCmd(ctx, g.checkoutRoot, "merge-base", hash, "HEAD")
		if err != nil {
			g.err = fmt.Errorf("failed to find merge-base between %q and HEAD: %w", g.diffBase, err)
			return g.err
		}
		g.upstream.ref = g.diffBase
		g.upstream.hash = mergeBase
		return nil
	}
	isNonDefaultBranch := g.head.ref != "HEAD" && !g.isDefaultBranch(ctx, g.head.ref)
	if upstreamRef, err := runGitCmd(ctx, g.checkoutRoot, "rev-parse", "--abbrev-ref=strict", "--symbolic-full-name", "@{u}"); err == nil {
		// If a non-default branch tracks a remote branch of the same name
		// (e.g. after `git push -u origin <branch>` for a GitHub/GitLab PR),
		// @{u} points to the pushed PR branch rather than the base branch it
		// was forked from; ignore @{u} and resolve against other remote refs.
		if !isNonDefaultBranch || !strings.HasSuffix(upstreamRef, "/"+g.head.ref) {
			g.upstream.ref = upstreamRef
			// Compare against the merge-base with @{u} rather than @{u}
			// directly so upstream commits that landed after the branch
			// diverged are not treated as local changes.
			if mergeBase, mergeBaseErr := runGitCmd(ctx, g.checkoutRoot, "merge-base", "@{u}", "HEAD"); mergeBaseErr == nil {
				g.upstream.hash = mergeBase
			} else {
				g.upstream.hash = g.run(ctx, "rev-parse", "@{u}")
			}
			return g.err
		}
	} else {
		const noUpstream = "no upstream configured for branch"
		const noBranch = "HEAD does not point to a branch"
		if s := err.Error(); !strings.Contains(s, noUpstream) && !strings.Contains(s, noBranch) {
			g.err = err
			return g.err
		}
	}

	// Exclude GitHub Actions pull_request refs (refs/remotes/pull/* and
	// refs/remotes/origin/pull/*) and any remote branch matching the current
	// non-default branch name so PR branches are not treated as
	// already-submitted upstream refs. Note that `git rev-list --remotes`
	// strips the `refs/remotes/` prefix before matching `--exclude` patterns.
	notRemotes := []string{"--not", "--exclude=pull/*", "--exclude=*/pull/*"}
	if isNonDefaultBranch {
		notRemotes = append(notRemotes, "--exclude=*/"+g.head.ref)
	}
	notRemotes = append(notRemotes, "--remotes")
	if revList, err := runGitCmd(ctx, g.checkoutRoot, append([]string{"rev-list", "--boundary", "HEAD"}, notRemotes...)...); err == nil {
		if revList == "" {
			// HEAD is already reachable from a remote-tracking branch, so
			// there are no unsubmitted commits to check.
			g.upstream.ref = "HEAD"
			g.upstream.hash = g.head.hash
		} else if base := g.remoteBase(ctx, revList, notRemotes); base != "" {
			g.upstream.ref = base
			g.upstream.hash = base
		}
	}
	if g.upstream.hash == "" {
		// No remote-tracking ancestor exists (e.g. a local-only repository
		// with no remotes), so compare against HEAD's parent if the checkout
		// is pristine, or HEAD itself otherwise.
		isPristine := g.run(ctx, "status", "--porcelain", "--untracked-files=no") == ""
		if !isPristine {
			g.upstream.ref = "HEAD"
			g.upstream.hash = g.head.hash
		} else if parent, err := runGitCmd(ctx, g.checkoutRoot, "rev-parse", "--verify", "--quiet", "HEAD~1"); err == nil {
			g.upstream.ref = "HEAD~1"
			g.upstream.hash = parent
		} else if g.headHasParent(ctx) {
			// HEAD's commit object names a parent that wasn't fetched (e.g.
			// GitHub Actions' actions/checkout defaults to fetch-depth: 1).
			// Guessing would either check nothing or report every pre-existing
			// issue as new.
			if !g.returnAll {
				g.err = errors.New("HEAD's parent commit is missing from this shallow clone, so shac can't tell which files changed. To fix, either:\n" +
					"  - fetch at least one parent commit (e.g. actions/checkout's fetch-depth: 2)\n" +
					"  - pass --all to check all files")
				return g.err
			}
			g.upstream.ref = "HEAD"
			g.upstream.hash = g.head.hash
		} else {
			// HEAD is a root commit, so every file in it was added. Diff
			// against the empty tree, whose hash depends on the repository's
			// object format; git reads empty stdin since Cmd.Stdin is nil.
			g.upstreamIsEmptyTree = true
			g.upstream.hash = g.run(ctx, "hash-object", "-t", "tree", "--stdin")
		}
	}
	return g.err
}

// headHasParent reports whether HEAD's commit object names a parent, even if
// the parent isn't present locally (in which case git reports HEAD as a root
// commit in a shallow clone).
func (g *gitCheckout) headHasParent(ctx context.Context) bool {
	header, _, _ := strings.Cut(g.run(ctx, "cat-file", "commit", "HEAD"), "\n\n")
	for line := range strings.SplitSeq(header, "\n") {
		if strings.HasPrefix(line, "parent ") {
			return true
		}
	}
	return false
}

// remoteBase returns the remote commit that HEAD's unsubmitted commits are
// based on, given the output of `git rev-list --boundary HEAD <notRemotes>`.
// It returns "" if HEAD has no remote ancestor.
//
// The boundary commits are all the remote commits that the unsubmitted
// commits are directly based on. git doesn't list them in a useful order (the
// first one is generally the oldest fork point), so if a local branch merged
// in an updated remote branch, collapse them to the newest one. If several
// remain (e.g. a local branch merged two different remote branches), no
// single commit is correct, so fall back to the commit that the first-parent
// history forked from.
func (g *gitCheckout) remoteBase(ctx context.Context, revList string, notRemotes []string) string {
	var boundaries []string
	for line := range strings.SplitSeq(revList, "\n") {
		if boundary, ok := strings.CutPrefix(line, "-"); ok {
			boundaries = append(boundaries, boundary)
		}
	}
	switch len(boundaries) {
	case 0:
		return ""
	case 1:
		return boundaries[0]
	}
	if tips, err := runGitCmd(ctx, g.checkoutRoot, append([]string{"merge-base", "--independent"}, boundaries...)...); err == nil {
		if fields := strings.Fields(tips); len(fields) == 1 {
			return fields[0]
		}
	}
	firstParent, err := runGitCmd(ctx, g.checkoutRoot, append([]string{"rev-list", "--first-parent", "--parents", "HEAD"}, notRemotes...)...)
	if err != nil {
		return ""
	}
	lines := strings.Split(firstParent, "\n")
	if fields := strings.Fields(lines[len(lines)-1]); len(fields) >= 2 {
		return fields[1]
	}
	return ""
}

func (g *gitCheckout) isDefaultBranch(ctx context.Context, branch string) bool {
	if branch == "main" || branch == "master" {
		return true
	}
	originHead, err := runGitCmd(ctx, g.checkoutRoot, "rev-parse", "--abbrev-ref=strict", "--symbolic-full-name", "refs/remotes/origin/HEAD")
	return err == nil && strings.HasSuffix(originHead, "/"+branch)
}

// run runs a git command in the check. After init() is called, the mu lock is
// expected to be held.
func (g *gitCheckout) run(ctx context.Context, args ...string) string {
	if g.err != nil {
		return ""
	}
	res, err := runGitCmd(ctx, g.checkoutRoot, args...)
	if err != nil {
		g.err = err
	}
	return res
}

// affectedFiles returns the modified files on this checkout.
//
// The entries are lazy loaded and cached.
func (g *gitCheckout) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	if g.returnAll {
		return g.allFiles(ctx, filter)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	modified := g.affectedTrackedFiles(ctx, filter)
	if g.err != nil {
		return nil, g.err
	}

	if !g.ignoreUntracked {
		// Untracked files are always considered affected (as long as they're not
		// ignored).
		untracked, err := g.untrackedFiles(ctx, filter, false)
		if err != nil {
			return nil, err
		}
		modified = append(modified, untracked...)
	}

	sort.Slice(modified, func(i, j int) bool { return modified[i].rootedpath() < modified[j].rootedpath() })
	return modified, g.err
}

func (g *gitCheckout) ignoresUntracked() bool {
	return g.ignoreUntracked
}

func (g *gitCheckout) filterTrackedPaths(ctx context.Context, candidates []string) (map[string]bool, error) {
	if !g.ignoreUntracked || len(candidates) == 0 {
		return nil, nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	args := append([]string{"--literal-pathspecs", "ls-files", "-z", "--cached", "--"}, candidates...)
	o := g.run(ctx, args...)
	if g.err != nil {
		return nil, g.err
	}
	tracked := make(map[string]bool)
	if len(o) > 0 {
		for item := range strings.SplitSeq(o[:len(o)-1], "\x00") {
			tracked[filepath.ToSlash(item)] = true
		}
	}
	return tracked, nil
}

func (g *gitCheckout) untrackedFiles(ctx context.Context, filter fileFilter, uncommittedOnly bool) ([]file, error) {
	var modified []file
	o, err := runGitCmdRaw(ctx, g.checkoutRoot, 0, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return nil, err
	}
	var items []string
	if len(o) > 0 {
		items = strings.Split(string(o[:len(o)-1]), "\x00")
	}
	for _, p := range items {
		absPath := filepath.Join(g.checkoutRoot, p)
		fi, err := os.Lstat(absPath)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}

		var gitMode string
		if fi.Mode()&os.ModeSymlink != 0 {
			gitMode = gitModeSymlink
		}
		inc, err := g.shouldIncludeFile(filter, p, "A", gitMode, true)
		if err != nil {
			return nil, err
		}
		if !inc {
			continue
		}

		modified = append(modified, &fileImpl{
			a:               "A",
			path:            filepath.ToSlash(p),
			uncommittedOnly: uncommittedOnly,
			isSymlink:       gitMode == gitModeSymlink,
		})
	}
	return modified, nil
}

func (g *gitCheckout) shouldIncludeFile(filter fileFilter, p string, action string, gitMode string, checkDiskSymlink bool) (bool, error) {
	if gitMode == gitModeSubmodule {
		return false, nil
	}
	if action == "D" && !filter.includeDeleted {
		return false, nil
	}
	if gitMode == gitModeSymlink {
		if !filter.includeSymlinks {
			return false, nil
		}
		// For deleted files or historical commits, we can't check on disk
		// whether the symlink points to a directory, so assume it's a file.
		if action != "D" && checkDiskSymlink {
			fi, err := os.Stat(filepath.Join(g.checkoutRoot, p))
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				return false, nil // Dangling symlink, non-dir parent, or symlink loop
			} else if err != nil {
				return false, err
			}
			if fi.IsDir() {
				return false, nil
			}
		}
	}
	return true, nil
}

func (g *gitCheckout) affectedTrackedFiles(ctx context.Context, filter fileFilter) []file {
	o := g.run(ctx, "diff", "--raw", "-z", "-C", g.upstream.hash)
	if g.err != nil {
		return nil
	}
	modified, err := g.parseRawDiff(o, filter, "", false, true)
	if err != nil {
		g.err = err
		return nil
	}
	return modified
}

func (g *gitCheckout) parseRawDiff(o string, filter fileFilter, commitHash string, uncommittedOnly bool, checkDiskSymlink bool) ([]file, error) {
	var modified []file
	// Each entry has a variable number of NUL characters, so process one at a time.
	for len(o) != 0 {
		var action, p, srcPath string
		var dstMode string
		var srcMode string
		if i := strings.IndexByte(o, 0); i != -1 {
			meta := o[:i]
			o = o[i+1:]

			parts := strings.Fields(meta)
			if len(parts) < 5 {
				return nil, fmt.Errorf("invalid git diff --raw output: %q", meta)
			}
			srcMode = parts[0][1:] // Remove leading ':'
			dstMode = parts[1]
			action = parts[4][:1]

			if i = strings.IndexByte(o, 0); i != -1 {
				p = o[:i]
				o = o[i+1:]

				if action == "C" || action == "R" {
					if i = strings.IndexByte(o, 0); i != -1 {
						srcPath = p
						p = o[:i]
						o = o[i+1:]
					} else {
						p = ""
					}
				}
			}
		}
		if p == "" {
			// `git diff` output will sometimes include newline-separated
			// non-fatal warnings at the end, e.g. if the number of renamed
			// files in the diff exceeds the `diff.renameLimit` config var.
			// If we encounter such a warning, we assume it's at the end of the
			// diff output.
			if !strings.HasPrefix(o, "warning:") {
				return nil, fmt.Errorf("missing trailing NUL character from git diff --raw -z -C")
			}
			break
		}

		var gitMode string
		if action == "D" {
			gitMode = srcMode
		} else {
			gitMode = dstMode
		}

		inc, err := g.shouldIncludeFile(filter, p, action, gitMode, checkDiskSymlink)
		if err != nil {
			return nil, err
		}
		if inc {
			modified = append(modified, &fileImpl{
				a:               action,
				path:            filepath.ToSlash(p),
				src:             filepath.ToSlash(srcPath),
				commitHash:      commitHash,
				uncommittedOnly: uncommittedOnly,
				isSymlink:       gitMode == gitModeSymlink,
			})
		}
	}
	return modified, nil
}

func (g *gitCheckout) parseCombinedRawDiff(o string, filter fileFilter, commitHash string, numParents int) ([]file, error) {
	colons := strings.Repeat(":", numParents)
	var modified []file
	for len(o) != 0 {
		i := strings.IndexByte(o, 0)
		if i == -1 {
			return nil, fmt.Errorf("missing trailing NUL character from git diff-tree --cc --raw -z")
		}
		meta := o[:i]
		o = o[i+1:]

		parts := strings.Fields(meta)
		if len(parts) < 2*(numParents+1)+1 || !strings.HasPrefix(parts[0], colons) {
			return nil, fmt.Errorf("invalid git diff-tree --cc --raw output: %q", meta)
		}
		srcMode := strings.TrimPrefix(parts[0], colons)
		dstMode := parts[numParents]
		action := parts[len(parts)-1][:1]

		i = strings.IndexByte(o, 0)
		if i == -1 {
			return nil, fmt.Errorf("missing trailing NUL character from git diff-tree --cc --raw -z")
		}
		p := o[:i]
		o = o[i+1:]

		gitMode := dstMode
		if action == "D" {
			gitMode = srcMode
		}
		inc, err := g.shouldIncludeFile(filter, p, action, gitMode, false)
		if err != nil {
			return nil, err
		}
		if inc {
			modified = append(modified, &fileImpl{
				a:          action,
				path:       filepath.ToSlash(p),
				commitHash: commitHash,
			})
		}
	}
	return modified, nil
}

// allFiles returns all the files in this checkout.
//
// The entries are lazy loaded and cached.
func (g *gitCheckout) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	// Paths are returned in POSIX style even on Windows.
	// TODO(maruel): Extract more information.
	lsArgs := []string{"ls-files", "-z", "--stage", "--cached"}
	if !g.ignoreUntracked {
		lsArgs = append(lsArgs, "--others", "--exclude-standard")
	}
	o := g.run(ctx, lsArgs...)
	if g.err != nil {
		// If an error occurred on this command or an earlier one, then the
		// ls-files output may not be parseable and we should exit early.
		return nil, g.err
	}
	// Always include deleted files here so they are added to
	// affectedByPath. This allows allFiles to correctly filter out
	// deleted tracked files without needing to call os.Stat later.
	affected := g.affectedTrackedFiles(ctx, fileFilter{includeDeleted: true, includeSymlinks: filter.includeSymlinks})
	if g.err != nil {
		return nil, g.err
	}
	affectedByPath := make(map[string]*fileImpl, len(affected))
	for _, f := range affected {
		affectedByPath[f.rootedpath()] = f.(*fileImpl)
	}
	var items []string
	if len(o) > 0 {
		items = strings.Split(o[:len(o)-1], "\x00")
	}
	all := make([]file, 0, len(items))
	for _, item := range items {
		if meta, path, ok := strings.Cut(item, "\t"); ok {
			// Tracked file.
			parts := strings.Fields(meta)
			gitMode := parts[0]
			p := filepath.ToSlash(path)
			var action, src string
			if af := affectedByPath[p]; af != nil {
				action, src = af.a, af.src
			}
			inc, err := g.shouldIncludeFile(filter, path, action, gitMode, true)
			if err != nil {
				return nil, err
			}
			if inc {
				all = append(all, &fileImpl{a: action, path: p, src: src})
			}
		} else {
			// Untracked file.
			path := item
			absPath := filepath.Join(g.checkoutRoot, path)
			fi, err := os.Lstat(absPath)
			if errors.Is(err, fs.ErrNotExist) {
				// This may happen if the file is a dangling symlink or if
				// another process deleted it between the `git ls-files` call
				// and the os.Stat call. In either case we can safely ignore it.
				continue
			} else if err != nil {
				return nil, err
			}

			var gitMode string
			if fi.Mode()&os.ModeSymlink != 0 {
				gitMode = gitModeSymlink
			}
			p := filepath.ToSlash(path)
			// Untracked files don't show up in `git diff`, but they're new
			// relative to upstream, so report them the same way as
			// affectedFiles does.
			action := "A"
			inc, err := g.shouldIncludeFile(filter, path, action, gitMode, true)
			if err != nil {
				return nil, err
			}
			if inc {
				all = append(all, &fileImpl{a: action, path: p})
			}
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].rootedpath() < all[j].rootedpath() })
	return all, g.err
}

func (g *gitCheckout) emptyTreeHash(ctx context.Context) (string, error) {
	if g.upstreamIsEmptyTree {
		return g.upstream.hash, nil
	}
	g.mu.Lock()
	if g.emptyTree != "" {
		h := g.emptyTree
		g.mu.Unlock()
		return h, nil
	}
	g.mu.Unlock()
	h, err := runGitCmd(ctx, g.checkoutRoot, "hash-object", "-t", "tree", "--stdin")
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	g.emptyTree = h
	g.mu.Unlock()
	return h, nil
}

func (g *gitCheckout) parentsOf(ctx context.Context, hash string) ([]string, error) {
	g.mu.Lock()
	if parents, ok := g.commitParents[hash]; ok {
		g.mu.Unlock()
		return parents, nil
	}
	g.mu.Unlock()
	out, err := runGitCmd(ctx, g.checkoutRoot, "rev-list", "--parents", "-n", "1", hash)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(out)
	var parents []string
	if len(fields) > 1 {
		parents = fields[1:]
	}
	g.mu.Lock()
	if g.commitParents == nil {
		g.commitParents = make(map[string][]string)
	}
	g.commitParents[hash] = parents
	g.mu.Unlock()
	return parents, nil
}

func (g *gitCheckout) gitDiffRaw(ctx context.Context, fi *fileImpl) (string, error) {
	args := []string{"diff", "--no-prefix", "-C", "-U0", "--no-ext-diff", "--irreversible-delete"}
	if fi.commitHash != "" {
		parents, err := g.parentsOf(ctx, fi.commitHash)
		if err != nil {
			return "", err
		}
		var base string
		if len(parents) == 0 {
			base, err = g.emptyTreeHash(ctx)
			if err != nil {
				return "", err
			}
		} else {
			base = parents[0]
		}
		if fi.src != "" {
			args = append(args, base+":"+fi.src, fi.commitHash+":"+fi.path)
		} else {
			args = append(args, base, fi.commitHash, "--", fi.path)
		}
	} else {
		ref := g.upstream.hash
		if fi.uncommittedOnly {
			ref = "HEAD"
		}
		if fi.src != "" {
			// Compare against the source blob so git only diffs the renamed or
			// copied file, even if the source path was also modified or
			// replaced.
			ref += ":" + fi.src
		}
		args = append(args, ref, "--", fi.path)
	}
	raw, err := runGitCmdRaw(ctx, g.checkoutRoot, 0, args...)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (g *gitCheckout) affectedLines(ctx context.Context, f file, changedOnly bool) (starlark.Value, error) {
	action := f.action()
	if action == "D" {
		return make(starlark.Tuple, 0), nil
	}
	fi, _ := f.(*fileImpl)
	isCommitScoped := fi != nil && (fi.commitHash != "" || fi.uncommittedOnly)
	// Files with no action weren't modified relative to upstream, e.g.
	// unmodified files returned by all_files() or with --all, or unmodified or
	// git-ignored files passed explicitly on the command line. Checks should
	// still consider all of their lines unless changedOnly is set.
	if action == "" {
		if changedOnly {
			return make(starlark.Tuple, 0), nil
		}
		return affectedLinesWhole(g.checkoutRoot, f.rootedpath())
	}
	// With --all, workspace checks should consider every line of modified files
	// too, unless changedOnly is set. Commit-scoped files are independent of
	// --all.
	if g.returnAll && !changedOnly && !isCommitScoped {
		return affectedLinesWhole(g.checkoutRoot, f.rootedpath())
	}
	if fi == nil {
		fi = &fileImpl{path: f.rootedpath(), a: action}
	}
	o, err := g.gitDiffRaw(ctx, fi)
	if err != nil {
		return nil, err
	}
	if o == "" {
		if action == "R" || action == "C" || fi.commitHash != "" {
			// A rename or copy with no content changes produces an empty diff.
			// Never fall back to reading the working tree for historical commits.
			return make(starlark.Tuple, 0), nil
		}
		// `git diff` prints nothing for untracked files, which are entirely
		// new. Fall back to the whole file for any other unexpected empty
		// diff as well.
		return affectedLinesWhole(g.checkoutRoot, f.rootedpath())
	}
	return parseDiffAffectedLines(o)
}

var (
	errIsDirectory = errors.New("is a directory")
	errIsSubmodule = errors.New("is a submodule")
)

func (g *gitCheckout) oldContent(ctx context.Context, f file, maxSize int64) ([]byte, bool, error) {
	if f.action() == "A" {
		return nil, false, nil
	}
	fi, _ := f.(*fileImpl)
	if fi == nil {
		fi = &fileImpl{path: f.rootedpath(), a: f.action()}
	}
	var baseRef string
	if fi.commitHash != "" {
		parents, err := g.parentsOf(ctx, fi.commitHash)
		if err != nil {
			return nil, false, err
		}
		if len(parents) == 0 {
			return nil, false, nil
		}
		baseRef = parents[0]
	} else if fi.uncommittedOnly {
		baseRef = "HEAD"
	} else {
		if g.upstreamIsEmptyTree {
			return nil, false, nil
		}
		baseRef = g.upstream.hash
	}
	oldPath := fi.path
	if fi.src != "" {
		oldPath = fi.src
	}
	b, err := g.commitReadFile(ctx, baseRef, oldPath, maxSize)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errIsDirectory) || errors.Is(err, errIsSubmodule) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return b, true, nil
}

func parseDiffAffectedLines(o string) (starlark.Value, error) {
	// Skip the header.
	for len(o) != 0 {
		done := strings.HasPrefix(o, "+++ ")
		if _, rest, ok := strings.Cut(o, "\n"); ok {
			o = rest
		} else {
			// Reached the end of the diff header without finding any
			// changed lines. This is probably because the file is binary,
			// so there's no meaning of "affected lines" for it anyway.
			return make(starlark.Tuple, 0), nil
		}
		if done {
			break
		}
	}
	o = strings.TrimSuffix(o, "\n")
	if o == "" {
		return make(starlark.Tuple, 0), nil
	}
	res := make([]starlark.Value, 0, strings.Count(o, "\n")+1)
	curr := 0
	for l := range strings.SplitSeq(o, "\n") {
		if after, ok := strings.CutPrefix(l, "@@ "); ok {
			// @@ -171,0 +176,28 @@
			_, plusPart, ok := strings.Cut(after, " +")
			if !ok {
				return nil, fmt.Errorf("malformed diff hunk header %q", l)
			}
			rangeStr, _, ok := strings.Cut(plusPart, " ")
			if !ok {
				return nil, fmt.Errorf("malformed diff hunk header %q", l)
			}
			lineStr, _, _ := strings.Cut(rangeStr, ",")
			var err error
			if curr, err = strconv.Atoi(lineStr); err != nil {
				return nil, fmt.Errorf("malformed diff hunk header %q: %w", l, err)
			}
		} else if after, ok := strings.CutPrefix(l, "+"); ok {
			// Track the current line number.
			res = append(res, starlark.Tuple{starlark.MakeInt(curr), starlark.String(after)})
			curr++
		} else if !strings.HasPrefix(l, "-") && l != "\\ No newline at end of file" {
			return nil, fmt.Errorf("unexpected diff line %q", l)
		}
	}
	resTuple := starlark.Tuple(res)
	resTuple.Freeze()
	return resTuple, nil
}

func (g *gitCheckout) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	g.mu.Lock()
	if g.err != nil {
		err := g.err
		g.mu.Unlock()
		return nil, err
	}
	revisions := g.upstream.hash + ".." + g.head.hash
	if g.upstreamIsEmptyTree {
		// A tree can't be used as a range endpoint; HEAD is the only commit.
		revisions = g.head.hash
	}
	o := g.run(ctx, "log", "--format=%H%n%P%n%B", "-z", revisions)
	if g.err != nil {
		err := g.err
		g.mu.Unlock()
		return nil, err
	}
	var commits []scmCommit
	if o != "" {
		if g.commitParents == nil {
			g.commitParents = make(map[string][]string)
		}
		for p := range strings.SplitSeq(o, "\x00") {
			if p == "" {
				continue
			}
			hash, rest, ok := strings.Cut(p, "\n")
			if !ok {
				continue
			}
			parentsLine, message, ok := strings.Cut(rest, "\n")
			if !ok {
				continue
			}
			var parents []string
			if parentsLine != "" {
				parents = strings.Fields(parentsLine)
			}
			g.commitParents[hash] = parents
			commits = append(commits, scmCommit{hash: hash, message: message, isMerge: len(parents) > 1})
		}
	}
	g.mu.Unlock()

	if includeUncommitted {
		uncommitted, err := g.commitChangedFiles(ctx, "", fileFilter{includeDeleted: true, includeSymlinks: true})
		if err != nil {
			return nil, err
		}
		if len(uncommitted) > 0 {
			commits = slices.Insert(commits, 0, scmCommit{hash: "", message: ""})
		}
	}
	return commits, nil
}

func (g *gitCheckout) uncommittedFiles(ctx context.Context) ([]file, error) {
	g.mu.Lock()
	if g.uncommittedReady {
		res := g.uncommittedAll
		g.mu.Unlock()
		return res, nil
	}
	g.mu.Unlock()

	allFilter := fileFilter{includeDeleted: true, includeSymlinks: true}
	raw, err := runGitCmdRaw(ctx, g.checkoutRoot, 0, "diff", "--raw", "-z", "-C", "HEAD")
	if err != nil {
		return nil, err
	}
	modified, err := g.parseRawDiff(string(raw), allFilter, "", true, true)
	if err != nil {
		return nil, err
	}
	if !g.ignoreUntracked {
		untracked, err := g.untrackedFiles(ctx, allFilter, true)
		if err != nil {
			return nil, err
		}
		modified = append(modified, untracked...)
	}
	sort.Slice(modified, func(i, j int) bool { return modified[i].rootedpath() < modified[j].rootedpath() })

	g.mu.Lock()
	g.uncommittedAll = modified
	g.uncommittedReady = true
	g.mu.Unlock()
	return modified, nil
}

func (g *gitCheckout) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	if hash == "" {
		all, err := g.uncommittedFiles(ctx)
		if err != nil {
			return nil, err
		}
		if filter.includeDeleted && filter.includeSymlinks {
			return all, nil
		}
		res := make([]file, 0, len(all))
		for _, f := range all {
			if f.action() == "D" && !filter.includeDeleted {
				continue
			}
			if fi, ok := f.(*fileImpl); ok && fi.isSymlink && !filter.includeSymlinks {
				continue
			}
			res = append(res, f)
		}
		return res, nil
	}

	parents, err := g.parentsOf(ctx, hash)
	if err != nil {
		return nil, err
	}
	var modified []file
	switch len(parents) {
	case 0:
		emptyTree, err := g.emptyTreeHash(ctx)
		if err != nil {
			return nil, err
		}
		raw, err := runGitCmdRaw(ctx, g.checkoutRoot, 0, "diff", "--raw", "-z", "-C", emptyTree, hash)
		if err != nil {
			return nil, err
		}
		modified, err = g.parseRawDiff(string(raw), filter, hash, false, false)
		if err != nil {
			return nil, err
		}
	case 1:
		raw, err := runGitCmdRaw(ctx, g.checkoutRoot, 0, "diff", "--raw", "-z", "-C", parents[0], hash)
		if err != nil {
			return nil, err
		}
		modified, err = g.parseRawDiff(string(raw), filter, hash, false, false)
		if err != nil {
			return nil, err
		}
	default:
		raw, err := runGitCmdRaw(ctx, g.checkoutRoot, 0, "diff-tree", "--no-commit-id", "-r", "--cc", "--raw", "-z", hash)
		if err != nil {
			return nil, err
		}
		modified, err = g.parseCombinedRawDiff(string(raw), filter, hash, len(parents))
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(modified, func(i, j int) bool { return modified[i].rootedpath() < modified[j].rootedpath() })
	return modified, nil
}

func (g *gitCheckout) commitReadFile(ctx context.Context, hash, rootedPath string, maxSize int64) ([]byte, error) {
	if hash == "" {
		// Reject paths that traverse through an in-repo symlink directory so
		// uncommitted reads match `git cat-file blob <hash>:<path>` and stay
		// within the repository/subdir.
		if parts := strings.Split(rootedPath, "/"); len(parts) > 1 {
			cur := g.checkoutRoot
			for _, seg := range parts[:len(parts)-1] {
				cur = filepath.Join(cur, seg)
				pfi, pErr := os.Lstat(cur)
				if pErr != nil {
					if errors.Is(pErr, fs.ErrNotExist) || errors.Is(pErr, syscall.ENOTDIR) || errors.Is(pErr, syscall.ELOOP) {
						return nil, fs.ErrNotExist
					}
					if pathErr, ok := errors.AsType[*fs.PathError](pErr); ok {
						return nil, pathErr.Err
					}
					return nil, pErr
				}
				if pfi.Mode()&fs.ModeSymlink != 0 {
					return nil, fs.ErrNotExist
				}
			}
		}
		fullPath := filepath.Join(g.checkoutRoot, filepath.FromSlash(rootedPath))
		fi, err := os.Lstat(fullPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
				return nil, fs.ErrNotExist
			}
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				return nil, pathErr.Err
			}
			return nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			// Match `git cat-file blob` for real commits by returning the
			// symlink target bytes rather than following the symlink.
			target, readlinkErr := os.Readlink(fullPath)
			if readlinkErr != nil {
				if pathErr, ok := errors.AsType[*fs.PathError](readlinkErr); ok {
					return nil, pathErr.Err
				}
				return nil, readlinkErr
			}
			return truncateReadBytes(target, maxSize), nil
		}
		if fi.IsDir() {
			return nil, errIsDirectory
		}
		b, err := readFileImpl(fullPath, maxSize)
		if err != nil {
			if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
				return nil, pathErr.Err
			}
			return nil, err
		}
		return b, nil
	}
	if rootedPath == "" || rootedPath == "." {
		return nil, errIsDirectory
	}
	spec := hash + ":" + rootedPath
	b, err := runGitCmdRaw(ctx, g.checkoutRoot, clampReadSize(maxSize), "cat-file", "blob", spec)
	if err != nil {
		// Inspect the tree entry with ls-tree rather than `cat-file -t`: a
		// submodule gitlink (160000) points at an OID outside the
		// superproject's object store, and ls-tree avoids locale-sensitive
		// stderr matching.
		if lsOut, lsErr := runGitCmdRaw(ctx, g.checkoutRoot, 0, "--literal-pathspecs", "ls-tree", "-z", hash, "--", rootedPath); lsErr == nil {
			if len(lsOut) == 0 {
				return nil, fs.ErrNotExist
			}
			first, _, _ := strings.Cut(string(lsOut), "\x00")
			meta, _, _ := strings.Cut(first, "\t")
			if fields := strings.Fields(meta); len(fields) >= 2 {
				switch fields[1] {
				case "tree":
					return nil, errIsDirectory
				case "commit":
					return nil, errIsSubmodule
				}
			}
		}
		return nil, err
	}
	return b, nil
}

// Generic support.

type rawTreeFile struct {
	path      string
	isSymlink bool
}

type rawTree struct {
	root string

	mu  sync.Mutex
	all []rawTreeFile
}

func (r *rawTree) affectedFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	return r.allFiles(ctx, filter)
}

// allFiles returns all files in this directory tree.
//
// The includeDeleted argument is ignored as only files that exist on disk are
// included.
func (r *rawTree) allFiles(ctx context.Context, filter fileFilter) ([]file, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var err error
	if r.all == nil {
		l := len(r.root) + 1
		err = filepath.WalkDir(r.root, func(path string, d fs.DirEntry, err2 error) error {
			if err2 == nil && !d.IsDir() {
				isSymlink := d.Type()&fs.ModeSymlink != 0
				if isSymlink {
					fi, statErr := os.Stat(path)
					if statErr != nil {
						return nil // Skip dangling symlinks.
					}
					if fi.IsDir() {
						return nil // Skip symlinks to directories.
					}
				}
				r.all = append(r.all, rawTreeFile{path: filepath.ToSlash(path[l:]), isSymlink: isSymlink})
			}
			return nil
		})
		sort.Slice(r.all, func(i, j int) bool { return r.all[i].path < r.all[j].path })
	}
	var res []file
	for _, e := range r.all {
		if e.isSymlink && !filter.includeSymlinks {
			continue
		}
		res = append(res, &fileImpl{path: e.path})
	}
	return res, err
}

func (r *rawTree) affectedLines(ctx context.Context, f file, changedOnly bool) (starlark.Value, error) {
	return affectedLinesWhole(r.root, f.rootedpath())
}

func (r *rawTree) oldContent(ctx context.Context, f file, maxSize int64) ([]byte, bool, error) {
	return nil, false, nil
}

func (r *rawTree) commits(ctx context.Context, includeUncommitted bool) ([]scmCommit, error) {
	return nil, nil
}

func (r *rawTree) commitChangedFiles(ctx context.Context, hash string, filter fileFilter) ([]file, error) {
	return nil, nil
}

func (r *rawTree) commitReadFile(ctx context.Context, hash, relPath string, maxSize int64) ([]byte, error) {
	return nil, fs.ErrNotExist
}

// Starlark adapter code.

type scmFilesCacheKey struct {
	allFiles bool
	filter   fileFilter
	hasGlob  bool
	globKey  string
}

type scmFilesCacheEntry struct {
	mu  sync.Mutex
	val starlark.Value
}

// ctxScmAffectedFiles implements native function ctx.scm.affected_files().
//
// It returns a dictionary.
//
// Make sure to update //doc/stdlib.star whenever this function is modified.
func ctxScmAffectedFiles(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return ctxScmFiles(ctx, s, name, args, kwargs, false)
}

// ctxScmAllFiles implements native function ctx.scm.all_files().
//
// It returns a dictionary.
//
// Make sure to update //doc/stdlib.star whenever this function is modified.
func ctxScmAllFiles(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return ctxScmFiles(ctx, s, name, args, kwargs, true)
}

func ctxScmFiles(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple, allFiles bool) (starlark.Value, error) {
	var argincludeDeleted starlark.Bool
	var argincludeSymlinks starlark.Bool
	var argglob starlark.Value
	if err := starlark.UnpackArgs(name, args, kwargs,
		"include_deleted?", &argincludeDeleted,
		"include_symlinks?", &argincludeSymlinks,
		"glob??", &argglob,
	); err != nil {
		return nil, err
	}
	patterns, hasGlob, globKey, err := parseGlobPatterns(argglob)
	if err != nil {
		return nil, err
	}
	filter := fileFilter{
		includeDeleted:  bool(argincludeDeleted),
		includeSymlinks: bool(argincludeSymlinks),
	}
	key := scmFilesCacheKey{
		allFiles: allFiles,
		filter:   filter,
		hasGlob:  hasGlob,
		globKey:  globKey,
	}

	s.scmFilesMu.Lock()
	if s.scmFilesCache == nil {
		s.scmFilesCache = make(map[scmFilesCacheKey]*scmFilesCacheEntry)
	}
	entry, ok := s.scmFilesCache[key]
	if !ok {
		entry = &scmFilesCacheEntry{}
		s.scmFilesCache[key] = entry
	}
	s.scmFilesMu.Unlock()

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.val != nil {
		return entry.val, nil
	}

	var files []file
	if allFiles {
		files, err = s.scm.allFiles(ctx, filter)
	} else {
		files, err = s.scm.affectedFiles(ctx, filter)
	}
	if err != nil {
		return nil, err
	}
	if hasGlob {
		files = filterFilesByGlob(files, patterns)
	}
	entry.val = ctxScmFilesReturnValue(files)
	return entry.val, nil
}

// ctxScmCommits implements native function ctx.scm.commits().
//
// It returns a tuple of structs.
//
// Make sure to update //doc/stdlib.star whenever this function is modified.
func ctxScmCommits(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) > 0 {
		return nil, fmt.Errorf("%s: unexpected positional arguments", name)
	}
	var argincludeUncommitted starlark.Bool
	if err := starlark.UnpackArgs(name, args, kwargs,
		"include_uncommitted?", &argincludeUncommitted,
	); err != nil {
		return nil, err
	}
	commits, err := s.scm.commits(ctx, bool(argincludeUncommitted))
	if err != nil {
		return nil, err
	}
	s.scmFilesMu.Lock()
	if s.scmCommitsCache == nil {
		s.scmCommitsCache = make(map[string]starlark.Value, len(commits))
	}
	res := make([]starlark.Value, 0, len(commits))
	for _, c := range commits {
		v, ok := s.scmCommitsCache[c.hash]
		if !ok {
			v = c.getMetadata()
			s.scmCommitsCache[c.hash] = v
		}
		res = append(res, v)
	}
	s.scmFilesMu.Unlock()
	return starlark.Tuple(res), nil
}

// ctxScmFilesReturnValue converts a list of files into a frozen starlark.Dict
// to return from the ctx.scm.all_files() and ctx.scm.affected_files()
// functions.
func ctxScmFilesReturnValue(files []file) starlark.Value {
	out := starlark.NewDict(len(files))
	for _, f := range files {
		_ = out.SetKey(starlark.String(f.relpath()), f.getMetadata())
	}
	out.Freeze()
	return out
}

// affectedLinesWhole returns the whole file as affected lines.
//
// Make sure to update //doc/stdlib.star whenever this function is modified.
func affectedLinesWhole(root, path string) (starlark.Value, error) {
	b, err := os.ReadFile(filepath.Join(root, path))
	if err != nil {
		return nil, err
	}
	return affectedLinesWholeBytes(b)
}

func affectedLinesWholeBytes(b []byte) (starlark.Value, error) {
	// If the file contains a null byte we'll assume it's binary and not try to
	// parse its lines.
	if bytes.IndexByte(b, 0) != -1 {
		return make(starlark.Tuple, 0), nil
	}
	t := make(starlark.Tuple, bytes.Count(b, []byte{'\n'})+1)
	for i := range t {
		if n := bytes.IndexByte(b, '\n'); n != -1 {
			t[i] = starlark.Tuple{starlark.MakeInt(i + 1), starlark.String(unsafeString(b[:n]))}
			b = b[n+1:]
		} else {
			// Last item.
			t[i] = starlark.Tuple{starlark.MakeInt(i + 1), starlark.String(unsafeString(b))}
		}
	}
	return t, nil
}

func unsafeString(b []byte) string {
	// #nosec G103
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// parseGlobPatterns validates the `glob` argument of ctx.scm.*_files() and
// returns its patterns. hasGlob is false if `glob` wasn't set. globKey encodes
// the patterns as a string that can be used in a map key.
func parseGlobPatterns(glob starlark.Value) (patterns []string, hasGlob bool, globKey string, err error) {
	if glob == nil || glob == starlark.None {
		return nil, false, "", nil
	}
	switch v := glob.(type) {
	case starlark.String:
		patterns = []string{string(v)}
	case starlark.Sequence:
		patterns = sequenceToStrings(v)
		if patterns == nil {
			return nil, false, "", fmt.Errorf("\"glob\" must be string or sequence of strings")
		}
	default:
		return nil, false, "", fmt.Errorf("\"glob\" must be string or sequence of strings")
	}
	// Prefix each pattern with its length so that different pattern lists
	// always get different keys. Plain concatenation would give ["ab"] and
	// ["a", "b"] the same key.
	var b strings.Builder
	for _, p := range patterns {
		if p == "" {
			return nil, false, "", fmt.Errorf("\"glob\" pattern cannot be empty")
		}
		fmt.Fprintf(&b, "%d:%s", len(p), p)
	}
	return patterns, true, b.String(), nil
}

// filterFilesByGlob returns the files that match patterns, which must have
// been validated by parseGlobPatterns.
func filterFilesByGlob(files []file, patterns []string) []file {
	// If all patterns are negative, we need to prepend "**" because in
	// gitignore syntax, negative patterns only take effect if a file was also
	// matched by a positive pattern. Otherwise no files would be matched, which
	// is probably not what the user intended.
	allNegative := true
	for _, p := range patterns {
		if !strings.HasPrefix(p, "!") {
			allNegative = false
			break
		}
	}
	var gitPatterns []gitignore.Pattern
	if allNegative && len(patterns) > 0 {
		gitPatterns = append(gitPatterns, gitignore.ParsePattern("**", nil))
	}

	for _, p := range patterns {
		gitPatterns = append(gitPatterns, gitignore.ParsePattern(p, nil))
	}
	matcher := gitignore.NewMatcher(gitPatterns)

	var out []file
	for _, f := range files {
		if matcher.Match(strings.Split(f.rootedpath(), "/"), false) {
			out = append(out, f)
		}
	}
	return out
}
