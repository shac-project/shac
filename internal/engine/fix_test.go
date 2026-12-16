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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestFix(t *testing.T) {
	t.Parallel()

	originalLines := []string{
		"These are",
		"the contents",
		"of the file",
		"that may be modified",
	}
	// A second file that most checks leave untouched.
	otherLines := []string{
		"other file",
	}

	data := []struct {
		name string
		want []string
		// wantOther is the expected content of other.txt; nil means unchanged.
		wantOther []string
		// wantErr is the expected error message; empty means Fix() must
		// succeed.
		wantErr string
		level   Level
	}{
		{
			name: "delete_lines.star",
			want: []string{
				"These are",
				"that may be modified",
			},
		},
		{
			name: "ignored_findings.star",
			want: originalLines,
		},
		{

			name: "insert_text.star",
			want: []string{
				"These are",
				"the INSERTED contents",
				"of the file",
				"that may be modified",
			},
		},
		{
			name: "multiple_replacements_one_file.star",
			want: []string{
				"<REPL1>",
				"the contents",
				"<REPL2>",
			},
		},
		{
			// Like overlapping_findings_converge.star, plus a tracer check
			// that appends a line to other.txt every time it runs. Only the
			// check with the skipped finding is re-run in the second pass,
			// so the tracer must run exactly once.
			name: "overlapping_findings_allowlist.star",
			want: []string{
				"THESE ARE",
				"the contents",
				"UPDATED",
				"that may be modified",
			},
			wantOther: append(slices.Clone(otherLines), "TRACER"),
		},
		{
			// Two checks: a whole-file formatter and a line-range fixer. The
			// line-range finding overlaps with the whole-file finding so it
			// can't be applied in the same pass; Fix() should re-run the
			// checks and apply it in a second pass.
			name: "overlapping_findings_converge.star",
			want: []string{
				"THESE ARE",
				"the contents",
				"UPDATED",
				"that may be modified",
			},
		},
		{
			// Like overlapping_findings_converge.star, except that the
			// line-range fixer records the affected .txt files it saw in the
			// pass that applied it. No files are specified here, so the
			// second pass must still see all of them; see TestFix_NarrowsFiles
			// for the narrowed case.
			name: "overlapping_findings_files.star",
			want: []string{
				"THESE ARE",
				"the contents",
				"UPDATED file.txt other.txt",
				"that may be modified",
			},
		},
		{
			// Three checks whose skipped findings shrink from pass to pass:
			// the second pass writes the same bytes as the first, but only
			// one check is left to re-run, and the third pass applies it.
			// The repeated write must not be mistaken for a cycle.
			name: "overlapping_findings_narrowing_converges.star",
			want: []string{
				"These are",
				"the contents",
				"UPDATED",
				"that may be modified",
			},
		},
		{
			// A check whose fixes never converge: each pass appends one
			// "PASS" line and leaves one overlapping finding unapplied. The
			// file changes every pass, so Fix() must give up after
			// maxFixPasses passes and fail.
			name: "overlapping_findings_never_converge.star",
			want: append(
				slices.Clone(originalLines),
				slices.Repeat([]string{"PASS"}, maxFixPasses)...,
			),
			wantErr: fmt.Sprintf("1 finding still not fixed after %d passes due to overlap with other fixes", maxFixPasses),
		},
		{
			// A check whose whole-file replacement is a no-op and leaves one
			// overlapping finding unapplied. The second pass leaves the file
			// as the first one did, so Fix() must fail right after it rather
			// than running out maxFixPasses.
			name:    "overlapping_findings_noop.star",
			want:    originalLines,
			wantErr: "1 finding not fixed: fixes did not converge after 2 passes",
		},
		{
			// A check whose whole-file replacement toggles the first line
			// back and forth and leaves one overlapping finding unapplied.
			// The third pass leaves the file as the first one did, so Fix()
			// must fail right after it rather than running out maxFixPasses.
			name: "overlapping_findings_oscillate.star",
			want: []string{
				"THESE ARE",
				"the contents",
				"of the file",
				"that may be modified",
			},
			wantErr: "1 finding not fixed: fixes did not converge after 3 passes",
		},
		{
			// Overlapping findings in file.txt plus a single non-overlapping
			// finding in other.txt. other.txt must be fixed in the first pass
			// (the check records the pass number), and file.txt must still
			// converge.
			name: "overlapping_findings_two_files.star",
			want: []string{
				"THESE ARE",
				"the contents",
				"UPDATED",
				"that may be modified",
			},
			wantOther: append(slices.Clone(otherLines), "FIXED IN PASS 1"),
		},
		{
			name: "replace_entire_file.star",
			want: []string{
				"this text is a replacement",
				"for the entire file",
			},
		},
		{
			name: "replace_entire_file_others_ignored.star",
			want: []string{
				"this text is a replacement",
				"for the entire file",
			},
		},
		{
			name: "replace_one_full_line.star",
			want: []string{
				"These are",
				"the contents",
				"UPDATED",
				"that may be modified",
			},
		},
		{
			name: "replace_partial_line.star",
			want: []string{
				"These are",
				"the contents",
				"of UPDATED file",
				"that may be modified",
			},
		},
		{
			name:  "various_level_findings.star",
			level: Notice,
			want: []string{
				"NOTICE",
				"WARNING",
				"ERROR",
				"that may be modified",
			},
		},
	}
	want := make([]string, len(data))
	for i := range data {
		want[i] = data[i].name
	}
	_, got := enumDir(t, "fix")
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
	for i := range data {
		t.Run(data[i].name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			m, err := filepath.Glob(filepath.Join("testdata", "fix", "*"))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, root, "file.txt", strings.Join(originalLines, "\n")+"\n")
			writeFile(t, root, "other.txt", strings.Join(otherLines, "\n")+"\n")
			for _, src := range m {
				copyFile(t, root, src)
			}

			o := Options{
				Dir:        root,
				EntryPoint: data[i].name,
				FixLevel:   data[i].level,
				config:     "../config/valid.textproto",
			}
			err = Fix(t.Context(), &o, true, nil)
			if data[i].wantErr != "" {
				if err == nil {
					t.Fatalf("Expected error: %q", data[i].wantErr)
				} else if err.Error() != data[i].wantErr {
					t.Fatalf("Expected error %q, got %q", data[i].wantErr, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			checkOptionsRestored(t, &o, nil, nil)
			got := strings.Split(readFile(t, filepath.Join(root, "file.txt")), "\n")
			want := append(data[i].want, "")
			if diff := cmp.Diff(want, got); diff != "" {
				t.Fatalf("Wrong updated file lines (-want +got):\n%s", diff)
			}
			gotOther := strings.Split(readFile(t, filepath.Join(root, "other.txt")), "\n")
			wantOther := append(slices.Clone(otherLines), "")
			if data[i].wantOther != nil {
				wantOther = append(data[i].wantOther, "")
			}
			if diff := cmp.Diff(wantOther, gotOther); diff != "" {
				t.Fatalf("Wrong updated other.txt lines (-want +got):\n%s", diff)
			}
		})
	}
}

// TestFix_FixLevel verifies that only findings at or above the fix level are
// fixed.
func TestFix_FixLevel(t *testing.T) {
	t.Parallel()
	data := []struct {
		level Level
		want  []string
	}{
		{Nothing, []string{"NOTICE", "WARNING", "ERROR", "that may be modified", ""}},
		{Error, []string{"These are", "the contents", "ERROR", "that may be modified", ""}},
		{Warning, []string{"These are", "WARNING", "ERROR", "that may be modified", ""}},
	}
	for _, d := range data {
		t.Run(string(d.level), func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "file.txt", "These are\nthe contents\nof the file\nthat may be modified\n")
			copyFile(t, root, filepath.Join("testdata", "fix", "various_level_findings.star"))
			o := Options{
				Dir:        root,
				EntryPoint: "various_level_findings.star",
				FixLevel:   d.level,
				config:     "../config/valid.textproto",
			}
			if err := Fix(t.Context(), &o, true, nil); err != nil {
				t.Fatal(err)
			}
			got := strings.Split(readFile(t, filepath.Join(root, "file.txt")), "\n")
			if diff := cmp.Diff(d.want, got); diff != "" {
				t.Fatalf("Wrong updated file lines (-want +got):\n%s", diff)
			}
		})
	}
}

