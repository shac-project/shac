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

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
	"go.fuchsia.dev/shac-project/shac/internal/execsupport"
	"go.fuchsia.dev/shac-project/shac/internal/sarif"
	"google.golang.org/protobuf/encoding/protojson"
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

func TestMainHelp(t *testing.T) {
	data := []struct {
		args []string
		want string
	}{
		{nil, "Usage of shac:\n"},
		{[]string{"shac"}, "Usage of shac:\n"},
		{[]string{"shac", "--help"}, "Usage of shac:\n"},
		{[]string{"shac", "check", "--help"}, "Usage of shac check:\n"},
		{[]string{"shac", "fix", "--help"}, "Usage of shac fix:\n"},
		{[]string{"shac", "fmt", "--help"}, "Usage of shac fmt:\n"},
		{[]string{"shac", "doc", "--help"}, "Usage of shac doc:\n"},
		{[]string{"shac", "test", "--help"}, "Usage of shac test:\n"},
		{[]string{"shac", "version", "--help"}, "Usage of shac version:\n"},
	}
	for i, line := range data {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			b := getBuf(t)
			if Main(t.Context(), line.args) == nil {
				t.Fatal("expected error")
			}
			if s := b.String(); !strings.HasPrefix(s, line.want) {
				t.Fatalf("Got:\n%q", s)
			}
		})
	}
}

type panicWrite struct{}

func (panicWrite) Write([]byte) (int, error) {
	panic("unexpected write!")
}

func getBuf(t *testing.T) *bytes.Buffer {
	old := helpOut
	t.Cleanup(func() {
		helpOut = old
	})
	b := &bytes.Buffer{}
	helpOut = b
	return b
}

func init() {
	helpOut = panicWrite{}
	// Clear all environment variables to prevent automatic reporting mode
	// selection, which can lead to inconsistent behavior depending on the
	// environment. We cannot use os.Clearenv() since it breaks testing on
	// Windows because TEMP is necessary for tests to succeed.
	os.Unsetenv("GITHUB_RUN_ID")
	os.Unsetenv("LUCI_CONTEXT")
	os.Unsetenv("TERM")
	os.Unsetenv("VSCODE_GIT_IPC_HANDLE")
}

func TestMainErr(t *testing.T) {
	t.Parallel()

	data := map[string]func(t *testing.T) (args []string, wantErr string){
		"no shac.star files": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"check", "-C", root, "--only", "foocheck"},
				fmt.Sprintf("no shac.star files found in %s", root)
		},
		"--only flag without value": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"check", "-C", root, "--only"},
				"flag needs an argument: --only"
		},
		"--diff-base flag without value": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"check", "-C", root, "--diff-base"},
				"flag needs an argument: --diff-base"
		},
		"allowlist with invalid check": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			writeFile(t, root, "shac.star", "def cb(ctx): pass\nshac.register_check(cb)")
			return []string{"check", "-C", root, "--only", "does-not-exist"},
				"check does not exist: does-not-exist"
		},
		// Simple check that `shac fmt` filters out non-formatter checks.
		"fmt with no checks to run": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			writeFile(t, root, "shac.star", ""+
				"def non_formatter(ctx):\n"+
				"    pass\n"+
				"shac.register_check(shac.check(non_formatter))\n")
			return []string{"fmt", "-C", root, "--only", "non_formatter"},
				"no checks to run"
		},
		// `shac fix` runs formatters too, and fails if findings remain.
		"fix with remaining findings": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			writeFile(t, root, "shac.star", ""+
				"def formatter(ctx):\n"+
				"    ctx.emit.finding(level = \"error\", message = \"unfixable\")\n"+
				"shac.register_check(shac.check(formatter, formatter = True))\n")
			return []string{"fix", "-C", root, "--only", "formatter"},
				"a check failed"
		},
		"invalid level": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"check", "-C", root, "--fail-level", "fatal"},
				`invalid argument "fatal" for "--fail-level" flag: invalid level value "fatal"`
		},
		"test with no test files": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"test", "-C", root},
				"no test files found"
		},
		"fmt --emit with no files": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"fmt", "--emit", "-C", root},
				"--emit requires exactly one file"
		},
		"fmt --emit with multiple files": func(t *testing.T) ([]string, string) {
			root := t.TempDir()
			return []string{"fmt", "--emit", "-C", root, "a.txt", "b.txt"},
				"--emit requires exactly one file"
		},
	}
	for name, f := range data {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args, wantErr := f(t)
			cmd := append([]string{"shac"}, args...)
			err := Main(t.Context(), cmd)
			if err == nil {
				t.Fatalf("Expected error from running %s", cmd)
			}
			if diff := cmp.Diff(wantErr, err.Error()); diff != "" {
				t.Fatalf("Wrong error (-want +got):\n%s", diff)
			}
		})
	}
}

