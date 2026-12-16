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
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func runSingleCheck(t *testing.T, star string, files map[string]string) ([]finding, error) {
	t.Helper()
	root := resolvedTempDir(t)
	for name, content := range files {
		writeFile(t, root, name, content)
	}
	writeFile(t, root, "shac.star", star)
	r := reportEmitNoPrint{t: t}
	err := Run(t.Context(), &Options{
		Report: &r,
		Dir:    root,
	})
	return r.findings, err
}

func TestShacEdit_ValueSemantics(t *testing.T) {
	t.Parallel()
	root := resolvedTempDir(t)
	writeFile(t, root, "edit_test.star", `
TOP_LEVEL_EDIT = shac.edit("hello", line = 1, col = 2, end_col = 5)

def test_construction_and_attrs():
    whole = shac.edit("all")
    asserts.eq(type(whole), "shac.edit")
    asserts.eq(bool(whole), True)
    asserts.eq(dir(whole), ["col", "end_col", "end_line", "line", "replacement"])
    asserts.eq(whole.line, None)
    asserts.eq(whole.col, None)
    asserts.eq(whole.end_line, None)
    asserts.eq(whole.end_col, None)
    asserts.eq(whole.replacement, "all")
    asserts.eq(str(whole), 'shac.edit(replacement = "all")')

    # Keyword replacement and explicit None span fields.
    whole_kw = shac.edit(replacement = "all", line = None, col = None, end_line = None, end_col = None)
    asserts.eq(whole_kw, whole)

    # Empty replacement string; end_line defaults to line when line is set.
    del_line = shac.edit("", line = 3)
    asserts.eq(del_line.line, 3)
    asserts.eq(del_line.col, None)
    asserts.eq(del_line.end_line, 3)
    asserts.eq(del_line.end_col, None)
    asserts.eq(del_line.replacement, "")
    asserts.eq(str(del_line), 'shac.edit(line = 3, end_line = 3, replacement = "")')

    # Multi-line span.
    ml = shac.edit("a\nb\n", line = 2, end_line = 4)
    asserts.eq(str(ml), 'shac.edit(line = 2, end_line = 4, replacement = "a\\nb\\n")')

    # Line + col (to EOL); end_line defaults to line while end_col stays None.
    to_eol = shac.edit("tail", line = 2, col = 5)
    asserts.eq(to_eol.end_line, 2)
    asserts.eq(to_eol.end_col, None)
    asserts.eq(str(to_eol), 'shac.edit(line = 2, col = 5, end_line = 2, replacement = "tail")')

    # end_col defaults end_line to line.
    asserts.eq(TOP_LEVEL_EDIT.line, 1)
    asserts.eq(TOP_LEVEL_EDIT.col, 2)
    asserts.eq(TOP_LEVEL_EDIT.end_line, 1)
    asserts.eq(TOP_LEVEL_EDIT.end_col, 5)
    asserts.eq(str(TOP_LEVEL_EDIT), 'shac.edit(line = 1, col = 2, end_line = 1, end_col = 5, replacement = "hello")')

    # Zero-length insertion.
    ins = shac.edit("x", line = 1, col = 1, end_col = 1)
    asserts.eq(ins.end_line, 1)
    asserts.eq(ins.end_col, 1)

    # Multi-line span with end_col < col.
    cross = shac.edit("z", line = 1, col = 10, end_line = 3, end_col = 2)
    asserts.eq(cross.end_line, 3)
    asserts.eq(cross.end_col, 2)

    # Round-tripping attributes back into shac.edit() works for every span shape.
    for orig in (whole, del_line, ml, to_eol, TOP_LEVEL_EDIT, ins, cross):
        same = shac.edit(orig.replacement, line = orig.line, col = orig.col, end_line = orig.end_line, end_col = orig.end_col)
        asserts.eq(same, orig)
        rebuilt = shac.edit("bar", line = orig.line, col = orig.col, end_line = orig.end_line, end_col = orig.end_col)
        asserts.eq(rebuilt.replacement, "bar")
        asserts.eq(rebuilt.line, orig.line)
        asserts.eq(rebuilt.col, orig.col)
        asserts.eq(rebuilt.end_line, orig.end_line)
        asserts.eq(rebuilt.end_col, orig.end_col)

def test_equality_ordering_and_hashing():
    a = shac.edit("foo", line = 1, col = 2, end_col = 5)
    b = shac.edit("foo", line = 1, col = 2, end_line = 1, end_col = 5)
    c = shac.edit("bar", line = 1, col = 2, end_line = 1, end_col = 5)
    d = shac.edit("foo", line = 1)
    e = shac.edit("foo", line = 1, end_line = 1)
    f = shac.edit("foo", line = 1, end_line = 2)

    asserts.true(a == b)
    asserts.false(a != b)
    asserts.true(a != c)
    asserts.false(a == c)
    asserts.true(d == e)
    asserts.eq(d.end_line, 1)
    asserts.eq(len(set([d, e])), 1)
    asserts.true(d != f)
    asserts.false(a == "foo")
    asserts.true(a != None)
    asserts.false(a == struct(line = 1, col = 2, end_line = 1, end_col = 5, replacement = "foo"))

    # Ordering operators are rejected.
    asserts.fails(lambda: a < b, "not implemented")
    asserts.fails(lambda: a <= b, "not implemented")
    asserts.fails(lambda: a > b, "not implemented")
    asserts.fails(lambda: a >= b, "not implemented")

    # Deterministic Hash() allows dict keys and set elements.
    m = {a: 1, c: 2}
    asserts.eq(m[b], 1)
    asserts.eq(len(m), 2)
    s = set([a, b, c])
    asserts.eq(len(s), 2)
    asserts.true(b in s)

def test_readonly_and_unknown_attrs():
    e = shac.edit("foo", line = 1)
    def mutate_line():
        e.line = 2
    def mutate_replacement():
        e.replacement = "bar"
    asserts.fails(mutate_line, "can't assign to .line field of shac.edit")
    asserts.fails(mutate_replacement, "can't assign to .replacement field of shac.edit")
    asserts.fails(lambda: e.filepath, "no .filepath field or method")
`)
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	}); err != nil {
		for _, res := range rep.results {
			if res.err != "" {
				t.Errorf("%s failed: %s", res.name, res.err)
			}
		}
		t.Fatalf("RunTests failed: %v", err)
	}
	if len(rep.results) != 3 {
		t.Fatalf("got %d test results, want 3", len(rep.results))
	}
}