// reportCompletions records findings and how many times each check completed.
type reportCompletions struct {
	reportEmitNoPrint
	completions map[string]int
}

func (r *reportCompletions) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, l Level, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.completions == nil {
		r.completions = map[string]int{}
	}
	r.completions[check]++
}

func TestFix_Report(t *testing.T) {
	t.Parallel()

	data := []struct {
		name string
		// star is the content of shac.star.
		star      string
		fixLevel  Level
		failLevel Level
		// want is the expected content of file.txt after fixing.
		want string
		// wantFindings are the reported findings, as "<check>/<level>:<line>".
		wantFindings []string
		wantErr      error
	}{
		{
			// Nothing to fix, so the findings of the first and only pass are
			// reported.
			name: "nothing_to_fix",
			star: "" +
				"def unfixable(ctx):\n" +
				"    ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = 2, message = \"bad\")\n" +
				"\n" +
				"shac.register_check(unfixable)\n",
			want:         "a\nb\n",
			wantFindings: []string{"unfixable/error:2"},
			wantErr:      ErrCheckFailed,
		},
		{
			// The fixed error is not reported, but the unfixable error is, at
			// its line after the fix inserted a line above it.
			name: "remaining_error_after_fix",
			star: "" +
				"def header(ctx):\n" +
				"    if not str(ctx.io.read_file(\"file.txt\")).startswith(\"HEADER\"):\n" +
				"        ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = 1, message = \"no header\", replacements = [\"HEADER\\na\\n\"])\n" +
				"\n" +
				"def unfixable(ctx):\n" +
				"    lines = str(ctx.io.read_file(\"file.txt\")).splitlines()\n" +
				"    ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = lines.index(\"b\") + 1, message = \"bad\")\n" +
				"\n" +
				"shac.register_check(header)\n" +
				"shac.register_check(unfixable)\n",
			want:         "HEADER\na\nb\n",
			wantFindings: []string{"unfixable/error:3"},
			wantErr:      ErrCheckFailed,
		},
		{
			// header's fix introduces trailing whitespace, which trailing_ws
			// didn't report in the first pass. It must still be fixed, and
			// nothing reported.
			name: "fix_causes_new_finding",
			star: "" +
				"def header(ctx):\n" +
				"    if not str(ctx.io.read_file(\"file.txt\")).startswith(\"HEADER\"):\n" +
				"        ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = 1, message = \"no header\", replacements = [\"HEADER  \\na\\n\"])\n" +
				"\n" +
				"def trailing_ws(ctx):\n" +
				"    for i, l in enumerate(str(ctx.io.read_file(\"file.txt\")).split(\"\\n\")):\n" +
				"        if l.endswith(\" \"):\n" +
				"            ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = i + 1, message = \"trailing ws\", replacements = [l.rstrip() + \"\\n\"])\n" +
				"\n" +
				"shac.register_check(header)\n" +
				"shac.register_check(trailing_ws)\n",
			want: "HEADER\na\nb\n",
		},
		{
			// Warnings below the fix level aren't fixed, but they are reported
			// without failing.
			name: "warning_not_fixed",
			star: "" +
				"def warn(ctx):\n" +
				"    ctx.emit.finding(level = \"warning\", filepath = \"file.txt\", line = 1, message = \"meh\", replacements = [\"A\"])\n" +
				"\n" +
				"shac.register_check(warn)\n",
			fixLevel:     Error,
			want:         "a\nb\n",
			wantFindings: []string{"warn/warning:1"},
		},
		{
			// Remaining warnings fail with a warning fail level.
			name: "warning_not_fixed_fails",
			star: "" +
				"def warn(ctx):\n" +
				"    ctx.emit.finding(level = \"warning\", filepath = \"file.txt\", line = 1, message = \"meh\", replacements = [\"A\"])\n" +
				"\n" +
				"shac.register_check(warn)\n",
			fixLevel:     Error,
			failLevel:    Warning,
			want:         "a\nb\n",
			wantFindings: []string{"warn/warning:1"},
			wantErr:      ErrCheckFailed,
		},
		{
			name: "warning_fixed",
			star: "" +
				"def warn(ctx):\n" +
				"    if str(ctx.io.read_file(\"file.txt\")).startswith(\"a\"):\n" +
				"        ctx.emit.finding(level = \"warning\", filepath = \"file.txt\", line = 1, message = \"meh\", replacements = [\"A\\n\"])\n" +
				"\n" +
				"shac.register_check(warn)\n",
			want: "A\nb\n",
		},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "file.txt", "a\nb\n")
			writeFile(t, root, "shac.star", d.star)
			r := &reportCompletions{t: t}
			o := Options{
				Report:    r,
				Dir:       root,
				FixLevel:  d.fixLevel,
				FailLevel: d.failLevel,
				config:    "../config/valid.textproto",
			}
			if err := Fix(t.Context(), &o, true, nil); !errors.Is(err, d.wantErr) {
				t.Fatalf("Fix() error = %v, want %v", err, d.wantErr)
			}
			if o.Report != r {
				t.Errorf("Fix() did not restore o.Report")
			}
			if got := readFile(t, filepath.Join(root, "file.txt")); got != d.want {
				t.Errorf("file.txt = %q, want %q", got, d.want)
			}
			var gotFindings []string
			for _, f := range r.findings {
				gotFindings = append(gotFindings, fmt.Sprintf("%s/%s:%d", f.Check, f.Level, f.Span.Start.Line))
			}
			if diff := cmp.Diff(d.wantFindings, gotFindings); diff != "" {
				t.Errorf("Wrong findings (-want +got):\n%s", diff)
			}
			// Every check's results are reported exactly once.
			for check, n := range r.completions {
				if n != 1 {
					t.Errorf("check %s completed %d times, want 1", check, n)
				}
			}
		})
	}
}

