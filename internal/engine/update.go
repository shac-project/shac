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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
)

// UpdateOptions configures Update.
type UpdateOptions struct {
	// Dir is the directory in which to locate shac.textproto (defaults to ".").
	Dir string
	// Deps optionally limits updates to dependencies matching these URLs or
	// aliases. If empty, all remote dependencies are updated.
	Deps []string
	// Ref is the git ref to resolve on each remote (defaults to "HEAD").
	// Cannot be combined with Version.
	Ref string
	// Version optionally pins the updated dependency to an explicit
	// 40-character lowercase hex commit SHA instead of querying the remote.
	// Valid only when updating a single dependency.
	Version string

	// Overridden in unit testing.
	gitCommand func(ctx context.Context, d string, args ...string) (string, error)
}

// DependencyUpdate describes the result of updating one dependency in
// shac.textproto.
type DependencyUpdate struct {
	URL        string `json:"url"`
	Alias      string `json:"alias,omitempty"`
	OldVersion string `json:"old_version"`
	NewVersion string `json:"new_version"`
}

// Update updates pinned remote dependency commit SHAs in shac.textproto.
//
// Unless Version is set, Update performs network I/O via `git ls-remote` for
// each selected dependency. It returns one DependencyUpdate per selected
// dependency, including dependencies that were already up to date (callers such
// as automated rollers inspect OldVersion == NewVersion to detect no-op rolls).
//
// When Deps is empty, local_path dependencies and configs with vendor_path are
// skipped; naming a local or vendored dependency explicitly returns an error.
func Update(ctx context.Context, o *UpdateOptions) ([]DependencyUpdate, error) {
	if o == nil {
		o = &UpdateOptions{}
	}
	if o.Version != "" {
		if o.Ref != "" {
			return nil, errors.New("cannot specify both --ref and --version")
		}
		if err := validateVersion(o.Version); err != nil {
			return nil, fmt.Errorf("invalid --version: %w", err)
		}
	}

	root, err := resolveRoot(ctx, o.Dir)
	if err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(root, "shac.textproto")
	raw, err := os.ReadFile(cfgPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("shac.textproto not found in %s", root)
	}
	if err != nil {
		return nil, err
	}
	var doc Document
	if err = parseDocument(raw, &doc); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", cfgPath, err)
	}

	selected, err := selectDepsToUpdate(&doc, o.Deps)
	if err != nil {
		return nil, err
	}
	if o.Version != "" && len(selected) != 1 {
		return nil, fmt.Errorf("--version can only be used when updating a single dependency (matched %d)", len(selected))
	}
	if len(selected) == 0 {
		return []DependencyUpdate{}, nil
	}

	ref := o.Ref
	if ref == "" {
		ref = "HEAD"
	}
	gitCmd := o.gitCommand
	if gitCmd == nil {
		gitCmd = gitReal
	}

	updates := make([]DependencyUpdate, len(selected))
	if o.Version != "" {
		d := selected[0]
		updates[0] = DependencyUpdate{
			URL:        d.Url,
			Alias:      d.Alias,
			OldVersion: d.Version,
			NewVersion: o.Version,
		}
	} else {
		// Run git ls-remote outside the caller's repo so repo-local .git/config
		// settings cannot diverge from `shac check` (which fetches in the cache dir).
		gitWorkDir, mkErr := os.MkdirTemp("", "shac-update-*")
		if mkErr != nil {
			return nil, mkErr
		}
		defer func() { _ = os.RemoveAll(gitWorkDir) }()

		eg, egCtx := errgroup.WithContext(ctx)
		eg.SetLimit(8)
		for i, d := range selected {
			eg.Go(func() error {
				sha, resolveErr := resolveRemoteRef(egCtx, gitCmd, gitWorkDir, d.Url, ref)
				if resolveErr != nil {
					return resolveErr
				}
				updates[i] = DependencyUpdate{
					URL:        d.Url,
					Alias:      d.Alias,
					OldVersion: d.Version,
					NewVersion: sha,
				}
				return nil
			})
		}
		if err = eg.Wait(); err != nil {
			return nil, err
		}
	}

	changed := make(map[string]DependencyUpdate)
	for _, u := range updates {
		if u.NewVersion != u.OldVersion {
			changed[u.URL] = u
		}
	}
	if len(changed) == 0 {
		return updates, nil
	}

	patched, err := replaceDepVersions(string(raw), changed)
	if err != nil {
		return nil, err
	}
	var verified Document
	if err = prototext.Unmarshal([]byte(patched), &verified); err != nil {
		return nil, fmt.Errorf("updated shac.textproto is invalid: %w", err)
	}
	if err = verified.Validate(); err != nil {
		return nil, fmt.Errorf("updated shac.textproto failed validation: %w", err)
	}
	wantDoc := proto.CloneOf(&doc)
	for _, d := range wantDoc.allDependencies() {
		if u, ok := changed[d.Url]; ok {
			d.Version = u.NewVersion
		}
	}
	if !proto.Equal(wantDoc, &verified) {
		return nil, errors.New("updated shac.textproto did not match expected dependency versions; update it by hand")
	}
	if err = os.WriteFile(cfgPath, []byte(patched), 0o600); err != nil {
		return nil, err
	}
	return updates, nil
}