func TestShacEdit_ValidationErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		expr    string
		wantErr string
	}{
		{
			name:    "missing replacement",
			expr:    `shac.edit()`,
			wantErr: `shac.edit: missing argument for replacement`,
		},
		{
			name:    "extra positional arg",
			expr:    `shac.edit("a", 1)`,
			wantErr: `shac.edit: got 2 positional arguments, want at most 1`,
		},
		{
			name:    "duplicate replacement",
			expr:    `shac.edit("a", replacement = "b")`,
			wantErr: `shac.edit: got multiple values for keyword argument "replacement"`,
		},
		{
			name:    "disallowed filepath kwarg",
			expr:    `shac.edit("a", filepath = "a.txt")`,
			wantErr: `shac.edit: unexpected keyword argument "filepath"`,
		},
		{
			name:    "replacement none",
			expr:    `shac.edit(None)`,
			wantErr: `shac.edit: for parameter replacement: got NoneType, want string`,
		},
		{
			name:    "replacement int",
			expr:    `shac.edit(123)`,
			wantErr: `shac.edit: for parameter replacement: got int, want string`,
		},
		{
			name:    "replacement bool",
			expr:    `shac.edit(True)`,
			wantErr: `shac.edit: for parameter replacement: got bool, want string`,
		},
		{
			name:    "replacement bytes",
			expr:    `shac.edit(b"abc")`,
			wantErr: `shac.edit: for parameter replacement: got bytes, want string`,
		},
		{
			name:    "line bool",
			expr:    `shac.edit("a", line = True)`,
			wantErr: `shac.edit: for parameter "line": got bool, want int`,
		},
		{
			name:    "col float",
			expr:    `shac.edit("a", line = 1, col = 1.0)`,
			wantErr: `shac.edit: for parameter "col": got float, want int`,
		},
		{
			name:    "end_line str",
			expr:    `shac.edit("a", line = 1, end_line = "2")`,
			wantErr: `shac.edit: for parameter "end_line": got string, want int`,
		},
		{
			name:    "end_col bool",
			expr:    `shac.edit("a", line = 1, col = 1, end_col = False)`,
			wantErr: `shac.edit: for parameter "end_col": got bool, want int`,
		},
		{
			name:    "line zero",
			expr:    `shac.edit("a", line = 0)`,
			wantErr: `shac.edit: for parameter "line": got 0, lines and columns are 1-based`,
		},
		{
			name:    "col zero",
			expr:    `shac.edit("a", line = 1, col = 0)`,
			wantErr: `shac.edit: for parameter "col": got 0, lines and columns are 1-based`,
		},
		{
			name:    "end_line zero",
			expr:    `shac.edit("a", line = 1, end_line = 0)`,
			wantErr: `shac.edit: for parameter "end_line": got 0, lines and columns are 1-based`,
		},
		{
			name:    "end_col zero",
			expr:    `shac.edit("a", line = 1, col = 1, end_col = 0)`,
			wantErr: `shac.edit: for parameter "end_col": got 0, lines and columns are 1-based`,
		},
		{
			name:    "line negative",
			expr:    `shac.edit("a", line = -1)`,
			wantErr: `shac.edit: for parameter "line": got -1, lines and columns are 1-based`,
		},
		{
			name:    "col negative big int",
			expr:    `shac.edit("a", line = 1, col = -(1 << 100))`,
			wantErr: `lines and columns are 1-based`,
		},
		{
			name:    "line overflow",
			expr:    `shac.edit("a", line = 1 << 100)`,
			wantErr: `integer overflow`,
		},
		{
			name:    "end_col overflow int64",
			expr:    `shac.edit("a", line = 1, col = 1, end_col = 1 << 63)`,
			wantErr: `integer overflow`,
		},
		{
			name:    "col without line",
			expr:    `shac.edit("a", col = 1)`,
			wantErr: `shac.edit: for parameter "col": "line" must be specified`,
		},
		{
			name:    "end_line without line",
			expr:    `shac.edit("a", end_line = 2)`,
			wantErr: `shac.edit: for parameter "end_line": "line" must be specified`,
		},
		{
			name:    "end_col without col",
			expr:    `shac.edit("a", line = 1, end_col = 2)`,
			wantErr: `shac.edit: for parameter "end_col": "col" must be specified`,
		},
		{
			name:    "end_col without line or col",
			expr:    `shac.edit("a", end_col = 2)`,
			wantErr: `shac.edit: for parameter "end_col": "col" must be specified`,
		},
		{
			name:    "end_line less than line",
			expr:    `shac.edit("a", line = 5, end_line = 3)`,
			wantErr: `shac.edit: for parameter "end_line": "end_line" (3) must be greater than or equal to "line" (5)`,
		},
		{
			name:    "end_col less than col explicit end_line",
			expr:    `shac.edit("a", line = 2, col = 5, end_line = 2, end_col = 3)`,
			wantErr: `shac.edit: for parameter "end_col": "end_col" (3) must be greater than or equal to "col" (5)`,
		},
		{
			name:    "end_col less than col defaulted end_line",
			expr:    `shac.edit("a", line = 2, col = 5, end_col = 3)`,
			wantErr: `shac.edit: for parameter "end_col": "end_col" (3) must be greater than or equal to "col" (5)`,
		},
	}

	var sb strings.Builder
	replacer := strings.NewReplacer(" ", "_", "-", "_", "/", "_")
	for _, tc := range cases {
		fmt.Fprintf(&sb, "def test_%s():\n    asserts.fails(lambda: %s, %q)\n", replacer.Replace(tc.name), tc.expr, tc.wantErr)
	}
	root := resolvedTempDir(t)
	writeFile(t, root, "errors_test.star", sb.String())
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	}); err != nil {
		for _, res := range rep.results {
			if res.err != "" {
				t.Errorf("%s failed: %s", res.name, res.err)
			}
		}
		t.Fatalf("RunTests failed: %v", err)
	}
	if len(rep.results) != len(cases) {
		t.Fatalf("got %d test results, want %d", len(rep.results), len(cases))
	}
}