func TestMainFix_ExitZero(t *testing.T) {
	t.Parallel()

	data := map[string]struct {
		check   string
		wantErr string
	}{
		"remaining finding": {
			check:   "    ctx.emit.finding(level = \"error\", message = \"unfixable\")\n",
			wantErr: "",
		},
		"crash": {
			check:   "    fail(\"oh no\")\n",
			wantErr: "oh no",
		},
	}
	for name, d := range data {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "shac.star", "def cb(ctx):\n"+d.check+"shac.register_check(cb)\n")
			err := Main(t.Context(), []string{"shac", "fix", "--quiet", "--exit-zero", "-C", root})
			if d.wantErr == "" {
				if err != nil {
					t.Fatalf("Main() error = %s, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), d.wantErr) {
				t.Fatalf("Main() error = %v, want error containing %q", err, d.wantErr)
			}
		})
	}
}

func TestMainTest_LUCIContextWithoutResultSink(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "foo_test.star", "def test_ok():\n    asserts.eq(1, 1)\n")
	luciCtxFile := filepath.Join(root, "luci_context.json")
	if err := os.WriteFile(luciCtxFile, []byte(`{"resultdb": {"current_invocation": {"name": "invocations/build-123"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LUCI_CONTEXT", luciCtxFile)

	if err := Main(t.Context(), []string{"shac", "test", "--quiet", "-C", root}); err != nil {
		t.Fatalf("Unexpected error from shac test with LUCI_CONTEXT: %v", err)
	}
}

func TestMainTest_JSONOutput(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "foo_test.star", ""+
		"def test_pass():\n"+
		"    print('hello')\n"+
		"    asserts.eq(1, 1)\n"+
		"\n"+
		"def test_fail():\n"+
		"    asserts.eq(1, 2)\n")

	jsonPath := filepath.Join(root, "results.json")
	err := Main(t.Context(), []string{"shac", "test", "--quiet", "--json-output", jsonPath, "-C", root})
	if !errors.Is(err, engine.ErrCheckFailed) {
		t.Fatalf("Expected ErrCheckFailed, got %v", err)
	}

	b, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatalf("Failed to read json output: %v", err)
	}
	var got []testCaseResult
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("Failed to unmarshal json output: %v\n%s", err, b)
	}
	want := []testCaseResult{
		{
			Name:      "test_fail",
			File:      "foo_test.star",
			Status:    "FAIL",
			Error:     "asserts.eq: assertion failed: got 1, want 2",
			Backtrace: "Traceback (most recent call last):\n  //foo_test.star:6:15: in test_fail\n",
		},
		{
			Name:   "test_pass",
			File:   "foo_test.star",
			Status: "PASS",
			Prints: []string{"[//foo_test.star:2] hello"},
		},
	}
	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(testCaseResult{}, "Duration")); diff != "" {
		t.Fatalf("Unexpected json results (-want +got):\n%s", diff)
	}
}

func TestMainCheck_JSONOutputNestedShacStar(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "shac.star", "def cb(ctx):\n    pass\nshac.register_check(cb)\n")
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "sub/file.txt", "old\n")
	writeFile(t, root, "sub/shac.star", ""+
		"def nested(ctx):\n"+
		"    ctx.emit.finding(\n"+
		"        level = \"error\",\n"+
		"        message = \"bad\",\n"+
		"        filepath = \"file.txt\",\n"+
		"        replacements = [\"new\\n\"],\n"+
		"    )\n"+
		"shac.register_check(nested)\n")

	jsonPath := filepath.Join(t.TempDir(), "results.json")
	err := Main(t.Context(), []string{"shac", "check", "--all", "--quiet", "--json-output", jsonPath, "-C", root})
	if !errors.Is(err, engine.ErrCheckFailed) {
		t.Fatalf("Expected ErrCheckFailed, got %v", err)
	}

	b, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc sarif.Document
	if err := protojson.Unmarshal(b, &doc); err != nil {
		t.Fatalf("Failed to unmarshal SARIF output: %v\n%s", err, b)
	}
	var gotURIs []string
	for _, run := range doc.GetRuns() {
		for _, res := range run.GetResults() {
			for _, loc := range res.GetLocations() {
				gotURIs = append(gotURIs, loc.GetPhysicalLocation().GetArtifactLocation().GetUri())
			}
			for _, fix := range res.GetFixes() {
				for _, change := range fix.GetArtifactChanges() {
					gotURIs = append(gotURIs, change.GetArtifactLocation().GetUri())
				}
			}
		}
	}
	// Paths must be relative to the project root, not to sub/, so that
	// consumers of the SARIF output can find the file.
	want := []string{"sub/file.txt", "sub/file.txt"}
	if diff := cmp.Diff(want, gotURIs); diff != "" {
		t.Fatalf("Unexpected SARIF URIs (-want +got):\n%s\n%s", diff, b)
	}
}

func initTestGit(t *testing.T, root string) func(args ...string) {
	t.Helper()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = root
		cmd.Env = append(
			os.Environ(),
			"GIT_CONFIG_NOGLOBAL=true",
			"GIT_CONFIG_NOSYSTEM=true",
			"GIT_CONFIG_GLOBAL=",
			"GIT_CONFIG_SYSTEM=",
			"HOME=",
			"XDG_CONFIG_HOME=",
			"LANG=C",
		)
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		if err := execsupport.Run(t.Context(), cmd); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, buf.String())
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	return runGit
}

func TestMain_NoUntracked(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runGit := initTestGit(t, root)
	writeFile(t, root, "tracked.txt", "initial\n")
	writeFile(t, root, "shac.star", ""+
		"def fmt_txt(ctx):\n"+
		"    for f in ctx.scm.affected_files(glob = \"*.txt\"):\n"+
		"        if f == \"untracked.txt\":\n"+
		"            fail(\"untracked.txt should have been ignored\")\n"+
		"        content = str(ctx.io.read_file(f))\n"+
		"        if content != \"good\\n\":\n"+
		"            ctx.emit.finding(\n"+
		"                level = \"error\",\n"+
		"                message = \"needs format\",\n"+
		"                filepath = f,\n"+
		"                replacements = [\"good\\n\"],\n"+
		"            )\n"+
		"shac.register_check(shac.check(fmt_txt, formatter = True))\n")
	runGit("add", "shac.star", "tracked.txt")
	runGit("commit", "-m", "Initial commit")

	writeFile(t, root, "tracked.txt", "bad\n")
	writeFile(t, root, "untracked.txt", "bad\n")

	if err := Main(t.Context(), []string{"shac", "fmt", "--quiet", "--no-untracked", "-C", root}); err != nil {
		t.Fatalf("shac fmt --no-untracked failed: %v", err)
	}
	gotTracked, err := os.ReadFile(filepath.Join(root, "tracked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotTracked) != "good\n" {
		t.Errorf("tracked.txt = %q, want %q", gotTracked, "good\n")
	}
	gotUntracked, err := os.ReadFile(filepath.Join(root, "untracked.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotUntracked) != "bad\n" {
		t.Errorf("untracked.txt was modified to %q, want %q", gotUntracked, "bad\n")
	}

	if err := Main(t.Context(), []string{"shac", "check", "--quiet", "--no-untracked", "-C", root}); err != nil {
		t.Fatalf("shac check --no-untracked failed: %v", err)
	}
	if err := Main(t.Context(), []string{"shac", "check", "--quiet", "-C", root}); err == nil {
		t.Fatal("shac check without --no-untracked unexpectedly succeeded; expected failure on untracked.txt")
	}
}

func TestMain_DiffBase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	runGit := initTestGit(t, root)
	writeFile(t, root, "shac.star", `def fmt_txt(ctx):
    for f in ctx.scm.affected_files(glob = "*.txt"):
        content = str(ctx.io.read_file(f))
        if content != "formatted\n":
            ctx.emit.finding(
                level = "error",
                message = "needs format",
                filepath = f,
                replacements = ["formatted\n"],
            )
shac.register_check(shac.check(fmt_txt, formatter = True))
`)
	writeFile(t, root, "base.txt", "formatted\n")
	runGit("add", "shac.star", "base.txt")
	runGit("commit", "-m", "Base commit")
	runGit("update-ref", "refs/remotes/origin/main", "HEAD")

	// First commit in stack leaves first.txt unformatted.
	writeFile(t, root, "first.txt", "unformatted\n")
	runGit("add", "first.txt")
	runGit("commit", "-m", "First commit")

	// Second commit in stack leaves second.txt unformatted.
	writeFile(t, root, "second.txt", "unformatted\n")
	runGit("add", "second.txt")
	runGit("commit", "-m", "Second commit")

	for _, subcmd := range []string{"fmt", "fix"} {
		writeFile(t, root, "second.txt", "unformatted\n")
		if err := Main(t.Context(), []string{"shac", subcmd, "--quiet", "--diff-base=HEAD~1", "-C", root}); err != nil {
			t.Fatalf("shac %s --diff-base=HEAD~1 failed: %v", subcmd, err)
		}
		gotFirst, err := os.ReadFile(filepath.Join(root, "first.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if string(gotFirst) != "unformatted\n" {
			t.Errorf("after %s, first.txt = %q, want %q", subcmd, gotFirst, "unformatted\n")
		}
		gotSecond, err := os.ReadFile(filepath.Join(root, "second.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if string(gotSecond) != "formatted\n" {
			t.Errorf("after %s, second.txt = %q, want %q", subcmd, gotSecond, "formatted\n")
		}
	}

	if err := Main(t.Context(), []string{"shac", "check", "--quiet", "--diff-base=HEAD~1", "-C", root}); err != nil {
		t.Fatalf("shac check --diff-base=HEAD~1 failed: %v", err)
	}
	if err := Main(t.Context(), []string{"shac", "check", "--quiet", "-C", root}); err == nil {
		t.Fatal("shac check without --diff-base unexpectedly succeeded; expected failure on first.txt")
	}
}

func writeFile(t testing.TB, root, path, content string) {
	t.Helper()
	writeFileBytes(t, root, path, []byte(content), 0o600)
}

func writeFileBytes(t testing.TB, root, path string, content []byte, perm os.FileMode) {
	t.Helper()
	abs := filepath.Join(root, path)
	if err := os.WriteFile(abs, content, perm); err != nil {
		t.Fatal(err)
	}
}