// TestFix_RunCounts verifies how many times each check runs, since checks can
// be slow.
func TestFix_RunCounts(t *testing.T) {
	t.Parallel()

	fmtImpl := "" +
		"def fmt(ctx):\n" +
		"    for i, l in enumerate(str(ctx.io.read_file(\"file.txt\")).split(\"\\n\")):\n" +
		"        if l != l.rstrip():\n" +
		"            ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = i + 1, message = \"ws\", replacements = [l.rstrip() + \"\\n\"])\n"
	data := []struct {
		name string
		// file is the initial content of file.txt.
		file string
		// noFormatter omits the "fmt" formatter check.
		noFormatter bool
		// other is the implementation of the "other" check, a non-formatter.
		// It's omitted if empty.
		other string
		want  map[string]int
	}{
		{
			name: "only_formatter",
			file: "a  \n",
			want: map[string]int{"fmt": 2},
		},
		{
			name:        "only_other",
			file:        "a\n",
			noFormatter: true,
			other: "" +
				"    if not str(ctx.io.read_file(\"file.txt\")).startswith(\"H\"):\n" +
				"        ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = 1, message = \"h\", replacements = [\"H\\na\\n\"])\n",
			// Once to fix, and once more to confirm.
			want: map[string]int{"other": 2},
		},
		{
			name:  "nothing_to_fix",
			file:  "a\n",
			other: "    pass\n",
			want:  map[string]int{"fmt": 1, "other": 1},
		},
		{
			// The formatter runs again to confirm its fix, but the other
			// check only runs on the formatted file.
			name:  "formatting_only",
			file:  "a  \n",
			other: "    pass\n",
			want:  map[string]int{"fmt": 2, "other": 1},
		},
		{
			// The other check's fix adds trailing whitespace, so all the
			// checks run again after it.
			name: "other_fix",
			file: "a\n",
			other: "" +
				"    if not str(ctx.io.read_file(\"file.txt\")).startswith(\"H\"):\n" +
				"        ctx.emit.finding(level = \"error\", filepath = \"file.txt\", line = 1, message = \"h\", replacements = [\"H  \\na\\n\"])\n",
			want: map[string]int{"fmt": 3, "other": 3},
		},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "file.txt", d.file)
			star := ""
			if !d.noFormatter {
				star += fmtImpl + "shac.register_check(shac.check(fmt, formatter = True))\n"
			}
			if d.other != "" {
				star += "def other(ctx):\n" + d.other + "shac.register_check(other)\n"
			}
			writeFile(t, root, "shac.star", star)
			var mu sync.Mutex
			got := map[string]int{}
			o := Options{
				Report: &reportCompletions{t: t},
				Dir:    root,
				config: "../config/valid.textproto",
				checkStarted: func(name string) {
					mu.Lock()
					defer mu.Unlock()
					got[name]++
				},
			}
			if err := Fix(t.Context(), &o, true, nil); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(d.want, got); diff != "" {
				t.Errorf("Wrong check run counts (-want +got):\n%s", diff)
			}
		})
	}
}

func TestFix_ReportWithWriter(t *testing.T) {
	t.Parallel()
	o := Options{Report: &reportNoPrint{t: t}, Dir: t.TempDir()}
	var b strings.Builder
	err := Fix(t.Context(), &o, true, &b)
	if err == nil || err.Error() != "cannot report findings when writing fixed contents" {
		t.Fatalf("Fix() error = %v", err)
	}
}

// TestFix_NarrowsFiles verifies that when files are specified, re-run passes
// only analyze the files that had skipped findings, and that the options are
// restored afterwards even when an allowlist was given.
func TestFix_NarrowsFiles(t *testing.T) {
	t.Parallel()

	originalLines := []string{
		"These are",
		"the contents",
		"of the file",
		"that may be modified",
	}

	root := t.TempDir()
	writeFile(t, root, "file.txt", strings.Join(originalLines, "\n")+"\n")
	writeFile(t, root, "other.txt", "other file\n")
	copyFile(t, root, filepath.Join("testdata", "fix", "overlapping_findings_files.star"))

	files := []string{filepath.Join(root, "file.txt"), filepath.Join(root, "other.txt")}
	allowList := []string{"one_line", "whole_file"}
	o := Options{
		Dir:        root,
		EntryPoint: "overlapping_findings_files.star",
		Files:      files,
		Filter:     CheckFilter{AllowList: allowList},
		config:     "../config/valid.textproto",
	}
	if err := Fix(t.Context(), &o, true, nil); err != nil {
		t.Fatal(err)
	}
	checkOptionsRestored(t, &o, files, allowList)

	// Only file.txt had a skipped finding, so it must be the only affected
	// file in the second pass, when the line-range finding is applied.
	got := strings.Split(readFile(t, filepath.Join(root, "file.txt")), "\n")
	want := []string{
		"THESE ARE",
		"the contents",
		"UPDATED file.txt",
		"that may be modified",
		"",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("Wrong updated file lines (-want +got):\n%s", diff)
	}
}

func TestFix_ErrorRestoresOptions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "file.txt", "content\n")
	files := []string{filepath.Join(root, "file.txt")}
	allowList := []string{"some_check"}
	o := Options{
		Dir:        root,
		EntryPoint: "nonexistent.star",
		Files:      files,
		Filter:     CheckFilter{AllowList: allowList},
		config:     "../config/valid.textproto",
	}
	if err := Fix(t.Context(), &o, true, nil); err == nil {
		t.Fatal("expected an error from Fix() with a missing entrypoint")
	}
	checkOptionsRestored(t, &o, files, allowList)
}

