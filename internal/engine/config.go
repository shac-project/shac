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
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
)

func (doc *Document) CheckVersion() error {
	if doc.MinShacVersion == "" {
		return nil
	}
	v := parseVersion(doc.MinShacVersion)
	if v == nil || len(v) > len(Version) {
		return errors.New("min_shac_version is invalid")
	}
	for i := range v {
		if v[i] > Version[i] {
			return fmt.Errorf("min_shac_version specifies unsupported version %q, running %s", doc.MinShacVersion, Version)
		}
		if v[i] < Version[i] {
			break
		}
	}
	return nil
}

// Validate verifies a shac.textproto document is valid.
func (doc *Document) Validate() error {
	if err := doc.CheckVersion(); err != nil {
		return err
	}
	deps := map[string]struct{}{}
	aliases := map[string]struct{}{}
	if doc.Requirements != nil {
		if len(doc.Requirements.Indirect) > 0 && len(doc.Requirements.Direct) == 0 {
			return errors.New("cannot have indirect dependency without direct one")
		}
		hasVendorPath := doc.VendorPath != ""
		for i, d := range doc.Requirements.Direct {
			if err := d.validate(hasVendorPath); err != nil {
				return fmt.Errorf("direct require block #%d: %w", i+1, err)
			}
			if _, ok := deps[d.Url]; ok {
				return fmt.Errorf("direct require block #%d: %s was already listed", i+1, d.Url)
			}
			deps[d.Url] = struct{}{}
			if d.Alias != "" {
				if _, ok := aliases[d.Alias]; ok {
					return fmt.Errorf("direct require block #%d: alias %s was already listed", i+1, d.Alias)
				}
				aliases[d.Alias] = struct{}{}
			}
		}
		for i, d := range doc.Requirements.Indirect {
			if err := d.validate(hasVendorPath); err != nil {
				return fmt.Errorf("indirect require block #%d: %w", i+1, err)
			}
			if _, ok := deps[d.Url]; ok {
				return fmt.Errorf("indirect require block #%d: %s was already listed", i+1, d.Url)
			}
			deps[d.Url] = struct{}{}
			if d.Alias != "" {
				if _, ok := aliases[d.Alias]; ok {
					return fmt.Errorf("indirect require block #%d: alias %s was already listed", i+1, d.Alias)
				}
				aliases[d.Alias] = struct{}{}
			}
		}
	}
	if doc.AllowedFindingsProperties != nil {
		names := make(map[string]bool, len(doc.AllowedFindingsProperties.Properties))
		for _, p := range doc.AllowedFindingsProperties.Properties {
			if names[p.Name] {
				return fmt.Errorf("cannot contain duplicate property name in allowed_findings_properties: %s", p.Name)
			}
			names[p.Name] = true
		}
	}
	if doc.VendorPath != "" {
		// Make sure the path exists. We currently allow paths outside the root,
		// since it's useful for local testing. This will fail to load them
		// elsewhere.
		if path.Clean(doc.VendorPath) != doc.VendorPath {
			return fmt.Errorf("vendor_path %s is not clean", doc.VendorPath)
		}
	}
	for _, v := range doc.Vars {
		if v.Name == "" {
			return fmt.Errorf("vars cannot have empty names")
		}
	}
	return nil
}

// validate verifies a shac.textproto require block is valid.
func (d *Dependency) validate(docHasVendorPath bool) error {
	if d.Url == "" {
		return errors.New("url must be set")
	}
	if _, err := cleanURL(d.Url); err != nil {
		return fmt.Errorf("url is invalid: %w", err)
	}
	if isBadAlias(d.Alias) {
		return errors.New("alias is invalid")
	}
	if d.LocalPath != "" {
		if strings.Contains(d.LocalPath, "\\") || path.IsAbs(d.LocalPath) || hasWindowsDrivePrefix(d.LocalPath) {
			return fmt.Errorf("local_path %s must be a relative slash-separated path", d.LocalPath)
		}
		if path.Clean(d.LocalPath) != d.LocalPath {
			return fmt.Errorf("local_path %s is not clean", d.LocalPath)
		}
	}
	if d.Version == "" {
		if !docHasVendorPath && d.LocalPath == "" {
			return errors.New("version must be set")
		}
		return nil
	}
	return validateVersion(d.Version)
}

var gitCommitSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validateVersion(version string) error {
	if version == "" {
		return errors.New("version must be set")
	}
	if !gitCommitSHARe.MatchString(version) {
		return errors.New("version must be a 40-character lowercase hex commit SHA")
	}
	return nil
}

// cleanURL converts a schemaless URI to a fully qualified URI. For now
// assumes HTTPS.
func cleanURL(n string) (string, error) {
	if strings.Contains(n, "\\") || strings.HasPrefix(n, "/") {
		return "", fmt.Errorf("unclean url %s", n)
	}
	u, err := url.Parse(n)
	if err != nil {
		return "", err
	}
	if u.Scheme != "" {
		return "", fmt.Errorf("unexpected scheme for %s", n)
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", fmt.Errorf("unexpected query for %s", n)
	}
	if u.Fragment != "" {
		return "", fmt.Errorf("unexpected fragment for %s", n)
	}
	if n != u.String() {
		return "", fmt.Errorf("unclean url %s", n)
	}
	u.Scheme = "https"
	// Reparse again to ensure Host and Path are correctly set.
	if u, err = url.Parse(u.String()); err != nil {
		return "", err
	}
	if u.User != nil {
		return "", fmt.Errorf("unclean url %s", n)
	}
	if u.Host == "" {
		return "", fmt.Errorf("a hostname is required; %#v", u)
	}
	if u.Host == "." || u.Host == ".." {
		return "", fmt.Errorf("unclean url %s", n)
	}
	if u.Path == "" {
		return "", errors.New("a path is required")
	}
	// Reject trailing "/", empty interior segments ("//"), and "."/".."
	// segments because package URLs map onto filesystem paths and Starlark
	// @pkg//file load syntax.
	if u.Path == "/" || path.Clean(u.Path) != u.Path {
		return "", fmt.Errorf("unclean url %s", n)
	}
	return u.String(), nil
}

// isBadAlias return true if the alias string looks invalid.
func isBadAlias(s string) bool {
	return strings.ContainsAny(s, "$^[]{}\"'\\:+*<>=.")
}

func hasWindowsDrivePrefix(p string) bool {
	return len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z'))
}
