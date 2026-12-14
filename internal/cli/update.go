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

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	flag "github.com/spf13/pflag"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
)

var updateOut io.Writer = os.Stdout

type updateCmd struct {
	cwd        string
	ref        string
	version    string
	quiet      bool
	jsonOutput string
}

func (*updateCmd) Name() string {
	return "update"
}

func (*updateCmd) Description() string {
	return "Update pinned remote dependency versions in shac.textproto.\nOptional positional arguments (URL or alias) restrict which dependencies are updated."
}

func (c *updateCmd) SetFlags(f *flag.FlagSet) {
	f.StringVarP(&c.cwd, "cwd", "C", ".", "directory in which to run shac")
	f.StringVar(&c.ref, "ref", "", "git ref to resolve on each remote (default: HEAD); HEAD and refs/... are used as-is, short names try refs/heads then refs/tags (failing if both match), and annotated tags are peeled to their commit SHA")
	f.StringVar(&c.version, "version", "", "explicit 40-character commit SHA to pin without querying the remote (only valid when updating one dependency)")
	f.BoolVar(&c.quiet, "quiet", false, "suppress human-readable progress output")
	f.StringVar(&c.jsonOutput, "json-output", "", "path to write JSON summary of dependency updates to")
}

func (c *updateCmd) Execute(ctx context.Context, args []string) error {
	// Open the JSON output file before mutating shac.textproto so an invalid
	// --json-output path fails before leaving a half-done update on disk.
	// Avoid O_TRUNC here so a subsequent engine.Update failure does not leave
	// a 0-byte file or wipe an existing file.
	var jsonFile *os.File
	var createdJSONFile bool
	if c.jsonOutput != "" {
		var err error
		jsonFile, err = os.OpenFile(c.jsonOutput, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			jsonFile, err = os.OpenFile(c.jsonOutput, os.O_WRONLY, 0o600)
		} else if err == nil {
			createdJSONFile = true
		}
		if err != nil {
			return err
		}
		defer func() {
			if jsonFile != nil {
				_ = jsonFile.Close()
				if createdJSONFile {
					_ = os.Remove(c.jsonOutput)
				}
			}
		}()
	}

	updates, err := engine.Update(ctx, &engine.UpdateOptions{
		Dir:     c.cwd,
		Deps:    args,
		Ref:     c.ref,
		Version: c.version,
	})
	if err != nil {
		return err
	}
	if !c.quiet {
		if len(updates) == 0 {
			_, _ = fmt.Fprintln(updateOut, "no remote dependencies to update")
		}
		for _, u := range updates {
			if u.OldVersion == u.NewVersion {
				_, _ = fmt.Fprintf(updateOut, "%s: already at %s\n", u.URL, u.NewVersion[:12])
			} else {
				_, _ = fmt.Fprintf(updateOut, "%s: %s -> %s\n", u.URL, u.OldVersion[:12], u.NewVersion[:12])
			}
		}
	}
	if jsonFile != nil {
		var b []byte
		b, err = json.MarshalIndent(updates, "", "  ")
		if err != nil {
			return err
		}
		b = append(b, '\n')
		var fi fs.FileInfo
		fi, err = jsonFile.Stat()
		if err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			if err = jsonFile.Truncate(0); err != nil {
				return err
			}
		}
		if _, err = jsonFile.Write(b); err != nil {
			return err
		}
		f := jsonFile
		jsonFile = nil
		if err = f.Close(); err != nil {
			return err
		}
	}
	return nil
}