// checkOptionsRestored verifies that Fix() left o.Files, o.Filter.AllowList
// and o.Report as they were before the call, since it modifies them while
// running the checks.
func checkOptionsRestored(t *testing.T, o *Options, wantFiles, wantAllowList []string) {
	t.Helper()
	if o.Report != nil {
		t.Errorf("Fix() did not reset o.Report")
	}
	if diff := cmp.Diff(wantFiles, o.Files); diff != "" {
		t.Errorf("Fix() modified o.Files (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(wantAllowList, o.Filter.AllowList); diff != "" {
		t.Errorf("Fix() modified o.Filter.AllowList (-want +got):\n%s", diff)
	}
}

func TestFixWithWriter(t *testing.T) {
	t.Parallel()

	originalLines := []string{
		"These are",
		"the contents",
		"of the file",
		"that may be modified",
	}

	root := t.TempDir()
	writeFile(t, root, "file.txt", strings.Join(originalLines, "\n")+"\n")
	copyFile(t, root, filepath.Join("testdata", "fix", "replace_one_full_line.star"))

	o := Options{
		Dir:        root,
		EntryPoint: "replace_one_full_line.star",
		config:     "../config/valid.textproto",
	}
	var b strings.Builder
	if err := Fix(t.Context(), &o, true, &b); err != nil {
		t.Fatal(err)
	}
	checkOptionsRestored(t, &o, nil, nil)

	// Verify that the file on disk was NOT modified.
	gotFile := strings.Split(readFile(t, filepath.Join(root, "file.txt")), "\n")
	wantFile := append(originalLines, "")
	if diff := cmp.Diff(wantFile, gotFile); diff != "" {
		t.Errorf("File on disk was modified but should not have been (-want +got):\n%s", diff)
	}

	// Verify that the writer contains the modified contents.
	gotWriter := strings.Split(b.String(), "\n")
	wantWriter := []string{
		"These are",
		"the contents",
		"UPDATED",
		"that may be modified",
		"",
	}
	if diff := cmp.Diff(wantWriter, gotWriter); diff != "" {
		t.Errorf("Writer contains wrong content (-want +got):\n%s", diff)
	}
}

// Not parallel and must not call t.Parallel(): it temporarily redirects
// os.Stderr to capture the info message, which would race with any test
// running concurrently.
func TestFix_NoFormatters(t *testing.T) {
	nonFormatterStar := "" +
		"def non_formatter(ctx):\n" +
		"    fail(\"non-formatter must not run\")\n" +
		"shac.register_check(shac.check(non_formatter))\n"

	data := []struct {
		name       string
		star       string
		filter     CheckFilter
		quiet      bool
		withWriter bool
		stdin      []byte
		wantOut    string
		wantStderr string
		wantErr    string
	}{
		{
			name:       "prints info message",
			star:       nonFormatterStar,
			filter:     CheckFilter{FormatterFiltering: OnlyFormatters},
			wantStderr: "no formatters to run\n",
		},
		{
			name:   "quiet suppresses info message",
			star:   nonFormatterStar,
			filter: CheckFilter{FormatterFiltering: OnlyFormatters},
			quiet:  true,
		},
		{
			name:       "emit with stdin echoes stdin unchanged",
			star:       nonFormatterStar,
			filter:     CheckFilter{FormatterFiltering: OnlyFormatters},
			withWriter: true,
			stdin:      []byte("from stdin\n"),
			wantOut:    "from stdin\n",
			wantStderr: "no formatters to run\n",
		},
		{
			name:       "emit with stdin and quiet suppresses stderr",
			star:       nonFormatterStar,
			filter:     CheckFilter{FormatterFiltering: OnlyFormatters},
			quiet:      true,
			withWriter: true,
			stdin:      []byte("from stdin\n"),
			wantOut:    "from stdin\n",
		},
		{
			name:       "emit with empty stdin echoes empty",
			star:       nonFormatterStar,
			filter:     CheckFilter{FormatterFiltering: OnlyFormatters},
			quiet:      true,
			withWriter: true,
			stdin:      []byte{},
			wantOut:    "",
		},
		{
			name:       "emit without stdin echoes file unchanged",
			star:       nonFormatterStar,
			filter:     CheckFilter{FormatterFiltering: OnlyFormatters},
			quiet:      true,
			withWriter: true,
			wantOut:    "on disk\n",
		},
		{
			name: "allowlist selecting only non-formatter still errors",
			star: nonFormatterStar,
			filter: CheckFilter{
				FormatterFiltering: OnlyFormatters,
				AllowList:          []string{"non_formatter"},
			},
			wantErr: "no checks to run",
		},
		{
			name: "invalid allowlist still errors",
			star: nonFormatterStar,
			filter: CheckFilter{
				FormatterFiltering: OnlyFormatters,
				AllowList:          []string{"does-not-exist"},
			},
			wantErr: "check does not exist: does-not-exist",
		},
		{
			name:    "zero registered checks still errors",
			star:    "",
			filter:  CheckFilter{FormatterFiltering: OnlyFormatters},
			wantErr: "did you forget to call shac.register_check?",
		},
		{
			name: "all checks denied with AllChecks still errors",
			star: nonFormatterStar,
			filter: CheckFilter{
				FormatterFiltering: AllChecks,
				DenyList:           []string{"non_formatter"},
			},
			wantErr: "no checks to run",
		},
	}

	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			root := resolvedTempDir(t)
			filePath := filepath.Join(root, "file.txt")
			writeFile(t, root, "file.txt", "on disk\n")
			writeFile(t, root, "shac.star", d.star)

			stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			origStderr := os.Stderr
			os.Stderr = stderr
			t.Cleanup(func() {
				os.Stderr = origStderr
				stderr.Close()
			})

			o := Options{
				Dir:    root,
				Filter: d.filter,
				Stdin:  d.stdin,
				config: "../config/valid.textproto",
			}
			var out *strings.Builder
			if d.withWriter {
				o.Files = []string{filePath}
				out = &strings.Builder{}
				err = Fix(t.Context(), &o, d.quiet, out)
			} else {
				err = Fix(t.Context(), &o, d.quiet, nil)
			}
			os.Stderr = origStderr
			if syncErr := stderr.Sync(); syncErr != nil {
				t.Fatal(syncErr)
			}

			if d.wantErr != "" {
				if err == nil {
					t.Fatalf("Fix() error = nil, want %q", d.wantErr)
				}
				if diff := cmp.Diff(d.wantErr, err.Error()); diff != "" {
					t.Errorf("Wrong error (-want +got):\n%s", diff)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fix() error = %v, want nil", err)
			}
			if diff := cmp.Diff(d.wantStderr, readFile(t, stderr.Name())); diff != "" {
				t.Errorf("Wrong stderr (-want +got):\n%s", diff)
			}
			if out != nil {
				if diff := cmp.Diff(d.wantOut, out.String()); diff != "" {
					t.Errorf("Wrong writer output (-want +got):\n%s", diff)
				}
			}
			if got := readFile(t, filePath); got != "on disk\n" {
				t.Errorf("File on disk was modified: %q", got)
			}
		})
	}
}

// Not parallel and must not call t.Parallel(): it temporarily redirects
// os.Stderr to capture the warning, which would race with any test running
// concurrently.
func TestFixWithWriter_Overlap(t *testing.T) {
	originalLines := []string{
		"These are",
		"the contents",
		"of the file",
		"that may be modified",
	}

	root := t.TempDir()
	writeFile(t, root, "file.txt", strings.Join(originalLines, "\n")+"\n")
	copyFile(t, root, filepath.Join("testdata", "fix", "overlapping_findings_converge.star"))

	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	origStderr := os.Stderr
	os.Stderr = stderr
	t.Cleanup(func() {
		os.Stderr = origStderr
		stderr.Close()
	})

	o := Options{
		Dir:        root,
		EntryPoint: "overlapping_findings_converge.star",
		config:     "../config/valid.textproto",
	}
	var b strings.Builder
	if err := Fix(t.Context(), &o, true, &b); err != nil {
		t.Fatal(err)
	}
	os.Stderr = origStderr
	if err := stderr.Sync(); err != nil {
		t.Fatal(err)
	}

	// Verify that the file on disk was NOT modified.
	gotFile := strings.Split(readFile(t, filepath.Join(root, "file.txt")), "\n")
	wantFile := append(originalLines, "")
	if diff := cmp.Diff(wantFile, gotFile); diff != "" {
		t.Errorf("File on disk was modified but should not have been (-want +got):\n%s", diff)
	}

	// Only the whole-file replacement is applied: with a writer the checks
	// are not re-run, since they would see the unmodified file. The output
	// must be written exactly once.
	gotWriter := strings.Split(b.String(), "\n")
	wantWriter := []string{
		"THESE ARE",
		"the contents",
		"of the file",
		"that may be modified",
		"",
	}
	if diff := cmp.Diff(wantWriter, gotWriter); diff != "" {
		t.Errorf("Writer contains wrong content (-want +got):\n%s", diff)
	}

	// The skipped finding is reported even in quiet mode.
	wantStderr := "1 finding not applied due to overlap with other fixes; apply the emitted fixes and run again\n"
	if diff := cmp.Diff(wantStderr, readFile(t, stderr.Name())); diff != "" {
		t.Errorf("Wrong stderr (-want +got):\n%s", diff)
	}
}