func TestCtxEmitFinding_Edits_Success(t *testing.T) {
	t.Parallel()
	star := `
def cb(ctx):
    # List of unsorted non-overlapping edits (order preserved).
    ctx.emit.finding(
        level = "error",
        message = "multi",
        filepath = "a.txt",
        line = 10,
        edits = [
            shac.edit("second", line = 10, col = 5, end_col = 8),
            shac.edit("first\n", line = 1, col = 1, end_col = 1),
        ],
    )
    # Tuple of adjacent disjoint edits on same line and across lines.
    ctx.emit.finding(
        level = "warning",
        message = "adjacent",
        filepath = "a.txt",
        edits = (
            shac.edit("ins_before", line = 1, col = 1, end_col = 1),
            shac.edit("part1", line = 1, col = 1, end_col = 5),
            shac.edit("ins_mid", line = 1, col = 5, end_col = 5),
            shac.edit("part2", line = 1, col = 5, end_col = 10),
            shac.edit("tail", line = 1, col = 10),
            shac.edit("line2", line = 2),
            shac.edit("cross", line = 3, col = 1, end_line = 4, end_col = 1),
            shac.edit("line4", line = 4),
        ),
    )
    # Single whole-file edit attached to a specific finding line.
    ctx.emit.finding(
        level = "notice",
        message = "header guard",
        filepath = "a.txt",
        line = 2,
        replacements = None,
        edits = [shac.edit("whole file\n")],
    )
    # Empty edits list and explicit None.
    ctx.emit.finding(
        level = "notice",
        message = "empty",
        filepath = "a.txt",
        edits = [],
    )
    ctx.emit.finding(
        level = "notice",
        message = "none",
        filepath = "a.txt",
        replacements = ["r"],
        edits = None,
    )

    # Empty sequences paired together or with a non-empty peer are allowed.
    ctx.emit.finding(
        level = "notice",
        message = "both empty",
        filepath = "a.txt",
        replacements = [],
        edits = [],
    )
    ctx.emit.finding(
        level = "notice",
        message = "empty repls with edits",
        filepath = "a.txt",
        replacements = [],
        edits = [shac.edit("only edit", line = 1)],
    )
    ctx.emit.finding(
        level = "notice",
        message = "repls with empty edits",
        filepath = "a.txt",
        replacements = ["r"],
        edits = [],
    )

def fmt_cb(ctx):
    ctx.emit.finding(
        level = "error",
        filepath = "a.txt",
        edits = [
            shac.edit("a", line = 1, col = 1, end_col = 2),
            shac.edit("b", line = 2, col = 1, end_col = 2),
        ],
    )

shac.register_check(cb)
shac.register_check(shac.check(fmt_cb, formatter = True))
`
	got, err := runSingleCheck(t, star, map[string]string{"a.txt": "hello\nworld\n"})
	if !errors.Is(err, ErrCheckFailed) {
		t.Fatalf("Run err = %v, want ErrCheckFailed", err)
	}
	if len(got) != 9 {
		t.Fatalf("got %d findings, want 9: %+v", len(got), got)
	}
	byMsg := make(map[string]finding, len(got))
	for _, f := range got {
		byMsg[f.Message] = f
	}
	wantMulti := []Edit{
		{Span: Span{Start: Cursor{Line: 10, Col: 5}, End: Cursor{Line: 10, Col: 8}}, Replacement: "second"},
		{Span: Span{Start: Cursor{Line: 1, Col: 1}, End: Cursor{Line: 1, Col: 1}}, Replacement: "first\n"},
	}
	if diff := cmp.Diff(wantMulti, byMsg["multi"].Edits); diff != "" {
		t.Errorf("multi edits mismatch (-want +got):\n%s", diff)
	}
	if gotSpan := byMsg["multi"].Span; gotSpan != (Span{Start: Cursor{Line: 10}}) {
		t.Errorf("multi span = %+v, want line 10", gotSpan)
	}
	if len(byMsg["adjacent"].Edits) != 8 {
		t.Errorf("adjacent edits len = %d, want 8", len(byMsg["adjacent"].Edits))
	}
	wantWhole := []Edit{{Replacement: "whole file\n"}}
	if diff := cmp.Diff(wantWhole, byMsg["header guard"].Edits); diff != "" {
		t.Errorf("whole-file edit mismatch (-want +got):\n%s", diff)
	}
	if len(byMsg["empty"].Edits) != 0 {
		t.Errorf("empty edits = %+v, want empty", byMsg["empty"].Edits)
	}
	if byMsg["none"].Edits != nil || cmp.Diff([]string{"r"}, byMsg["none"].Replacements) != "" {
		t.Errorf("none finding unexpected: %+v", byMsg["none"])
	}
	if len(byMsg["both empty"].Edits) != 0 || len(byMsg["both empty"].Replacements) != 0 {
		t.Errorf("both empty finding unexpected: %+v", byMsg["both empty"])
	}
	wantEmptyRepls := []Edit{{Span: Span{Start: Cursor{Line: 1}, End: Cursor{Line: 1}}, Replacement: "only edit"}}
	if diff := cmp.Diff(wantEmptyRepls, byMsg["empty repls with edits"].Edits); diff != "" {
		t.Errorf("empty repls with edits mismatch (-want +got):\n%s", diff)
	}
	if len(byMsg["repls with empty edits"].Edits) != 0 || cmp.Diff([]string{"r"}, byMsg["repls with empty edits"].Replacements) != "" {
		t.Errorf("repls with empty edits unexpected: %+v", byMsg["repls with empty edits"])
	}
	fmtMsg := "File not formatted. Run `shac fmt` to fix."
	fmtFinding, ok := byMsg[fmtMsg]
	if !ok {
		t.Fatalf("missing default formatter finding %q; got keys in %+v", fmtMsg, byMsg)
	}
	if len(fmtFinding.Edits) != 2 {
		t.Errorf("formatter finding edits len = %d, want 2", len(fmtFinding.Edits))
	}
}