// selectDepsToUpdate resolves optional URL/alias filters against doc. When
// names is empty, it returns all remote dependencies (skipping vendor_path and
// local_path entries). When names is non-empty, unknown, vendored, or
// local_path dependencies return an error, and duplicates are deduplicated.
func selectDepsToUpdate(doc *Document, names []string) ([]*Dependency, error) {
	all := doc.allDependencies()
	if len(names) == 0 {
		if doc.VendorPath != "" {
			return nil, nil
		}
		var out []*Dependency
		for _, d := range all {
			if d.LocalPath == "" {
				out = append(out, d)
			}
		}
		return out, nil
	}

	byName := make(map[string]*Dependency, len(all)*2)
	for _, d := range all {
		byName[d.Url] = d
		if d.Alias != "" {
			byName[d.Alias] = d
		}
	}
	seen := make(map[string]bool, len(names))
	var out []*Dependency
	for _, name := range names {
		d := byName[name]
		if d == nil {
			return nil, fmt.Errorf("unknown dependency %q", name)
		}
		if doc.VendorPath != "" {
			return nil, fmt.Errorf("dependency %q is vendored (vendor_path is set) and cannot be updated", d.Url)
		}
		if d.LocalPath != "" {
			return nil, fmt.Errorf("dependency %q uses local_path and cannot be updated", d.Url)
		}
		if seen[d.Url] {
			continue
		}
		seen[d.Url] = true
		out = append(out, d)
	}
	return out, nil
}

// resolveRemoteRef resolves ref on depURL to a 40-character lowercase hex
// commit SHA via `git ls-remote`. HEAD and refs/... are matched verbatim; short
// names match refs/heads/<ref> or refs/tags/<ref> (failing if both exist).
// Annotated tags are peeled via ^{} to their underlying commit SHA.
func resolveRemoteRef(
	ctx context.Context,
	gitCmd func(ctx context.Context, d string, args ...string) (string, error),
	dir, depURL, ref string,
) (string, error) {
	remote, err := cleanURL(depURL)
	if err != nil {
		return "", err
	}
	// Query both ref and ref^{} so annotated tags return their peeled commit
	// SHA rather than the tag object SHA (which fails `shac check` checkout
	// verification).
	var queryRefs []string
	var exactCandidates []string
	if ref == "HEAD" || strings.HasPrefix(ref, "refs/") {
		queryRefs = []string{ref, ref + "^{}"}
		exactCandidates = []string{ref}
	} else {
		branchRef := "refs/heads/" + ref
		tagRef := "refs/tags/" + ref
		queryRefs = []string{branchRef, tagRef, tagRef + "^{}"}
		exactCandidates = []string{branchRef, tagRef}
	}
	args := append([]string{"ls-remote", "--", remote}, queryRefs...)
	out, err := gitCmd(ctx, dir, args...)
	if err != nil {
		return "", fmt.Errorf("failed to resolve %s in %s: %w", ref, depURL, err)
	}

	byRefName := make(map[string]string)
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		sha, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		byRefName[strings.TrimSpace(name)] = strings.ToLower(strings.TrimSpace(sha))
	}

	type resolvedRef struct {
		name string
		sha  string
	}
	var matched []resolvedRef
	for _, cand := range exactCandidates {
		if peeled, ok := byRefName[cand+"^{}"]; ok {
			matched = append(matched, resolvedRef{name: cand, sha: peeled})
		} else if sha, ok := byRefName[cand]; ok {
			matched = append(matched, resolvedRef{name: cand, sha: sha})
		}
	}
	if len(matched) == 0 {
		return "", fmt.Errorf("ref %q not found in %s", ref, depURL)
	}
	if len(matched) > 1 {
		var names []string
		for _, m := range matched {
			names = append(names, m.name)
		}
		return "", fmt.Errorf("ambiguous ref %q in %s (matched: %s)", ref, depURL, strings.Join(names, ", "))
	}

	resolved := matched[0].sha
	if err := validateVersion(resolved); err != nil {
		return "", fmt.Errorf("resolved ref %q in %s to invalid commit SHA %q: %w", ref, depURL, resolved, err)
	}
	return resolved, nil
}

// replaceDepVersions splices each updated 40-byte commit SHA into raw in place
// while preserving all surrounding comments and formatting. Callers re-parse
// and proto.Equal-verify the result before writing it to disk.
func replaceDepVersions(raw string, changed map[string]DependencyUpdate) (string, error) {
	out := []byte(raw)
	for _, u := range changed {
		var positions []int
		for _, q := range []string{`"`, `'`} {
			lit := q + u.OldVersion + q
			for off := 0; ; {
				i := strings.Index(raw[off:], lit)
				if i < 0 {
					break
				}
				positions = append(positions, off+i+1)
				off += i + len(lit)
			}
		}
		if len(positions) != 1 {
			return "", fmt.Errorf("found %d quoted occurrences of %s's version %s in shac.textproto, want 1; update it by hand", len(positions), u.URL, u.OldVersion)
		}
		// Both versions are 40 bytes, so this edit never shifts other offsets.
		copy(out[positions[0]:], u.NewVersion)
	}
	return string(out), nil
}