// TestFixWithWriter_Stdin verifies that formatting contents from stdin ignores
// the file's contents on disk, including in subprocesses that read the file,
// as when `jj fix` formats a file from an older commit.
func TestFixWithWriter_Stdin(t *testing.T) {
	t.Parallel()
	data := []struct {
		name  string
		stdin string
		want  string
	}{
		{
			name:  "fixed",
			stdin: "from stdin\n",
			want:  "FROM STDIN\n",
		},
		{
			name:  "nothing to fix",
			stdin: "ALREADY FORMATTED\n",
			want:  "ALREADY FORMATTED\n",
		},
		{
			name:  "empty",
			stdin: "",
			want:  "",
		},
	}
	// Passes through the environment variables that `go run` needs.
	config, err := filepath.Abs(filepath.Join("testdata", "print", "shac.textproto"))
	if err != nil {
		t.Fatal(err)
	}
	for _, git := range []bool{true, false} {
		for _, d := range data {
			t.Run(fmt.Sprintf("%s/git=%t", d.name, git), func(t *testing.T) {
				t.Parallel()
				root := resolvedTempDir(t)
				writeFile(t, root, "a/b/file.txt", "on disk\n")
				// The check fails unless it can see this file next to file.txt.
				writeFile(t, root, "a/b/sibling.txt", "")
				copyFile(t, root, filepath.Join("testdata", "fix_stdin", "uppercase_with_subprocess.star"))
				copyFile(t, root, filepath.Join("testdata", "fix_stdin", "print_file.go"))
				if git {
					initGit(t, root)
					runGit(t, root, "add", ".")
					runGit(t, root, "commit", "-m", "Initial commit")
				}

				o := Options{
					Dir:        root,
					EntryPoint: "uppercase_with_subprocess.star",
					Files:      []string{filepath.Join(root, "a", "b", "file.txt")},
					Recurse:    true,
					Stdin:      []byte(d.stdin),
					config:     config,
				}
				var b strings.Builder
				if err := Fix(t.Context(), &o, true, &b); err != nil {
					t.Fatal(err)
				}
				if diff := cmp.Diff(d.want, b.String()); diff != "" {
					t.Errorf("Writer contains wrong content (-want +got):\n%s", diff)
				}
				if got := readFile(t, filepath.Join(root, "a", "b", "file.txt")); got != "on disk\n" {
					t.Errorf("File on disk was modified: %q", got)
				}
			})
		}
	}
}

func TestFix_StdinWithoutWriter(t *testing.T) {
	t.Parallel()
	o := Options{Dir: t.TempDir(), Stdin: []byte("content\n")}
	err := Fix(t.Context(), &o, true, nil)
	if err == nil || err.Error() != "cannot fix contents from stdin without writing fixed contents" {
		t.Fatalf("Fix() error = %v", err)
	}
}

func singleEditFix(check string, span Span, replacement string) findingToFix {
	return findingToFix{
		check: check,
		edits: []Edit{{Span: span, Replacement: replacement}},
	}
}

func TestApplyReplacements_TieBreaking(t *testing.T) {
	t.Parallel()
	content := "one\ntwo\n"
	tests := []struct {
		name        string
		a, b        findingToFix
		wantContent string
		wantSkipped []string
	}{
		{
			name:        "by start col",
			a:           singleEditFix("z", Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 4}}, "ONE"),
			b:           singleEditFix("a", Span{Start: Cursor{Line: 1, Col: 2}, End: Cursor{Line: 1, Col: 4}}, "NE"),
			wantContent: "ONE\ntwo\n",
			wantSkipped: []string{"a"},
		},
		{
			name:        "by end line",
			a:           singleEditFix("z", Span{Start: Cursor{Line: 1}, End: Cursor{Line: 1}}, "ONE\n"),
			b:           singleEditFix("a", Span{Start: Cursor{Line: 1}, End: Cursor{Line: 2}}, "BOTH\n"),
			wantContent: "ONE\ntwo\n",
			wantSkipped: []string{"a"},
		},
		{
			name:        "whole-file finding beats single line",
			a:           singleEditFix("z", Span{}, "WHOLE\n"),
			b:           singleEditFix("a", Span{Start: Cursor{Line: 1}}, "ONE\n"),
			wantContent: "WHOLE\n",
			wantSkipped: []string{"a"},
		},
		{
			name:        "by end col against implicit end of line",
			a:           singleEditFix("z", Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 2}}, "O"),
			b:           singleEditFix("a", Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1}}, "ONE\n"),
			wantContent: "One\ntwo\n",
			wantSkipped: []string{"a"},
		},
		{
			name:        "by check name",
			a:           singleEditFix("alpha", Span{Start: Cursor{Line: 1}}, "ALPHA\n"),
			b:           singleEditFix("beta", Span{Start: Cursor{Line: 1}}, "BETA\n"),
			wantContent: "ALPHA\ntwo\n",
			wantSkipped: []string{"beta"},
		},
		{
			name:        "by check name with implicit vs explicit end line",
			a:           singleEditFix("alpha", Span{Start: Cursor{Line: 1}, End: Cursor{Line: 1}}, "ALPHA\n"),
			b:           singleEditFix("beta", Span{Start: Cursor{Line: 1}}, "BETA\n"),
			wantContent: "ALPHA\ntwo\n",
			wantSkipped: []string{"beta"},
		},
		{
			name:        "by check name with implicit vs explicit end col",
			a:           singleEditFix("alpha", Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 5}}, "ALPHA\n"),
			b:           singleEditFix("beta", Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1}}, "BETA\n"),
			wantContent: "ALPHA\ntwo\n",
			wantSkipped: []string{"beta"},
		},
		{
			name:        "by replacement",
			a:           singleEditFix("same", Span{Start: Cursor{Line: 1}}, "FIRST\n"),
			b:           singleEditFix("same", Span{Start: Cursor{Line: 1}}, "SECOND\n"),
			wantContent: "FIRST\ntwo\n",
			wantSkipped: []string{"same"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, order := range [][]findingToFix{{tc.a, tc.b}, {tc.b, tc.a}} {
				got, res, err := applyReplacements(content, slices.Clone(order))
				if err != nil {
					t.Fatalf("applyReplacements() error = %v", err)
				}
				if got != tc.wantContent {
					t.Errorf("applyReplacements(%v) = %q, want %q", order, got, tc.wantContent)
				}
				if diff := cmp.Diff(tc.wantSkipped, res.skippedChecks); diff != "" {
					t.Errorf("skippedChecks mismatch (-want +got):\n%s", diff)
				}
			}
		})
	}
}

func TestApplyReplacements_Bounds(t *testing.T) {
	t.Parallel()
	content := "one\ntwo\n"
	tests := []struct {
		name    string
		span    Span
		want    string
		wantErr string
	}{
		{
			name:    "line beyond end of file",
			span:    Span{Start: Cursor{Line: 5}, End: Cursor{Line: 5}},
			wantErr: `check "alice" emitted finding with span (lines 5-5) beyond end of file (2 lines)`,
		},
		{
			name:    "line beyond end of file without end line",
			span:    Span{Start: Cursor{Line: 5}},
			wantErr: `check "alice" emitted finding with span (lines 5-5) beyond end of file (2 lines)`,
		},
		{
			name:    "column beyond end of line",
			span:    Span{Start: Cursor{Line: 1, Col: 10}, End: Cursor{Line: 1, Col: 11}},
			wantErr: `check "alice" emitted finding with column out of bounds on lines 1-1`,
		},
		{
			name: "insertion at end of file",
			span: Span{Start: Cursor{Line: 3, Col: 1}},
			want: "one\ntwo\nx",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			got, _, err := applyReplacements(content, []findingToFix{
				singleEditFix("alice", test.span, "x"),
			})
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Errorf("applyReplacements(%q, %+v) error = %v, want %q", content, test.span, err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("applyReplacements(%q, %+v) error = %v", content, test.span, err)
			}
			if got != test.want {
				t.Errorf("applyReplacements(%q, %+v) = %q, want %q", content, test.span, got, test.want)
			}
		})
	}
}