func TestCtxEmitFinding_Edits_Errors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		formatter bool
		call      string
		wantErr   string
	}{
		{
			name:    "both replacements and edits",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", replacements = ["a"], edits = [shac.edit("b", line = 1)])`,
			wantErr: `cannot specify both "replacements" and "edits"`,
		},
		{
			name:    "missing filepath",
			call:    `ctx.emit.finding(level = "error", message = "m", edits = [shac.edit("a", line = 1)])`,
			wantErr: `for parameter "edits": "filepath" must be specified`,
		},
		{
			name:    "missing filepath empty edits",
			call:    `ctx.emit.finding(level = "error", message = "m", edits = [])`,
			wantErr: `for parameter "edits": "filepath" must be specified`,
		},
		{
			name:    "edits dict",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = {shac.edit("a"): 1})`,
			wantErr: `for parameter "edits": got dict, want list or tuple of shac.edit`,
		},
		{
			name:    "edits set",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = set([shac.edit("a")]))`,
			wantErr: `for parameter "edits": got set, want list or tuple of shac.edit`,
		},
		{
			name:    "edits string",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = "abc")`,
			wantErr: `for parameter "edits": got string, want list or tuple of shac.edit`,
		},
		{
			name:    "edits struct",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = struct(replacement = "a"))`,
			wantErr: `for parameter "edits": got struct, want list or tuple of shac.edit`,
		},
		{
			name:    "edits bare edit",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = shac.edit("a"))`,
			wantErr: `for parameter "edits": got shac.edit, want list or tuple of shac.edit`,
		},
		{
			name:    "edits range",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = range(1))`,
			wantErr: `for parameter "edits": got range, want list or tuple of shac.edit`,
		},
		{
			name:    "edits tuple of ints",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = (1, 2))`,
			wantErr: `for parameter "edits": element 0: got int, want shac.edit`,
		},
		{
			name:    "edits list with struct element",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [struct(replacement = "a")])`,
			wantErr: `for parameter "edits": element 0: got struct, want shac.edit`,
		},
		{
			name:    "edits list with dict element",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [{"replacement": "a"}])`,
			wantErr: `for parameter "edits": element 0: got dict, want shac.edit`,
		},
		{
			name:    "edits list second element bad",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1), "b"])`,
			wantErr: `for parameter "edits": element 1: got string, want shac.edit`,
		},
		{
			name:    "overlap two whole file",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a"), shac.edit("b")])`,
			wantErr: `overlapping edits (whole-file edit cannot be combined with other edits)`,
		},
		{
			name:    "overlap whole file and line",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 2), shac.edit("b")])`,
			wantErr: `overlapping edits (whole-file edit cannot be combined with other edits)`,
		},
		{
			name:    "overlap same line",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 2), shac.edit("b", line = 2)])`,
			wantErr: `overlapping edits (line 2 and line 2)`,
		},
		{
			name:    "overlap whole line and column span",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 2), shac.edit("b", line = 2, col = 3, end_col = 5)])`,
			wantErr: `overlapping edits (line 2 and 2:3-2:5)`,
		},
		{
			name:    "overlap partial columns unsorted",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, col = 4, end_col = 8), shac.edit("b", line = 1, col = 1, end_col = 5)])`,
			wantErr: `overlapping edits (1:1-1:5 and 1:4-1:8)`,
		},
		{
			name:    "overlap col to eol and later col",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, col = 5), shac.edit("b", line = 1, col = 10, end_col = 12)])`,
			wantErr: `overlapping edits (1:5-1:eol and 1:10-1:12)`,
		},
		{
			name:    "overlap multiline whole lines",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, end_line = 3), shac.edit("b", line = 3, end_line = 5)])`,
			wantErr: `overlapping edits (lines 1-3 and lines 3-5)`,
		},
		{
			name:    "overlap multiline columns",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, col = 2, end_line = 3, end_col = 5), shac.edit("b", line = 3, col = 4, end_line = 4, end_col = 2)])`,
			wantErr: `overlapping edits (1:2-3:5 and 3:4-4:2)`,
		},
		{
			name:    "overlap insertion inside range",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, col = 1, end_col = 5), shac.edit("b", line = 1, col = 3, end_col = 3)])`,
			wantErr: `overlapping edits (1:1-1:5 and 1:3-1:3)`,
		},
		{
			name:    "overlap two zero-length insertions same pos",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, col = 5, end_col = 5), shac.edit("b", line = 1, col = 5, end_col = 5)])`,
			wantErr: `overlapping edits (1:5-1:5 and 1:5-1:5)`,
		},
		{
			name:    "overlap two zero-length insertions around range",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", edits = [shac.edit("a", line = 1, col = 1, end_col = 1), shac.edit("b", line = 1, col = 1, end_col = 5), shac.edit("c", line = 1, col = 1, end_col = 1)])`,
			wantErr: `overlapping edits (1:1-1:1 and 1:1-1:1)`,
		},
		{
			name:      "formatter empty edits still requires message",
			formatter: true,
			call:      `ctx.emit.finding(level = "error", filepath = "a.txt", edits = [])`,
			wantErr:   `for parameter "message": must not be empty`,
		},
		{
			name:    "non-formatter edits requires message",
			call:    `ctx.emit.finding(level = "error", filepath = "a.txt", edits = [shac.edit("a", line = 1)])`,
			wantErr: `for parameter "message": must not be empty`,
		},
		{
			name:    "finding end_col less than col without end_line",
			call:    `ctx.emit.finding(level = "error", message = "m", filepath = "a.txt", line = 1, col = 5, end_col = 3)`,
			wantErr: `for parameter "end_col": "end_col" (3) must be greater than or equal to "col" (5)`,
		},
	}

	var sb strings.Builder
	replacer := strings.NewReplacer(" ", "_", "-", "_", "/", "_")
	for _, tc := range cases {
		fmtArg := "False"
		if tc.formatter {
			fmtArg = "True"
		}
		fmt.Fprintf(&sb, "def test_%s():\n    def cb(ctx):\n        %s\n    asserts.fails(lambda: testing.run(shac.check(cb, formatter = %s), files = {'a.txt': 'x\\n'}), %q)\n", replacer.Replace(tc.name), tc.call, fmtArg, tc.wantErr)
	}
	root := resolvedTempDir(t)
	writeFile(t, root, "emit_errors_test.star", sb.String())
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	}); err != nil {
		for _, res := range rep.results {
			if res.err != "" {
				t.Errorf("%s failed: %s", res.name, res.err)
			}
		}
		t.Fatalf("RunTests failed: %v", err)
	}
	if len(rep.results) != len(cases) {
		t.Fatalf("got %d test results, want %d", len(rep.results), len(cases))
	}
}

