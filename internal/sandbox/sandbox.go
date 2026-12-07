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

// Package sandbox provides capabilities for sandboxing subprocesses.
package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"go.fuchsia.dev/shac-project/shac/internal/execsupport"
)

//go:generate go run download_nsjail.go

// Mount represents a directory or file from the filesystem to mount inside the
// nsjail so that processes inside the nsjail can access it.
type Mount struct {
	// Path outside the nsjail that should be mounted inside the nsjail.
	Path string
	// Dest is the optional location to mount in the nsjail. If omitted, it will
	// be assumed to be the same as Path.
	Dest string
	// Writable controls whether the mount is writable by processes within the
	// nsjail.
	Writable bool
}

func (m Mount) dest() string {
	return cmp.Or(m.Dest, m.Path)
}

// Config represents the configuration for a sandboxed subprocess.
type Config struct {
	// The subprocess command line.
	Cmd          []string
	Cwd          string
	AllowNetwork bool
	Env          map[string]string
	Mounts       []Mount

	// Require keyed arguments.
	_ struct{}
}

type Sandbox interface {
	Command(context.Context, *Config) *exec.Cmd
}

// New constructs a platform-appropriate sandbox.
func New(tempDir string) (Sandbox, error) {
	if runtime.GOOS == "linux" && (runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64") && canUseNsjail("/proc/self/setgroups") {
		execsupport.Mu.Lock()
		defer execsupport.Mu.Unlock()
		nsjailPath := filepath.Join(tempDir, "nsjail")
		// O_CLOEXEC prevents subprocesses from inheriting the open FD. This
		// doesn't happen in production, but shac tests run many shac instances
		// in parallel in the same subprocess and it causes issues if those
		// subprocesses do forks that inherit the open FD.
		flag := os.O_WRONLY | os.O_CREATE | syscall.O_CLOEXEC
		// Executable permissions are ok.
		//#nosec CWE-276
		f, err := os.OpenFile(nsjailPath, flag, 0o700)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(nsjailExecutableBytes)
		if err2 := f.Close(); err == nil {
			err = err2
		}
		if err != nil {
			return nil, err
		}
		return nsjailSandbox{nsjailPath: nsjailPath}, nil
	} else if runtime.GOOS == "darwin" {
		return macSandbox{}, nil
	}
	// TODO(olivernewman): Provide stricter sandboxing for Windows.
	return genericSandbox{}, nil
}

// canUseNsjail reports whether the current process environment supports
// launching nsjail. When shac runs inside an outer sandbox or container that
// mounts /proc read-only (such as Fuchsia's testrunner nsjail) or omits /proc,
// nsjail cannot write to /proc/<pid>/setgroups to initialize a nested user
// namespace, so shac falls back to genericSandbox.
func canUseNsjail(procSetgroupsPath string) bool {
	//#nosec G304
	f, err := os.OpenFile(procSetgroupsPath, os.O_WRONLY, 0)
	if err == nil {
		_ = f.Close()
		return true
	}
	return !errors.Is(err, syscall.EROFS) && !errors.Is(err, fs.ErrNotExist)
}

// nsjailSandbox provides sandboxing for Linux using nsjail.
//
// TODO(olivernewman): Replace this with a solution that uses cgroups instead of
// depending on a prebuilt nsjail executable.
type nsjailSandbox struct {
	nsjailPath string
}

func (s nsjailSandbox) Command(ctx context.Context, config *Config) *exec.Cmd {
	args := []string{
		"--quiet",
		"--forward_signals",
		// Limits on file read sizes are not useful.
		"--disable_rlimits",
		"--disable_clone_newcgroup",
		// Time limits are not useful.
		"--time_limit", "0",
		"--cwd", config.Cwd,
	}
	if config.AllowNetwork {
		args = append(args, "--disable_clone_newnet")
	}
	env := config.Env
	for k, v := range env {
		args = append(args, "--env", fmt.Sprintf("%s=%s", k, v))
	}

	config.Mounts = resolveMounts(config.Cwd, config.Cmd[0], config.Mounts)

	// nsjail is strict about ordering of --bindmount flags. If /a and /a/b are
	// both to be mounted (/a might be read-only while /a/b is writable), then
	// /a must precede /a/b in the arguments.
	//
	// Additionally, nsjail creates each mount point by opening its destination
	// with O_CREAT, which follows any symlink already visible through a parent
	// mount. So if a symlink inside a mounted directory is overlaid with its
	// resolved target (e.g. /usr/bin/echo -> ../lib/cargo/bin/coreutils/echo on
	// Ubuntu 26.04), the mount containing the target (/usr/lib) must come first
	// even though it sorts after /usr/bin/echo lexicographically.
	//
	// Sorting by the number of other mounts that are strict ancestors of each
	// destination satisfies both: a parent always has fewer ancestor mounts
	// than its children, and the outermost mount containing a symlink target
	// has no ancestor mounts, while an overlaid symlink is only visible (and
	// thus only followed) if it has at least one.
	sortMountsByAncestorCount(config.Mounts)
	for _, mnt := range config.Mounts {
		flag := "--bindmount_ro"
		if mnt.Writable {
			flag = "--bindmount"
		}
		val := mnt.Path
		if mnt.Dest != "" {
			val = fmt.Sprintf("%s:%s", mnt.Path, mnt.Dest)
		}
		args = append(args, flag, val)
	}
	// Mount an ephemeral tmpfs (4 MiB in nsjail) at /dev/shm after all bind
	// mounts so it overlays any parent mount (such as / or /dev) and lets tools
	// that rely on POSIX semaphores or small shared-memory objects (such as
	// Python's multiprocessing.Pool and concurrent.futures.ProcessPoolExecutor)
	// work inside the sandbox without accessing or leaking into the host's
	// /dev/shm.
	args = append(args, "--tmpfsmount", "/dev/shm", "--")
	args = append(args, config.Cmd...)
	return exec.CommandContext(ctx, s.nsjailPath, args...)
}