func TestFindingCollector_Logging(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var buf strings.Builder
	fc := newFindingCollector(Notice, false, false)
	fc.out = &buf

	fc.Print(ctx, "my_check", "shac.star", 10, "hello from check")
	fc.Print(ctx, "", "common.star", 5, "hello from load")

	start := time.Now()
	fc.CheckCompleted(ctx, "clean_check", start, 12300*time.Microsecond, Nothing, nil)

	if err := fc.EmitFinding(ctx, "one_fix", Error, "msg", "", "a.txt", Span{Start: Cursor{Line: 1}}, []string{"x"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	fc.CheckCompleted(ctx, "one_fix", start, 45*time.Millisecond, Error, nil)

	if err := fc.EmitFinding(ctx, "two_fixes", Warning, "msg1", "", "a.txt", Span{Start: Cursor{Line: 1}}, []string{"x"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := fc.EmitFinding(ctx, "two_fixes", Warning, "msg2", "", "a.txt", Span{Start: Cursor{Line: 2}}, []string{"y"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	fc.CheckCompleted(ctx, "two_fixes", start, 120*time.Millisecond, Warning, nil)

	fc.CheckCompleted(ctx, "broken_check", start, 5*time.Millisecond, Error, errors.New("boom"))

	want := strings.Join([]string{
		"- my_check [shac.star:10] hello from check",
		"[common.star:5] hello from load",
		"- clean_check (all good in 12ms)",
		"- one_fix (1 finding to fix in 45ms)",
		"- two_fixes (2 findings to fix in 120ms)",
		"- broken_check (error in 5ms): boom",
		"",
	}, "\n")
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Errorf("findingCollector output mismatch (-want +got):\n%s", diff)
	}
}

func TestApplyReplacements_MultiEdit(t *testing.T) {
	t.Parallel()

	t.Run("distant edits allow independent finding in between", func(t *testing.T) {
		t.Parallel()
		content := "line1\nline2\nline3\nline4\nline5\n"
		findings := []findingToFix{
			{
				check: "outer",
				// Deliberately unsorted to verify canonical ordering.
				edits: []Edit{
					{Span: Span{Start: Cursor{Line: 5, Col: 1}, End: Cursor{Line: 5, Col: 6}}, Replacement: "FIVE"},
					{Span: Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 1}}, Replacement: "header\n"},
				},
			},
			singleEditFix("middle", Span{Start: Cursor{Line: 3}}, "THREE\n"),
		}
		got, res, err := applyReplacements(content, findings)
		if err != nil {
			t.Fatal(err)
		}
		want := "header\nline1\nline2\nTHREE\nline4\nFIVE\n"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if res.numFixed != 2 || res.numSkipped != 0 {
			t.Errorf("got numFixed=%d numSkipped=%d, want 2, 0", res.numFixed, res.numSkipped)
		}
	})

	t.Run("same-line adjacent, insertions, and multiline replacements", func(t *testing.T) {
		t.Parallel()
		content := "abcdef\n"
		findings := []findingToFix{
			{
				check: "same_line",
				edits: []Edit{
					{Span: Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 1}}, Replacement: "["},
					{Span: Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 4}}, Replacement: "X\nY"},
					{Span: Span{Start: Cursor{Line: 1, Col: 4}, End: Cursor{Line: 1, Col: 4}}, Replacement: "|"},
					{Span: Span{Start: Cursor{Line: 1, Col: 4}, End: Cursor{Line: 1, Col: 7}}, Replacement: "P\nQ"},
					{Span: Span{Start: Cursor{Line: 1, Col: 7}, End: Cursor{Line: 1, Col: 7}}, Replacement: "]"},
				},
			},
		}
		got, res, err := applyReplacements(content, findings)
		if err != nil {
			t.Fatal(err)
		}
		want := "[X\nY|P\nQ]\n"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if res.numFixed != 1 || res.numSkipped != 0 {
			t.Errorf("got numFixed=%d numSkipped=%d, want 1, 0", res.numFixed, res.numSkipped)
		}
	})

	t.Run("multiline edits touching at same cursor and EOF insertion", func(t *testing.T) {
		t.Parallel()
		content := "abcdef\nghijkl\nmnopqr\n"
		findings := []findingToFix{
			{
				check: "ml",
				edits: []Edit{
					{Span: Span{Start: Cursor{Line: 1, Col: 3}, End: Cursor{Line: 2, Col: 3}}, Replacement: "111"},
					{Span: Span{Start: Cursor{Line: 2, Col: 3}, End: Cursor{Line: 2, Col: 5}}, Replacement: "222\n333"},
					{Span: Span{Start: Cursor{Line: 3}}, Replacement: "LAST\n"},
					{Span: Span{Start: Cursor{Line: 4, Col: 1}, End: Cursor{Line: 4, Col: 1}}, Replacement: "EOF"},
				},
			},
		}
		got, res, err := applyReplacements(content, findings)
		if err != nil {
			t.Fatal(err)
		}
		want := "ab111222\n333kl\nLAST\nEOF"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if res.numFixed != 1 || res.numSkipped != 0 {
			t.Errorf("got numFixed=%d numSkipped=%d, want 1, 0", res.numFixed, res.numSkipped)
		}
	})

	t.Run("non-ASCII UTF-8 byte columns on same line", func(t *testing.T) {
		t.Parallel()
		// "hi " (3) + "🚨" (4 -> cols 4..8) + " and " (5 -> cols 8..13) + "🔥" (4 -> cols 13..17) + " end\n"
		content := "hi 🚨 and 🔥 end\n"
		findings := []findingToFix{
			{
				check: "emoji",
				edits: []Edit{
					{Span: Span{Start: Cursor{Line: 1, Col: 4}, End: Cursor{Line: 1, Col: 8}}, Replacement: "WARN"},
					{Span: Span{Start: Cursor{Line: 1, Col: 13}, End: Cursor{Line: 1, Col: 17}}, Replacement: "HOT"},
					{Span: Span{Start: Cursor{Line: 1, Col: 18}, End: Cursor{Line: 1, Col: 18}}, Replacement: "🎉"},
				},
			},
		}
		got, _, err := applyReplacements(content, findings)
		if err != nil {
			t.Fatal(err)
		}
		want := "hi WARN and HOT 🎉end\n"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("all-or-nothing 3-finding conflict does not block third finding", func(t *testing.T) {
		t.Parallel()
		var sb strings.Builder
		for i := 1; i <= 20; i++ {
			fmt.Fprintf(&sb, "line%02d\n", i)
		}
		content := sb.String()

		// F1 sorts first (line 1), occupying lines 1 and 20.
		// F2 sorts BEFORE F3 (line 10 col 1-5 < line 10 col 5-7), but F2's
		// second edit conflicts with F1 on line 20. F2 must be skipped
		// all-or-nothing without reserving line 10, so F3 applies in pass 1.
		f1 := findingToFix{
			check: "f1",
			edits: []Edit{
				{Span: Span{Start: Cursor{Line: 1}}, Replacement: "F1_TOP\n"},
				{Span: Span{Start: Cursor{Line: 20, Col: 1}, End: Cursor{Line: 20, Col: 5}}, Replacement: "F1__"},
			},
		}
		f2 := findingToFix{
			check: "f2",
			edits: []Edit{
				{Span: Span{Start: Cursor{Line: 10, Col: 1}, End: Cursor{Line: 10, Col: 5}}, Replacement: "F2__"},
				{Span: Span{Start: Cursor{Line: 20, Col: 5}, End: Cursor{Line: 20, Col: 7}}, Replacement: "99"},
			},
		}
		f3 := singleEditFix("f3", Span{Start: Cursor{Line: 10, Col: 5}, End: Cursor{Line: 10, Col: 7}}, "XX")

		perms := [][]findingToFix{
			{f1, f2, f3},
			{f1, f3, f2},
			{f2, f1, f3},
			{f2, f3, f1},
			{f3, f1, f2},
			{f3, f2, f1},
		}
		want := strings.Replace(content, "line01\n", "F1_TOP\n", 1)
		want = strings.Replace(want, "line10\n", "lineXX\n", 1)
		want = strings.Replace(want, "line20\n", "F1__20\n", 1)
		for idx, p := range perms {
			got, res, err := applyReplacements(content, p)
			if err != nil {
				t.Fatalf("perm %d: unexpected error: %v", idx, err)
			}
			if got != want {
				t.Errorf("perm %d: content mismatch (-want +got):\n%s", idx, cmp.Diff(want, got))
			}
			if res.numFixed != 2 || res.numSkipped != 1 || cmp.Diff([]string{"f2"}, res.skippedChecks) != "" {
				t.Errorf("perm %d: got res=%+v, want numFixed=2 numSkipped=1 skippedChecks=[f2]", idx, res)
			}
		}
	})

	t.Run("whole-file edit and multi-edit tie-breaking", func(t *testing.T) {
		t.Parallel()
		content := "a\nb\nc\n"
		whole := findingToFix{check: "z", edits: []Edit{{Replacement: "WHOLE\n"}}}
		multi := findingToFix{
			check: "a",
			edits: []Edit{
				{Span: Span{Start: Cursor{Line: 1}}, Replacement: "A\n"},
				{Span: Span{Start: Cursor{Line: 3}}, Replacement: "C\n"},
			},
		}
		for _, order := range [][]findingToFix{{whole, multi}, {multi, whole}} {
			got, res, err := applyReplacements(content, order)
			if err != nil {
				t.Fatal(err)
			}
			if got != "WHOLE\n" || cmp.Diff([]string{"a"}, res.skippedChecks) != "" {
				t.Errorf("got (%q, %v), want (%q, [a])", got, res.skippedChecks, "WHOLE\n")
			}
		}

		// Two multi-edit findings with same first edit break ties by second edit.
		m1 := findingToFix{
			check: "z",
			edits: []Edit{
				{Span: Span{Start: Cursor{Line: 2}}, Replacement: "B1\n"},
				{Span: Span{Start: Cursor{Line: 1}}, Replacement: "A1\n"},
			},
		}
		m2 := findingToFix{
			check: "a",
			edits: []Edit{
				{Span: Span{Start: Cursor{Line: 1}}, Replacement: "A2\n"},
				{Span: Span{Start: Cursor{Line: 3}}, Replacement: "C2\n"},
			},
		}
		for _, order := range [][]findingToFix{{m1, m2}, {m2, m1}} {
			got, res, err := applyReplacements(content, order)
			if err != nil {
				t.Fatal(err)
			}
			if got != "A1\nB1\nc\n" || cmp.Diff([]string{"a"}, res.skippedChecks) != "" {
				t.Errorf("got (%q, %v), want (%q, [a])", got, res.skippedChecks, "A1\nB1\nc\n")
			}
		}
	})

	t.Run("bounds checked for all edits even when earlier edit is valid or conflicting", func(t *testing.T) {
		t.Parallel()
		content := "one\ntwo\n"
		// Second edit has line beyond EOF, even though edit 0 overlaps "first".
		_, _, err := applyReplacements(content, []findingToFix{
			singleEditFix("first", Span{Start: Cursor{Line: 1}}, "ONE\n"),
			{
				check: "bad_line",
				edits: []Edit{
					{Span: Span{Start: Cursor{Line: 1}}, Replacement: "X\n"},
					{Span: Span{Start: Cursor{Line: 10}}, Replacement: "Y\n"},
				},
			},
		})
		wantLineErr := `check "bad_line" emitted finding with span (lines 10-10) beyond end of file (2 lines)`
		if err == nil || err.Error() != wantLineErr {
			t.Errorf("got err=%v, want %q", err, wantLineErr)
		}

		// Second edit has column beyond EOL.
		_, _, err = applyReplacements(content, []findingToFix{
			{
				check: "bad_col",
				edits: []Edit{
					{Span: Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 2}}, Replacement: "O"},
					{Span: Span{Start: Cursor{Line: 2, Col: 1}, End: Cursor{Line: 2, Col: 50}}, Replacement: "T"},
				},
			},
		})
		wantColErr := `check "bad_col" emitted finding with column out of bounds on lines 2-2`
		if err == nil || err.Error() != wantColErr {
			t.Errorf("got err=%v, want %q", err, wantColErr)
		}
	})

	t.Run("same normalized zero-length EOF span orders deterministically by replacement", func(t *testing.T) {
		t.Parallel()
		content := "one\ntwo\n"
		// On the empty trailing line 3, an implicit-EOL edit (line 3) and a
		// zero-length insertion (3:1-3:1) both normalize to [3:1, 3:1).
		eA := Edit{Span: Span{Start: Cursor{Line: 3}, End: Cursor{Line: 3}}, Replacement: "A"}
		eB := Edit{Span: Span{Start: Cursor{Line: 3, Col: 1}, End: Cursor{Line: 3, Col: 1}}, Replacement: "B"}
		for _, order := range [][]Edit{{eA, eB}, {eB, eA}} {
			got, _, err := applyReplacements(content, []findingToFix{{check: "eof", edits: order}})
			if err != nil {
				t.Fatal(err)
			}
			if got != "one\ntwo\nAB" {
				t.Errorf("order %+v: got %q, want %q", order, got, "one\ntwo\nAB")
			}
		}
	})
}