func TestTestingFinding_Edits(t *testing.T) {
	t.Parallel()
	root := resolvedTempDir(t)
	writeFile(t, root, "testing_finding_edits_test.star", `
def _my_check(ctx):
    ctx.emit.finding(
        level = "warning",
        message = "with edits",
        filepath = "a.txt",
        line = 2,
        edits = [
            shac.edit("import x\n", line = 1, col = 1, end_col = 1),
            shac.edit("x.y()", line = 2, col = 1, end_col = 4),
        ],
    )
    ctx.emit.finding(
        level = "notice",
        message = "without edits",
        filepath = "a.txt",
    )
    for c in ctx.scm.commits():
        ctx.emit.commit_message_finding(
            level = "notice",
            message = "commit msg",
            commit = c,
        )

def test_roundtrip():
    res = testing.run(
        _my_check,
        files = {"a.txt": "foo\nbar\n"},
        commits = [testing.commit(hash = "abc123", message = "init")],
    )
    e1 = shac.edit("import x\n", line = 1, col = 1, end_col = 1)
    e2 = shac.edit("x.y()", line = 2, col = 1, end_col = 4)
    asserts.eq(type(res.findings[0].edits), "tuple")
    asserts.eq(res.findings[0].edits, (e1, e2))
    asserts.eq(res.findings[1].edits, ())
    asserts.eq(res.findings[2].edits, ())
    asserts.eq(
        res.findings,
        (
            testing.finding(
                level = "warning",
                message = "with edits",
                filepath = "a.txt",
                line = 2,
                edits = [e1, e2],
            ),
            testing.finding(
                level = "notice",
                message = "without edits",
                filepath = "a.txt",
            ),
            testing.finding(
                level = "notice",
                message = "commit msg",
                commit_hash = "abc123",
            ),
        ),
    )
    # Tuple input also works and produces an equal finding.
    asserts.eq(
        testing.finding(edits = (e1, e2)),
        testing.finding(edits = [e1, e2]),
    )
    asserts.eq(testing.finding().edits, ())
    # Empty defaults for both or paired with a non-empty peer are allowed.
    asserts.eq(testing.finding(replacements = (), edits = ()), testing.finding())
    asserts.eq(testing.finding(replacements = (), edits = [e1]), testing.finding(edits = (e1,)))
    asserts.eq(testing.finding(replacements = ("r",), edits = ()), testing.finding(replacements = ("r",)))

def test_testing_finding_validation():
    e = shac.edit("a", line = 1)
    asserts.fails(
        lambda: testing.finding(replacements = ["a"], edits = [e]),
        'cannot specify both "replacements" and "edits"',
    )
    asserts.fails(
        lambda: testing.finding(edits = {e: 1}),
        "got dict, want list or tuple of shac.edit",
    )
    asserts.fails(
        lambda: testing.finding(edits = set([e])),
        "got set, want list or tuple of shac.edit",
    )
    asserts.fails(
        lambda: testing.finding(edits = "abc"),
        "got string, want list or tuple of shac.edit",
    )
    asserts.fails(
        lambda: testing.finding(edits = (1,)),
        "element 0: got int, want shac.edit",
    )
    asserts.fails(
        lambda: testing.finding(edits = [e, e]),
        "overlapping edits",
    )
`)
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	}); err != nil {
		for _, res := range rep.results {
			if res.err != "" {
				t.Errorf("%s failed: %s", res.name, res.err)
			}
		}
		t.Fatalf("RunTests failed: %v", err)
	}
	if len(rep.results) != 2 {
		t.Fatalf("got %d test results, want 2", len(rep.results))
	}
}

func TestValidateNonOverlappingEdits_MaxInt(t *testing.T) {
	t.Parallel()
	// An insertion at MaxInt followed by a range [MaxInt, eol) is adjacent,
	// whereas [MaxInt-1, eol) overlaps [MaxInt, MaxInt].
	adj := []Edit{
		{Span: Span{Start: Cursor{Line: 1, Col: math.MaxInt}, End: Cursor{Line: 1, Col: math.MaxInt}}, Replacement: "a"},
		{Span: Span{Start: Cursor{Line: 1, Col: math.MaxInt}}, Replacement: "b"},
	}
	if err := validateNonOverlappingEdits(adj); err != nil {
		t.Errorf("expected adjacent MaxInt edits to succeed, got: %v", err)
	}
	ov := []Edit{
		{Span: Span{Start: Cursor{Line: 1, Col: math.MaxInt - 1}}, Replacement: "a"},
		{Span: Span{Start: Cursor{Line: 1, Col: math.MaxInt}, End: Cursor{Line: 1, Col: math.MaxInt}}, Replacement: "b"},
	}
	if err := validateNonOverlappingEdits(ov); err == nil {
		t.Errorf("expected overlapping MaxInt edits to fail, got nil")
	}
}