// sortMountsByAncestorCount orders mounts from shallowest to deepest so parent
// mounts precede child overrides.
func sortMountsByAncestorCount(mounts []Mount) {
	ancestorCount := make(map[string]int, len(mounts))
	for _, m := range mounts {
		dest := m.dest()
		for _, other := range mounts {
			otherDest := other.dest()
			if otherDest != dest && (otherDest == "/" || strings.HasPrefix(dest, otherDest+"/")) {
				ancestorCount[dest]++
			}
		}
	}
	slices.SortFunc(mounts, func(a, b Mount) int {
		return cmp.Or(
			cmp.Compare(ancestorCount[a.dest()], ancestorCount[b.dest()]),
			cmp.Compare(a.dest(), b.dest()),
		)
	})
}

var sbplEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func quoteSBPL(s string) string {
	return `"` + sbplEscaper.Replace(s) + `"`
}

// evalSymlinksBestEffort resolves symlinks along p, including when leaf path
// components do not yet exist on disk.
func evalSymlinksBestEffort(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(resolved)
	}
	var tail []string
	cur := p
	for {
		cur = strings.TrimRight(cur, `/\`)
		i := strings.LastIndexAny(cur, `/\`)
		if i < 0 {
			return filepath.Clean(p)
		}
		tail = append(tail, cur[i+1:])
		if i == 0 {
			cur = "/"
		} else {
			cur = cur[:i]
		}
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			slices.Reverse(tail)
			parts := append([]string{filepath.Clean(resolved)}, tail...)
			return filepath.Join(parts...)
		}
	}
}

// macSandbox provides a sandbox specific to macOS using the preinstalled
// sandbox-exec tool.
//
// It restricts network access and filesystem writes. Filesystem reads outside
// configured mounts are still allowed because macOS system shims (such as
// /usr/bin/git via xcrun) dynamically open developer toolchains outside $PATH.
type macSandbox struct{}

func (s macSandbox) Command(ctx context.Context, config *Config) *exec.Cmd {
	profile := []string{
		"(version 1)",
		"(allow default)",
		"(deny file-write*)",
		"(allow file-write* (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/dtracehelper\") (subpath \"/dev/fd\"))",
	}

	idxByPath := make(map[string]int, len(config.Mounts))
	mounts := make([]Mount, 0, len(config.Mounts))
	for _, m := range config.Mounts {
		if !filepath.IsAbs(m.Path) {
			continue
		}
		if m.Dest != "" && m.Dest != m.Path {
			panic(fmt.Sprintf("macSandbox does not support remapping mount %q to %q", m.Path, m.Dest))
		}
		resolved := evalSymlinksBestEffort(m.Path)
		if idx, ok := idxByPath[resolved]; ok {
			mounts[idx].Writable = mounts[idx].Writable || m.Writable
			continue
		}
		idxByPath[resolved] = len(mounts)
		mounts = append(mounts, Mount{
			Path:     resolved,
			Writable: m.Writable,
		})
	}
	sortMountsByAncestorCount(mounts)

	var writablePaths []string
	for _, m := range mounts {
		if m.Writable {
			profile = append(profile, fmt.Sprintf("(allow file-write* (subpath %s))", quoteSBPL(m.Path)))
			writablePaths = append(writablePaths, m.Path)
			continue
		}
		for _, wp := range writablePaths {
			if wp == "/" || strings.HasPrefix(m.Path, wp+"/") {
				profile = append(profile, fmt.Sprintf("(deny file-write* (subpath %s))", quoteSBPL(m.Path)))
				break
			}
		}
	}

	if !config.AllowNetwork {
		profile = append(profile, "(deny network*)")
	}

	args := append([]string{"-p", strings.Join(profile, "\n")}, config.Cmd...)
	cmd := exec.CommandContext(ctx, "/usr/bin/sandbox-exec", args...)
	cmd.Dir = config.Cwd

	for k, v := range config.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	return cmd
}

// genericSandbox provides a limited sandbox that works on any OS.
//
// Filesystem and network access restrictions are not supported.
type genericSandbox struct{}

func (s genericSandbox) Command(ctx context.Context, config *Config) *exec.Cmd {
	cmd := exec.CommandContext(ctx, config.Cmd[0], config.Cmd[1:]...)
	cmd.Dir = config.Cwd

	for k, v := range config.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}

	// config.Mounts and config.AllowNetwork intentionally ignored.

	return cmd
}