func TestFix_MultiEdit_Convergence(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var sb strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&sb, "line%02d\n", i)
	}
	writeFile(t, root, "file.txt", sb.String())
	writeFile(t, root, "shac.star", `
def f1(ctx):
    lines = str(ctx.io.read_file("file.txt")).splitlines()
    if lines[0] == "line01":
        ctx.emit.finding(
            level = "error",
            message = "f1",
            filepath = "file.txt",
            line = 1,
            edits = [
                shac.edit("F1_TOP\n", line = 1),
                shac.edit("F1__", line = 20, col = 1, end_col = 5),
            ],
        )

def f2(ctx):
    lines = str(ctx.io.read_file("file.txt")).splitlines()
    if lines[9].startswith("line"):
        ctx.emit.finding(
            level = "error",
            message = "f2",
            filepath = "file.txt",
            line = 10,
            edits = [
                shac.edit("F2__", line = 10, col = 1, end_col = 5),
                shac.edit("99", line = 20, col = 5, end_col = 7),
            ],
        )

def f3(ctx):
    lines = str(ctx.io.read_file("file.txt")).splitlines()
    if lines[9].endswith("10"):
        ctx.emit.finding(
            level = "error",
            message = "f3",
            filepath = "file.txt",
            line = 10,
            edits = [
                shac.edit("XX", line = 10, col = 5, end_col = 7),
            ],
        )

shac.register_check(f1)
shac.register_check(f2)
shac.register_check(f3)
`)

	var mu sync.Mutex
	runs := map[string]int{}
	o := Options{
		Dir:    root,
		config: "../config/valid.textproto",
		checkStarted: func(name string) {
			mu.Lock()
			defer mu.Unlock()
			runs[name]++
		},
	}
	if err := Fix(t.Context(), &o, true, nil); err != nil {
		t.Fatalf("Fix() failed: %v", err)
	}
	gotBytes, err := os.ReadFile(filepath.Join(root, "file.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(sb.String(), "line01\n", "F1_TOP\n", 1)
	want = strings.Replace(want, "line10\n", "F2__XX\n", 1)
	want = strings.Replace(want, "line20\n", "F1__99\n", 1)
	if diff := cmp.Diff(want, string(gotBytes)); diff != "" {
		t.Errorf("file.txt mismatch (-want +got):\n%s", diff)
	}
	// F1 and F3 apply in pass 1; only F2 is re-run in pass 2.
	wantRuns := map[string]int{"f1": 1, "f2": 2, "f3": 1}
	if diff := cmp.Diff(wantRuns, runs); diff != "" {
		t.Errorf("check run counts mismatch (-want +got):\n%s", diff)
	}
}

func TestFix_MultiEdit_MoreThanFivePasses(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// 7 findings all inserting an import on line 1 while editing distinct lines
	// serialize across 7 passes (exceeding the old maxFixPasses = 5 limit).
	writeFile(t, root, "file.py", "a\nb\nc\nd\ne\nf\ng\n")
	writeFile(t, root, "shac.star", `
def add_imports(ctx):
    lines = str(ctx.io.read_file("file.py")).splitlines()
    for name in ("a", "b", "c", "d", "e", "f", "g"):
        imp = "import " + name
        if imp not in lines:
            idx = lines.index(name) + 1
            ctx.emit.finding(
                level = "error",
                message = "missing " + imp,
                filepath = "file.py",
                line = idx,
                edits = [
                    shac.edit(imp + "\n", line = 1, col = 1, end_col = 1),
                    shac.edit(name + ".run()\n", line = idx),
                ],
            )

shac.register_check(add_imports)
`)
	if err := Fix(t.Context(), &Options{Dir: root, config: "../config/valid.textproto"}, true, nil); err != nil {
		t.Fatalf("Fix() failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(root, "file.py"))
	if err != nil {
		t.Fatal(err)
	}
	want := "import g\nimport f\nimport e\nimport d\nimport c\nimport b\nimport a\n" +
		"a.run()\nb.run()\nc.run()\nd.run()\ne.run()\nf.run()\ng.run()\n"
	if diff := cmp.Diff(want, string(got)); diff != "" {
		t.Errorf("file.py mismatch (-want +got):\n%s", diff)
	}
}

func TestFix_MultiEdit_FormatterAndFixLevel(t *testing.T) {
	t.Parallel()

	star := `
def fmt_multi(ctx):
    text = str(ctx.io.read_file("file.txt"))
    if text == "a=1\nb=2\n":
        # Omit message on formatter=True check with edits.
        ctx.emit.finding(
            level = "error",
            filepath = "file.txt",
            edits = [
                shac.edit(" = ", line = 1, col = 2, end_col = 3),
                shac.edit(" = ", line = 2, col = 2, end_col = 3),
            ],
        )

def lint_notice(ctx):
    text = str(ctx.io.read_file("file.txt"))
    if "b = 2" in text:
        ctx.emit.finding(
            level = "notice",
            message = "optional rename",
            filepath = "file.txt",
            edits = [shac.edit("B", line = 2, col = 1, end_col = 2)],
        )
    # Empty edits list should never be collected as a fix.
    ctx.emit.finding(
        level = "warning",
        message = "no edits",
        filepath = "file.txt",
        edits = [],
    )

shac.register_check(shac.check(fmt_multi, formatter = True))
shac.register_check(lint_notice)
`

	t.Run("shac fmt --emit with stdin", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "file.txt", "on disk\n")
		writeFile(t, root, "shac.star", star)
		var out strings.Builder
		o := Options{
			Dir:    root,
			config: "../config/valid.textproto",
			Files:  []string{filepath.Join(root, "file.txt")},
			Stdin:  []byte("a=1\nb=2\n"),
			Filter: CheckFilter{FormatterFiltering: OnlyFormatters},
		}
		if err := Fix(t.Context(), &o, true, &out); err != nil {
			t.Fatalf("Fix() failed: %v", err)
		}
		if out.String() != "a = 1\nb = 2\n" {
			t.Errorf("emitted = %q, want %q", out.String(), "a = 1\nb = 2\n")
		}
		disk, err := os.ReadFile(filepath.Join(root, "file.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if string(disk) != "on disk\n" {
			t.Errorf("disk file was modified: %q", string(disk))
		}
	})

	t.Run("formatter-first phase with FixLevel Warning", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "file.txt", "a=1\nb=2\n")
		writeFile(t, root, "shac.star", star)
		var mu sync.Mutex
		runs := map[string]int{}
		rep := &reportEmitNoPrint{t: t}
		o := Options{
			Dir:      root,
			config:   "../config/valid.textproto",
			Report:   rep,
			FixLevel: Warning,
			checkStarted: func(name string) {
				mu.Lock()
				defer mu.Unlock()
				runs[name]++
			},
		}
		if err := Fix(t.Context(), &o, true, nil); err != nil {
			t.Fatalf("Fix() failed: %v", err)
		}
		disk, err := os.ReadFile(filepath.Join(root, "file.txt"))
		if err != nil {
			t.Fatal(err)
		}
		// Formatter fixed both lines; notice-level multi-edit was NOT applied.
		if string(disk) != "a = 1\nb = 2\n" {
			t.Errorf("disk = %q, want %q", string(disk), "a = 1\nb = 2\n")
		}
		// Formatter ran twice (fix + confirm); lint_notice ran only once on the
		// formatted file.
		wantRuns := map[string]int{"fmt_multi": 2, "lint_notice": 1}
		if diff := cmp.Diff(wantRuns, runs); diff != "" {
			t.Errorf("check run counts mismatch (-want +got):\n%s", diff)
		}
		if len(rep.findings) != 2 {
			t.Errorf("got %d remaining findings, want 2: %+v", len(rep.findings), rep.findings)
		}
	})
}
