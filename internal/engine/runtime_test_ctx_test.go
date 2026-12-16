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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.starlark.net/starlark"
)

type testResultRecord struct {
	name   string
	err    string
	prints []string
}

type capturingTestReporter struct {
	mu      sync.Mutex
	prints  []string
	results []testResultRecord
}

func (r *capturingTestReporter) Print(ctx context.Context, file string, line int, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prints = append(r.prints, fmt.Sprintf("[%s:%d] %s", file, line, msg))
}

func (r *capturingTestReporter) TestResult(ctx context.Context, name, file string, d time.Duration, err error, prints []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var errStr string
	if err != nil {
		errStr = err.Error()
	}
	r.results = append(r.results, testResultRecord{
		name:   name,
		err:    errStr,
		prints: prints,
	})
}

func TestRunTests_Success(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	writeFile(t, root, "shac.textproto", ""+
		"vars: [\n"+
		"  { name: \"custom_var\" default: \"default_val\" }\n"+
		"]\n"+
		"allowed_findings_properties: {\n"+
		"  properties: [\n"+
		"    { name: \"category\" }\n"+
		"  ]\n"+
		"}\n"+
		"ignore_tests: [\n"+
		"  \"/ignored/\"\n"+
		"]\n")

	writeFile(t, root, "ignored/bad_test.star", "fail('should be ignored')\n")

	writeFile(t, root, "checks.star", ""+
		"def _private_helper(x):\n"+
		"    return x + 1\n"+
		"\n"+
		"def _my_check(ctx, prefix = 'ERR'):\n"+
		"    v = ctx.vars.get('custom_var')\n"+
		"    for path, meta in ctx.scm.affected_files().items():\n"+
		"        content = str(ctx.io.read_file(path))\n"+
		"        for num, line in meta.affected_lines():\n"+
		"            if 'BAD' in line:\n"+
		"                ctx.emit.finding(\n"+
		"                    level = 'error',\n"+
		"                    message = prefix + ':' + v + ':' + meta.action,\n"+
		"                    filepath = path,\n"+
		"                    line = num,\n"+
		"                    col = 1,\n"+
		"                    end_line = num,\n"+
		"                    end_col = len(line) + 1,\n"+
		"                    replacements = [line.replace('BAD', 'GOOD')],\n"+
		"                    properties = {'category': 'lint'},\n"+
		"                )\n"+
		"    for c in ctx.scm.commits():\n"+
		"        if 'WIP' in c.message:\n"+
		"            ctx.emit.commit_message_finding(\n"+
		"                level = 'warning',\n"+
		"                message = 'No WIP commits',\n"+
		"                commit = c,\n"+
		"                line = 1,\n"+
		"            )\n"+
		"    ctx.emit.artifact(filepath = 'report.txt', content = 'summary')\n"+
		"\n"+
		"my_check = shac.check(_my_check)\n"+
		"\n"+
		"def register_all():\n"+
		"    shac.register_check(my_check)\n")

	writeFile(t, root, "other.star", ""+
		"load('//checks.star', 'my_check')\n"+
		"\n"+
		"def _nested_private(x):\n"+
		"    return x * 2\n")

	writeFile(t, root, "checks_test.star", ""+
		"load('//checks.star', '_private_helper', 'my_check', 'register_all')\n"+
		"load('//other.star', nested = '_nested_private')\n"+
		"\n"+
		"def test_assertions():\n"+
		"    asserts.eq(1, 1)\n"+
		"    asserts.ne(1, 2)\n"+
		"    asserts.true(True)\n"+
		"    asserts.false(False)\n"+
		"    asserts.contains([1, 2, 3], 2)\n"+
		"    asserts.contains(('a', 'b'), 'b')\n"+
		"    asserts.contains({'k': 'v'}, 'k')\n"+
		"    asserts.contains('hello world', 'world')\n"+
		"    asserts.fails(lambda: fail('boom error'), 'boom.*')\n"+
		"\n"+
		"def test_private_helper():\n"+
		"    asserts.eq(_private_helper(41), 42)\n"+
		"    asserts.eq(nested(21), 42)\n"+
		"\n"+
		"def test_check_and_fixes():\n"+
		"    res = testing.run(\n"+
		"        my_check,\n"+
		"        args = {'prefix': 'CUSTOM'},\n"+
		"        vars = {'custom_var': 'overridden'},\n"+
		"        files = {\n"+
		"            'a.txt': 'ok\\nBAD line\\n',\n"+
		"            'unmodified.txt': testing.file(content = 'BAD ignored', affected = False),\n"+
		"            'deleted.txt': testing.file(action = 'D', content = 'BAD deleted'),\n"+
		"        },\n"+
		"        commits = [\n"+
		"            testing.commit(hash = '123456', message = 'WIP: change'),\n"+
		"        ],\n"+
		"    )\n"+
		"    asserts.eq(\n"+
		"        res.findings,\n"+
		"        (\n"+
		"            testing.finding(\n"+
		"                filepath = 'a.txt',\n"+
		"                level = 'error',\n"+
		"                message = 'CUSTOM:overridden:M',\n"+
		"                line = 2,\n"+
		"                col = 1,\n"+
		"                end_line = 2,\n"+
		"                end_col = 9,\n"+
		"                replacements = ['GOOD line'],\n"+
		"                properties = {'category': 'lint'},\n"+
		"            ),\n"+
		"            testing.finding(\n"+
		"                commit_hash = '123456',\n"+
		"                level = 'warning',\n"+
		"                message = 'No WIP commits',\n"+
		"                line = 1,\n"+
		"            ),\n"+
		"        ),\n"+
		"    )\n"+
		"    asserts.eq(res.files['a.txt'], 'ok\\nGOOD line\\n')\n"+
		"    asserts.eq(res.artifacts['report.txt'], 'summary')\n"+
		"\n"+
		"def test_register_function():\n"+
		"    res = testing.run(\n"+
		"        register_all,\n"+
		"        files = {'a.txt': 'BAD\\n'},\n"+
		"    )\n"+
		"    asserts.eq(len(res.findings), 1)\n"+
		"    asserts.eq(res.files['a.txt'], 'GOOD\\n')\n"+
		"\n"+
		"def test_exec_mock_and_write_file():\n"+
		"    def _exec_check(ctx):\n"+
		"        print('from check')\n"+
		"        tmp = ctx.io.tempfile('initial', name = 'input.txt')\n"+
		"        res1 = ctx.os.exec(['my_tool', '--fix', tmp]).wait()\n"+
		"        asserts.eq(res1.stdout, 'root=' + ctx.scm.root)\n"+
		"        updated = str(ctx.io.read_file(tmp))\n"+
		"        ctx.emit.finding(\n"+
		"            level = 'error',\n"+
		"            message = 'fixed',\n"+
		"            filepath = 'f.txt',\n"+
		"            line = 1,\n"+
		"            col = 1,\n"+
		"            end_line = 1,\n"+
		"            end_col = 8,\n"+
		"            replacements = [updated],\n"+
		"        )\n"+
		"\n"+
		"    def _handler(cmd):\n"+
		"        print('from handler')\n"+
		"        testing.write_file(cmd[2], 'updated_by_tool')\n"+
		"        return testing.exec_result(stdout = 'root=' + testing.root)\n"+
		"\n"+
		"    res = testing.run(\n"+
		"        _exec_check,\n"+
		"        files = {'f.txt': 'initial'},\n"+
		"        exec_mocks = [\n"+
		"            testing.exec_mock(\n"+
		"                cmd = ['my_tool', '--fix', testing.any_args],\n"+
		"                handler = _handler,\n"+
		"            ),\n"+
		"        ],\n"+
		"    )\n"+
		"    asserts.eq(res.files['f.txt'], 'updated_by_tool')\n"+
		"\n"+
		"def test_custom_affected_lines_and_changed_only():\n"+
		"    def _lines_check(ctx):\n"+
		"        for path, meta in ctx.scm.affected_files().items():\n"+
		"            ctx.emit.finding(\n"+
		"                level = 'notice',\n"+
		"                filepath = path,\n"+
		"                message = '%r:%s:%s' % (\n"+
		"                    meta.action,\n"+
		"                    list(meta.affected_lines()),\n"+
		"                    list(meta.affected_lines(changed_only = True)),\n"+
		"                ),\n"+
		"            )\n"+
		"        unmodified = ctx.scm.all_files()['unaffected.txt']\n"+
		"        asserts.eq(unmodified.action, '')\n"+
		"        asserts.eq(unmodified.affected_lines(), ((1, 'u1'),))\n"+
		"        asserts.eq(unmodified.affected_lines(changed_only = True), ())\n"+
		"\n"+
		"    res = testing.run(\n"+
		"        _lines_check,\n"+
		"        files = {\n"+
		"            'seq.txt': testing.file(\n"+
		"                content = 's1\\ns2\\n',\n"+
		"                affected_lines = [(2, 's2')],\n"+
		"            ),\n"+
		"            'dict.txt': testing.file(\n"+
		"                content = 'd1\\nd2\\nd3\\n',\n"+
		"                affected_lines = {3: 'd3', 1: 'd1'},\n"+
		"            ),\n"+
		"            'unmodified_affected.txt': testing.file(\n"+
		"                content = 'a1\\n',\n"+
		"                action = '',\n"+
		"            ),\n"+
		"            'unaffected.txt': testing.file(\n"+
		"                content = 'u1',\n"+
		"                affected = False,\n"+
		"            ),\n"+
		"        },\n"+
		"    )\n"+
		"    asserts.eq(\n"+
		"        [(f.filepath, f.message) for f in res.findings],\n"+
		"        [\n"+
		"            ('dict.txt', '\"M\":[(1, \"d1\"), (3, \"d3\")]:[(1, \"d1\"), (3, \"d3\")]'),\n"+
		"            ('seq.txt', '\"M\":[(2, \"s2\")]:[(2, \"s2\")]'),\n"+
		"            ('unmodified_affected.txt', '\"\":[(1, \"a1\"), (2, \"\")]:[]'),\n"+
		"        ],\n"+
		"    )\n")

	rep := &capturingTestReporter{}
	err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v (results: %+v)", err, rep.results)
	}
	want := []testResultRecord{
		{name: "test_assertions"},
		{name: "test_check_and_fixes"},
		{name: "test_custom_affected_lines_and_changed_only"},
		{name: "test_exec_mock_and_write_file", prints: []string{
			"[//checks_test.star:68] from check",
			"[//checks_test.star:85] from handler",
		}},
		{name: "test_private_helper"},
		{name: "test_register_function"},
	}
	if diff := cmp.Diff(want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
		t.Fatalf("Unexpected test results (-want +got):\n%s", diff)
	}
}

func TestIsExecExt(t *testing.T) {
	t.Parallel()
	data := []struct {
		name    string
		ext     string
		pathext string
		want    bool
	}{
		{"default exe", ".exe", "", true},
		{"default cmd uppercase", ".CMD", "", true},
		{"default excludes ps1", ".ps1", "", false},
		{"custom list", ".ps1", ".EXE;.PS1", true},
		{"custom list excludes default", ".bat", ".EXE;.PS1", false},
		{"entry without dot", ".exe", "EXE", true},
		{"empty ext", "", ".exe;", false},
		{"not an extension", "x.exe", "", false},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			if got := isExecExt(d.ext, d.pathext); got != d.want {
				t.Fatalf("isExecExt(%q, %q) = %v, want %v", d.ext, d.pathext, got, d.want)
			}
		})
	}
}

func TestExecMockMatches(t *testing.T) {
	t.Parallel()
	const root = "/tmp/root"
	data := []struct {
		name string
		want []starlark.Value
		cmd  []string
		ok   bool
	}{
		{"exact", []starlark.Value{starlark.String("tool"), starlark.String("-x")}, []string{"tool", "-x"}, true},
		{"extra arg", []starlark.Value{starlark.String("tool")}, []string{"tool", "-x"}, false},
		{"missing arg", []starlark.Value{starlark.String("tool"), starlark.String("-x")}, []string{"tool"}, false},
		{"trailing any matches none", []starlark.Value{starlark.String("tool"), anyArgs}, []string{"tool"}, true},
		{"trailing any matches many", []starlark.Value{starlark.String("tool"), anyArgs}, []string{"tool", "-a", "-b", "f"}, true},
		{"middle any", []starlark.Value{starlark.String("tool"), anyArgs, starlark.String("./...")}, []string{"tool", "-a", "-b", "./..."}, true},
		{"middle any wrong suffix", []starlark.Value{starlark.String("tool"), anyArgs, starlark.String("./...")}, []string{"tool", "-a", "f"}, false},
		{"backtracks past early match", []starlark.Value{starlark.String("tool"), anyArgs, starlark.String("f")}, []string{"tool", "f", "-a", "f"}, true},
		{"multiple anys", []starlark.Value{anyArgs, starlark.String("-x"), anyArgs}, []string{"tool", "a", "-x", "b"}, true},
		{"absolute tool path", []starlark.Value{starlark.String(".tools/gosec"), anyArgs}, []string{root + "/.tools/gosec", "-quiet"}, true},
		{"windows exe suffix", []starlark.Value{starlark.String(".tools/gosec"), anyArgs}, []string{root + "/.tools/gosec.exe", "-quiet"}, runtime.GOOS == "windows"},
		{"windows uppercase bat suffix", []starlark.Value{starlark.String("tool")}, []string{"tool.BAT"}, runtime.GOOS == "windows"},
		{"windows dotted tool name", []starlark.Value{starlark.String("python3.11")}, []string{"python3.11.exe"}, runtime.GOOS == "windows"},
		{"windows different stem", []starlark.Value{starlark.String("tool")}, []string{"toolx.exe"}, false},
		{"non-executable suffix", []starlark.Value{starlark.String("tool")}, []string{"tool.txt"}, false},
		{"explicit exe never matches bare", []starlark.Value{starlark.String("tool.exe")}, []string{"tool"}, false},
		{"suffix only on tool", []starlark.Value{starlark.String("tool"), starlark.String("file")}, []string{"tool", "file.exe"}, false},
		{"root placeholder", []starlark.Value{starlark.String("tool"), starlark.String(testingRootPlaceholder + "/a/../b")}, []string{"tool", root + "/b"}, true},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			m := &execMockEntry{cmd: starlark.Tuple(d.want)}
			if got := m.matches(d.cmd, root); got != d.ok {
				t.Errorf("matches(%q) = %v, want %v", d.cmd, got, d.ok)
			}
		})
	}
}

func TestRunTests_Filtering(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "a_test.star", ""+
		"def test_one():\n"+
		"    pass\n"+
		"def test_two():\n"+
		"    pass\n")
	writeFile(t, root, "b_test.star", ""+
		"def test_two():\n"+
		"    pass\n"+
		"def test_three():\n"+
		"    pass\n")

	data := []struct {
		name   string
		filter CheckFilter
		want   []testResultRecord
	}{
		{
			name: "exact names",
			filter: CheckFilter{
				AllowList: []string{"a_test.star:test_two", "test_three"},
				DenyList:  []string{"b_test.star:test_two"},
			},
			want: []testResultRecord{
				{name: "a_test.star:test_two"},
				{name: "b_test.star:test_three"},
			},
		},
		{
			name: "globs",
			filter: CheckFilter{
				AllowList: []string{"test_t*"},
				DenyList:  []string{"b_test.star:*"},
			},
			want: []testResultRecord{
				{name: "a_test.star:test_two"},
			},
		},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			rep := &capturingTestReporter{}
			err := RunTests(t.Context(), &Options{
				Dir:          root,
				TestReporter: rep,
				Filter:       d.filter,
			})
			if err != nil {
				t.Fatalf("Unexpected error: %s", err)
			}
			if diff := cmp.Diff(d.want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
				t.Fatalf("Unexpected test results (-want +got):\n%s", diff)
			}
		})
	}
}

// Not parallel because it changes the working directory.
func TestRunTests_RelativeFileArgs(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "sub/one_test.star", "def test_one(): pass\n")
	t.Chdir(filepath.Join(root, "sub"))

	rep := &capturingTestReporter{}
	err := RunTests(t.Context(), &Options{
		Dir:          root,
		Files:        []string{"one_test.star"},
		TestReporter: rep,
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	want := []testResultRecord{
		{name: "test_one"},
	}
	if diff := cmp.Diff(want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
		t.Fatalf("Unexpected test results (-want +got):\n%s", diff)
	}
}

func TestRunTests_InvalidFilter(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "a_test.star", ""+
		"def test_alice():\n"+
		"    pass\n"+
		"def test_bob():\n"+
		"    pass\n")

	data := []struct {
		name    string
		filter  CheckFilter
		wantErr string
	}{
		{
			name:    "allowed and denied",
			filter:  CheckFilter{AllowList: []string{"test_alice"}, DenyList: []string{"test_alice"}},
			wantErr: "tests cannot be both allowed and denied: test_alice",
		},
		{
			name:    "nonexistent allowed test alongside a real one",
			filter:  CheckFilter{AllowList: []string{"test_alice", "test_typo"}},
			wantErr: "test does not exist: test_typo",
		},
		{
			name:    "nonexistent tests in both lists",
			filter:  CheckFilter{AllowList: []string{"test_alice", "a_test.star:test_nope"}, DenyList: []string{"test_typo"}},
			wantErr: "tests do not exist: a_test.star:test_nope, test_typo",
		},
		{
			name:    "unmatched glob",
			filter:  CheckFilter{AllowList: []string{"test_c*"}},
			wantErr: "no tests match: test_c*",
		},
		{
			name:    "unmatched glob alongside nonexistent test",
			filter:  CheckFilter{AllowList: []string{"test_c*", "test_typo"}},
			wantErr: "no tests match: test_c*, test_typo",
		},
		{
			name:    "all allowed tests excluded by denylist",
			filter:  CheckFilter{AllowList: []string{"test_a*"}, DenyList: []string{"*alice"}},
			wantErr: "no tests matched filter",
		},
	}
	for _, d := range data {
		t.Run(d.name, func(t *testing.T) {
			t.Parallel()
			rep := &capturingTestReporter{}
			err := RunTests(t.Context(), &Options{
				Dir:          root,
				TestReporter: rep,
				Filter:       d.filter,
			})
			if err == nil || err.Error() != d.wantErr {
				t.Fatalf("Expected error %q, got %v", d.wantErr, err)
			}
			if len(rep.results) != 0 {
				t.Fatalf("Expected no tests to run, got %+v", rep.results)
			}
		})
	}
}

func TestRunTests_LoadTimePrints(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "helper.star", "print('loading helper')\nx = 1\n")
	writeFile(t, root, "a_test.star", ""+
		"load('helper.star', 'x')\n"+
		"print('loading test')\n"+
		"def test_a():\n"+
		"    pass\n")

	rep := &capturingTestReporter{}
	err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	want := []string{
		"[//helper.star:1] loading helper",
		"[//a_test.star:2] loading test",
	}
	if diff := cmp.Diff(want, rep.prints); diff != "" {
		t.Fatalf("Unexpected prints (-want +got):\n%s", diff)
	}
}

func TestRunTests_Failures(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			name: "asserts.eq single line",
			content: "" +
				"def test_fail():\n" +
				"    asserts.eq('foo', 'bar')\n",
			wantErr: "asserts.eq: assertion failed: got \"foo\", want \"bar\"",
		},
		{
			name: "asserts.eq multi line diff",
			content: "" +
				"def test_fail():\n" +
				"    asserts.eq([1, 2], [1, 3])\n",
			wantErr: "asserts.eq: assertion failed: values are not equal:\n--- expected\n+++ actual\n@@ -1,5 +1,5 @@\n [\n   1,\n-  3,\n+  2,\n ]\n",
		},
		{
			name: "asserts.eq with msg",
			content: "" +
				"def test_fail():\n" +
				"    asserts.eq('foo', 'bar', 'wrong name')\n",
			wantErr: "asserts.eq: assertion failed: wrong name: got \"foo\", want \"bar\"",
		},
		{
			name: "asserts.ne failure",
			content: "" +
				"def test_fail():\n" +
				"    asserts.ne(42, 42)\n",
			wantErr: "asserts.ne: assertion failed: expected values to differ, but both were 42",
		},
		{
			name: "asserts.true failure",
			content: "" +
				"def test_fail():\n" +
				"    asserts.true(False, 'custom msg')\n",
			wantErr: "asserts.true: assertion failed: custom msg",
		},
		{
			name: "asserts.false failure",
			content: "" +
				"def test_fail():\n" +
				"    asserts.false(1)\n",
			wantErr: "asserts.false: assertion failed: expected falsy value, got 1",
		},
		{
			name: "asserts.contains failure",
			content: "" +
				"def test_fail():\n" +
				"    asserts.contains([1, 2], 3)\n",
			wantErr: "asserts.contains: assertion failed: [1, 2] does not contain 3",
		},
		{
			name: "asserts.contains with msg",
			content: "" +
				"def test_fail():\n" +
				"    asserts.contains({'a': 1}, 'b', msg = 'missing key')\n",
			wantErr: "asserts.contains: assertion failed: missing key: {\"a\": 1} does not contain \"b\"",
		},
		{
			name: "asserts.contains type error",
			content: "" +
				"def test_fail():\n" +
				"    asserts.contains('abc', 1)\n",
			wantErr: "asserts.contains: 'in <string>' requires string as left operand, not int",
		},
		{
			name: "asserts.fails invalid regexp",
			content: "" +
				"def test_fail():\n" +
				"    asserts.fails(lambda: fail('boom'), '(')\n",
			wantErr: "asserts.fails: for parameter \"msg\": error parsing regexp: missing closing )",
		},
		{
			name: "asserts.eq self-referential list",
			content: "" +
				"def test_fail():\n" +
				"    a = []\n" +
				"    a.append(a)\n" +
				"    asserts.eq(a, [1])\n",
			wantErr: "asserts.eq: assertion failed",
		},
		{
			name: "asserts.fails did not fail",
			content: "" +
				"def test_fail():\n" +
				"    asserts.fails(lambda: None)\n",
			wantErr: "asserts.fails: expected function <function lambda> to fail, but it succeeded",
		},
		{
			name: "asserts.fails wrong pattern",
			content: "" +
				"def test_fail():\n" +
				"    asserts.fails(lambda: fail('actual error'), 'expected.*')\n",
			wantErr: "asserts.fails: expected error matching \"expected.*\", got \"fail: actual error\"",
		},
		{
			name: "unused exec_mock",
			content: "" +
				"def _cb(ctx):\n" +
				"    pass\n" +
				"def test_fail():\n" +
				"    testing.run(_cb, exec_mocks = [testing.exec_mock(cmd = ['unused'])])\n",
			wantErr: "unused exec_mock: (\"unused\",)",
		},
		{
			name: "exec_mock negative retcode",
			content: "" +
				"def test_fail():\n" +
				"    testing.exec_mock(cmd = ['foo'], retcode = -1)\n",
			wantErr: "testing.exec_mock: for parameter \"retcode\": got -1, want a non-negative int",
		},
		{
			name: "exec_result negative retcode",
			content: "" +
				"def test_fail():\n" +
				"    testing.exec_result(retcode = -1)\n",
			wantErr: "testing.exec_result: for parameter \"retcode\": got -1, want a non-negative int",
		},
		{
			name: "write_file outside testing.run",
			content: "" +
				"def test_fail():\n" +
				"    testing.write_file('foo.txt', 'x')\n",
			wantErr: "testing.write_file: can only be called during testing.run()",
		},
		{
			name: "testing.file invalid affected_lines type",
			content: "" +
				"def test_fail():\n" +
				"    testing.file(affected_lines = 123)\n",
			wantErr: "testing.file: for parameter \"affected_lines\": got int, want sequence of (int, str) or dict of {int: str}",
		},
		{
			name: "testing.file affected_lines sequence element not pair",
			content: "" +
				"def test_fail():\n" +
				"    testing.file(affected_lines = [(1,)])\n",
			wantErr: "testing.file: for parameter \"affected_lines\": sequence elements must be (line_number, text) pairs",
		},
		{
			name: "testing.file affected_lines non-int line number",
			content: "" +
				"def test_fail():\n" +
				"    testing.file(affected_lines = [('1', 'a')])\n",
			wantErr: "testing.file: for parameter \"affected_lines\": line number must be int, got string",
		},
		{
			name: "testing.file affected_lines non-positive line number",
			content: "" +
				"def test_fail():\n" +
				"    testing.file(affected_lines = [(0, 'a')])\n",
			wantErr: "testing.file: for parameter \"affected_lines\": line numbers are 1-based, got 0",
		},
		{
			name: "testing.file affected_lines non-str line content",
			content: "" +
				"def test_fail():\n" +
				"    testing.file(affected_lines = {1: 2})\n",
			wantErr: "testing.file: for parameter \"affected_lines\": line content must be str, got int",
		},
		{
			name: "out of bounds replacement span",
			content: "" +
				"def _cb(ctx):\n" +
				"    ctx.emit.finding(\n" +
				"        level = 'error',\n" +
				"        message = 'bad span',\n" +
				"        filepath = 'a.txt',\n" +
				"        line = 5,\n" +
				"        end_line = 6,\n" +
				"        replacements = ['fixed'],\n" +
				"    )\n" +
				"def test_fail():\n" +
				"    testing.run(_cb, files = {'a.txt': 'single line\\n'})\n",
			wantErr: "check \"cb\" emitted finding with span (lines 5-6) beyond end of file (1 line)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "fail_test.star", tc.content)
			rep := &capturingTestReporter{}
			err := RunTests(t.Context(), &Options{
				Dir:          root,
				TestReporter: rep,
			})
			if !errors.Is(err, ErrCheckFailed) {
				t.Fatalf("Expected ErrCheckFailed, got %v", err)
			}
			if len(rep.results) != 1 {
				t.Fatalf("Expected 1 test result, got %d", len(rep.results))
			}
			if !strings.Contains(rep.results[0].err, tc.wantErr) {
				t.Fatalf("Expected error containing %q, got %q", tc.wantErr, rep.results[0].err)
			}
		})
	}
}

func TestTestOnlyModulesUnavailableOutsideTestFiles(t *testing.T) {
	t.Parallel()
	for _, module := range []string{"asserts", "testing"} {
		t.Run(module+" in shac check", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "shac.star", "print("+module+")\n")
			err := Run(t.Context(), &Options{
				Dir:    root,
				Report: &testNoopReport{},
			})
			want := "undefined: " + module
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Expected error containing %q, got %v", want, err)
			}
		})

		t.Run(module+" in non-test file under shac test", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "helper.star", "x = "+module+"\n")
			writeFile(t, root, "a_test.star", ""+
				"load('//helper.star', 'x')\n"+
				"def test_a():\n"+
				"    pass\n")
			err := RunTests(t.Context(), &Options{
				Dir:          root,
				TestReporter: &capturingTestReporter{},
			})
			want := "undefined: " + module
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Expected error containing %q, got %v", want, err)
			}
		})
	}
}

type backtraceTestReporter struct {
	capturingTestReporter
	backtraces []string
}

func (r *backtraceTestReporter) TestResult(ctx context.Context, name, file string, d time.Duration, err error, prints []string) {
	r.capturingTestReporter.TestResult(ctx, name, file, d, err, prints)
	if bt, ok := errors.AsType[BacktraceableError](err); ok {
		r.mu.Lock()
		r.backtraces = append(r.backtraces, bt.Backtrace())
		r.mu.Unlock()
	}
}

func TestRunTests_CheckFailureBacktrace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure string
	}{
		{"fail", "fail('boom')"},
		{"runtime error", "1 // 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			writeFile(t, root, "a_test.star", ""+
				"def _helper():\n"+
				"    "+tc.failure+"\n"+
				"def _check(ctx):\n"+
				"    _helper()\n"+
				"def test_a():\n"+
				"    testing.run(_check)\n")
			rep := &backtraceTestReporter{}
			err := RunTests(t.Context(), &Options{Dir: root, TestReporter: rep})
			if !errors.Is(err, ErrCheckFailed) {
				t.Fatalf("Expected ErrCheckFailed, got %v", err)
			}
			if len(rep.backtraces) != 1 {
				t.Fatalf("Expected one backtrace, got %+v", rep.results)
			}
			// The backtrace should go from the test function through
			// testing.run() into the check, down to where it failed.
			for _, want := range []string{"in test_a", "in _check", "in _helper"} {
				if !strings.Contains(rep.backtraces[0], want) {
					t.Errorf("Backtrace missing %q:\n%s", want, rep.backtraces[0])
				}
			}
		})
	}
}

func TestRunTests_PrivateLoads(t *testing.T) {
	t.Parallel()
	data := []struct {
		name    string
		files   map[string]string
		wantErr string
	}{
		{
			name: "missing private name",
			files: map[string]string{
				"lib.star": "def _helper():\n    pass\n",
				"a_test.star": "" +
					"load('//lib.star', '_helpr')\n" +
					"def test_a():\n" +
					"    pass\n",
			},
			wantErr: "load: name _helpr not found in module //lib.star (did you mean _helper?)",
		},
		{
			name: "non-test file loading private name",
			files: map[string]string{
				"lib.star":    "def _helper():\n    pass\n",
				"other.star":  "load('//lib.star', '_helper')\nx = 1\n",
				"a_test.star": "load('//other.star', 'x')\ndef test_a():\n    pass\n",
			},
			wantErr: "load: names with leading underscores are not exported: _helper",
		},
		{
			name: "non-test file loading mangled name",
			files: map[string]string{
				"lib.star":    "def _helper():\n    pass\n",
				"other.star":  "load('//lib.star', 'private:_helper')\nx = 1\n",
				"a_test.star": "load('//other.star', 'x')\ndef test_a():\n    pass\n",
			},
			wantErr: "load: name private:_helper not found in module //lib.star",
		},
	}
	for _, tc := range data {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for name, content := range tc.files {
				writeFile(t, root, name, content)
			}
			err := RunTests(t.Context(), &Options{
				Dir:          root,
				TestReporter: &capturingTestReporter{},
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestRunTests_RegisterCheckInTestFile(t *testing.T) {
	t.Parallel()
	const wantErr = "shac.register_check: can't register checks directly in a test file"

	t.Run("top level", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "a_test.star", ""+
			"shac.register_check(shac.check(lambda ctx: None, name = 'alice'))\n"+
			"def test_a():\n"+
			"    pass\n")
		err := RunTests(t.Context(), &Options{
			Dir:          root,
			TestReporter: &capturingTestReporter{},
		})
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("Expected error containing %q, got %v", wantErr, err)
		}
	})

	t.Run("in test function", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "a_test.star", ""+
			"def test_a():\n"+
			"    shac.register_check(shac.check(lambda ctx: None, name = 'alice'))\n")
		rep := &capturingTestReporter{}
		err := RunTests(t.Context(), &Options{
			Dir:          root,
			TestReporter: rep,
		})
		if err == nil {
			t.Fatal("Expected error, got nil")
		}
		if len(rep.results) != 1 || !strings.Contains(rep.results[0].err, wantErr) {
			t.Fatalf("Expected test_a to fail with %q, got %+v", wantErr, rep.results)
		}
	})

	t.Run("loading module that registers at top level", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "checks.star", ""+
			"def _helper():\n"+
			"    return 42\n"+
			"helper = _helper\n"+
			"shac.register_check(shac.check(lambda ctx: None, name = 'bob'))\n")
		writeFile(t, root, "a_test.star", ""+
			"load('//checks.star', '_helper', 'helper')\n"+
			"def test_a():\n"+
			"    asserts.eq(_helper(), 42)\n"+
			"    asserts.eq(helper(), 42)\n")
		rep := &capturingTestReporter{}
		if err := RunTests(t.Context(), &Options{
			Dir:          root,
			TestReporter: rep,
		}); err != nil {
			t.Fatalf("Unexpected error: %v (results: %+v)", err, rep.results)
		}
	})
}

func TestRunTests_MultiPassFixes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "fix_test.star", ""+
		"def _quotes(ctx):\n"+
		"    print('pass')\n"+
		"    for path, meta in ctx.scm.affected_files().items():\n"+
		"        for num, line in meta.affected_lines():\n"+
		"            for i, c in enumerate(line.elems()):\n"+
		"                if c == '\"':\n"+
		"                    ctx.emit.finding(\n"+
		"                        level = 'error',\n"+
		"                        message = 'double quote',\n"+
		"                        filepath = path,\n"+
		"                        line = num,\n"+
		"                        col = i + 1,\n"+
		"                        end_col = i + 2,\n"+
		"                        replacements = [\"'\"],\n"+
		"                    )\n"+
		"\n"+
		"def _noop_twice(ctx):\n"+
		"    for path, meta in ctx.scm.affected_files().items():\n"+
		"        for num, line in meta.affected_lines():\n"+
		"            for _ in range(2):\n"+
		"                ctx.emit.finding(\n"+
		"                    level = 'error',\n"+
		"                    message = 'noop',\n"+
		"                    filepath = path,\n"+
		"                    line = num,\n"+
		"                    replacements = [line],\n"+
		"                )\n"+
		"\n"+
		"def test_same_line_fixes():\n"+
		"    res = testing.run(_quotes, files = {'a.txt': 'x = \"y\" + \"z\"\\n'})\n"+
		"    asserts.eq(len(res.findings), 4)\n"+
		"    asserts.eq(res.files['a.txt'], \"x = 'y' + 'z'\\n\")\n"+
		"\n"+
		"def test_no_convergence():\n"+
		"    testing.run(_noop_twice, files = {'a.txt': 'a\\n'})\n"+
		"\n"+
		"def _register():\n"+
		"    print('register')\n"+
		"    shac.register_check(_quotes)\n"+
		"\n"+
		"def test_register_fn_runs_once():\n"+
		"    res = testing.run(_register, files = {'a.txt': 'x = \"y\" + \"z\"\\n'})\n"+
		"    asserts.eq(res.files['a.txt'], \"x = 'y' + 'z'\\n\")\n")

	rep := &capturingTestReporter{}
	err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	})
	if !errors.Is(err, ErrCheckFailed) {
		t.Fatalf("Expected ErrCheckFailed, got %v", err)
	}
	want := []testResultRecord{
		{name: "test_no_convergence", err: "1 finding not fixed: fixes did not converge after 2 passes"},
		// The registration function only runs once, even though the checks it
		// registers are re-run to apply overlapping fixes.
		{name: "test_register_fn_runs_once", prints: []string{"[//fix_test.star:38] register", "[//fix_test.star:2] pass"}},
		// Re-runs don't print, so the check's output appears only once.
		{name: "test_same_line_fixes", prints: []string{"[//fix_test.star:2] pass"}},
	}
	if diff := cmp.Diff(want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
		t.Fatalf("Unexpected test results (-want +got):\n%s", diff)
	}
}

func TestRunTests_ExplicitFileArgs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "one_test.star", "def test_one(): pass\n")
	writeFile(t, root, "two_test.star", "def test_two(): fail('should not run')\n")

	rep := &capturingTestReporter{}
	err := RunTests(t.Context(), &Options{
		Dir:          root,
		Files:        []string{filepath.Join(root, "one_test.star")},
		TestReporter: rep,
	})
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	want := []testResultRecord{
		{name: "test_one"},
	}
	if diff := cmp.Diff(want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
		t.Fatalf("Unexpected test results (-want +got):\n%s", diff)
	}
}

func TestRunTests_Subdir(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// Windows can't execute shebang scripts, so use an equivalent batch file.
	toolName, toolContents := "tool.sh", "#!/bin/sh\necho \"from-prebuilt:$1\"\n"
	if runtime.GOOS == "windows" {
		toolName, toolContents = "tool.bat", "@echo from-prebuilt:%1\r\n"
	}
	toolPath := filepath.Join(root, "prebuilt", toolName)
	if err := os.MkdirAll(filepath.Dir(toolPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolPath, []byte(toolContents), 0o700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, root, "build/sub_test.star", ""+
		"def _cb(ctx):\n"+
		"    for f in ctx.scm.affected_files():\n"+
		"        content = str(ctx.io.read_file(f))\n"+
		"        out = ctx.os.exec([ctx.scm.root + '/../prebuilt/"+toolName+"', f]).wait().stdout.strip()\n"+
		"        ctx.emit.finding(\n"+
		"            level = 'warning',\n"+
		"            message = out,\n"+
		"            filepath = f,\n"+
		"            line = 1,\n"+
		"            col = 1,\n"+
		"            end_line = 1,\n"+
		"            end_col = len(content) + 1,\n"+
		"            replacements = [content + '_fixed'],\n"+
		"        )\n"+
		"\n"+
		"def test_subdir_real_exec():\n"+
		"    res = testing.run(\n"+
		"        _cb,\n"+
		"        subdir = 'build',\n"+
		"        files = {\n"+
		"            'BUILD.gn': 'gn_content',\n"+
		"            'sub/defs.gni': 'gni_content',\n"+
		"        },\n"+
		"    )\n"+
		"    asserts.eq(len(res.findings), 2)\n"+
		"    asserts.eq(res.findings[0].filepath, 'BUILD.gn')\n"+
		"    asserts.eq(res.findings[0].message, 'from-prebuilt:BUILD.gn')\n"+
		"    asserts.eq(res.findings[1].filepath, 'sub/defs.gni')\n"+
		"    asserts.eq(res.findings[1].message, 'from-prebuilt:sub/defs.gni')\n"+
		"    asserts.eq(res.files['BUILD.gn'], 'gn_content_fixed')\n"+
		"    asserts.eq(res.files['sub/defs.gni'], 'gni_content_fixed')\n"+
		"\n"+
		"def test_subdir_mock_exec():\n"+
		"    res = testing.run(\n"+
		"        _cb,\n"+
		"        subdir = 'build',\n"+
		"        files = {'BUILD.gn': 'gn_content'},\n"+
		"        exec_mocks = [\n"+
		"            testing.exec_mock(\n"+
		"                cmd = [testing.root + '/../prebuilt/"+toolName+"', 'BUILD.gn'],\n"+
		"                stdout = 'from-mock:BUILD.gn\\n',\n"+
		"            ),\n"+
		"        ],\n"+
		"    )\n"+
		"    asserts.eq(len(res.findings), 1)\n"+
		"    asserts.eq(res.findings[0].message, 'from-mock:BUILD.gn')\n")

	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	}); err != nil {
		t.Fatalf("Unexpected error: %v (results: %+v)", err, rep.results)
	}
	want := []testResultRecord{
		{name: "test_subdir_mock_exec"},
		{name: "test_subdir_real_exec"},
	}
	if diff := cmp.Diff(want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
		t.Fatalf("Unexpected test results (-want +got):\n%s", diff)
	}
}

func TestRunTests_RunfilesSymlinkTree(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	t.Parallel()
	checkoutDir := t.TempDir()
	runfilesDir := t.TempDir()

	writeFile(t, checkoutDir, "shac.textproto", "min_shac_version: \"0.1.0\"\n")
	toolSrc := filepath.Join(checkoutDir, "prebuilt", "tool.sh")
	if err := os.MkdirAll(filepath.Dir(toolSrc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(toolSrc, []byte("#!/bin/sh\necho \"runfiles-ok\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, checkoutDir, "scripts/shac/checks.star", ""+
		"def _cb(ctx):\n"+
		"    out = ctx.os.exec([ctx.scm.root + '/prebuilt/tool.sh']).wait().stdout.strip()\n"+
		"    ctx.emit.finding(level = 'notice', message = out)\n"+
		"cb = shac.check(_cb)\n")
	writeFile(t, checkoutDir, "scripts/shac/checks_test.star", ""+
		"load('//scripts/shac/checks.star', 'cb')\n"+
		"def test_symlinked():\n"+
		"    res = testing.run(cb, files = {'foo.txt': 'hi'})\n"+
		"    asserts.eq(len(res.findings), 1)\n"+
		"    asserts.eq(res.findings[0].message, 'runfiles-ok')\n")

	for _, rel := range []string{
		"shac.textproto",
		"prebuilt/tool.sh",
		"scripts/shac/checks.star",
		"scripts/shac/checks_test.star",
	} {
		dst := filepath.Join(runfilesDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(checkoutDir, filepath.FromSlash(rel))
		relTarget, err := filepath.Rel(filepath.Dir(dst), src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(relTarget, dst); err != nil {
			t.Fatal(err)
		}
	}

	for _, files := range [][]string{
		nil,
		{filepath.Join(runfilesDir, "scripts/shac/checks_test.star")},
	} {
		rep := &capturingTestReporter{}
		if err := RunTests(t.Context(), &Options{
			Dir:          runfilesDir,
			Files:        files,
			TestReporter: rep,
		}); err != nil {
			t.Fatalf("Unexpected error (files=%v): %v (results: %+v)", files, err, rep.results)
		}
		want := []testResultRecord{
			{name: "test_symlinked"},
		}
		if diff := cmp.Diff(want, rep.results, cmp.AllowUnexported(testResultRecord{})); diff != "" {
			t.Fatalf("Unexpected test results (files=%v) (-want +got):\n%s", files, diff)
		}
	}
}

type testNoopReport struct{}

func (testNoopReport) EmitFinding(ctx context.Context, check string, level Level, message, root, file string, s Span, replacements []string, edits []Edit, props map[string]string) error {
	return nil
}

func (testNoopReport) EmitCommitMessageFinding(ctx context.Context, check string, level Level, message string, commitHash string, commitMessage string, s Span, props map[string]string) error {
	return nil
}

func (testNoopReport) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	return nil
}

func (testNoopReport) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level Level, err error) {
}

func (testNoopReport) Print(ctx context.Context, check, file string, line int, message string) {
}

func TestRunTests_WriteFileDoesNotModifyRealCheckout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "README.md", "original")
	writeFile(t, root, "a_test.star", ""+
		"def _write(cmd):\n"+
		"    testing.write_file('README.md', 'updated')\n"+
		"def _cb(ctx):\n"+
		"    ctx.os.exec(['tool']).wait()\n"+
		"    ctx.emit.finding(level = 'notice', message = str(ctx.io.read_file('README.md')))\n"+
		"def test_write():\n"+
		"    res = testing.run(\n"+
		"        _cb,\n"+
		"        exec_mocks = [testing.exec_mock(cmd = ['tool'], handler = _write)],\n"+
		"    )\n"+
		"    asserts.eq(res.findings[0].message, 'updated')\n")
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{Dir: root, TestReporter: rep}); err != nil {
		t.Fatalf("Unexpected error: %v (results: %+v)", err, rep.results)
	}
	got, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "original" {
		t.Errorf("Real README.md was modified: %q", got)
	}
}

func TestDetachFromRealRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	t.Parallel()
	realRoot := t.TempDir()
	testRoot := t.TempDir()
	writeFile(t, realRoot, "README.md", "original")
	writeFile(t, realRoot, "scripts/a.txt", "a")
	for _, name := range []string{"README.md", "scripts"} {
		if err := os.Symlink(filepath.Join(realRoot, name), filepath.Join(testRoot, name)); err != nil {
			t.Fatal(err)
		}
	}

	for _, rel := range []string{"README.md", "scripts/out.txt", "new/dir/file.txt"} {
		p := filepath.Join(testRoot, filepath.FromSlash(rel))
		if err := detachFromRealRoot(testRoot, p); err != nil {
			t.Fatalf("detachFromRealRoot(%q): %v", rel, err)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("updated"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if got, err := os.ReadFile(filepath.Join(realRoot, "README.md")); err != nil || string(got) != "original" {
		t.Errorf("Real README.md = %q, %v; want unmodified", got, err)
	}
	if _, err := os.Stat(filepath.Join(realRoot, "scripts", "out.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Expected scripts/out.txt not to be written to the real checkout, got %v", err)
	}
	// Siblings of the written file should stay visible in the test root.
	if got, err := os.ReadFile(filepath.Join(testRoot, "scripts", "a.txt")); err != nil || string(got) != "a" {
		t.Errorf("Test root scripts/a.txt = %q, %v; want %q", got, err, "a")
	}
}

func TestRunTests_Cancel(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "a_test.star", ""+
		"def test_loop():\n"+
		"    while True:\n"+
		"        pass\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// TestRun_CancelStopsStarlark cancels when the check calls print(), but
	// `shac test` doesn't report a test's print() output until the test
	// finishes, so that can't work here. Cancel after a short delay instead.
	// The exact delay doesn't matter: the test should see context.Canceled
	// whether the cancellation happens before or during test_loop.
	time.AfterFunc(10*time.Millisecond, cancel)
	rep := &capturingTestReporter{}
	err := runWithDeadline(t, func() error {
		return RunTests(ctx, &Options{Dir: root, TestReporter: rep})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %s", err)
	}
	if len(rep.results) != 0 {
		t.Fatalf("canceled tests shouldn't be reported, got %v", rep.results)
	}
}

func TestRunTests_CommitInspectionAndOldContent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	writeFile(t, root, "commit_test.star", ""+
		"def test_commit_files_and_uncommitted():\n"+
		"    def _check(ctx):\n"+
		"        without = ctx.scm.commits()\n"+
		"        asserts.eq([c.hash for c in without], ['c2', 'c1'])\n"+
		"        with_uncommitted = ctx.scm.commits(include_uncommitted = True)\n"+
		"        asserts.eq([c.hash for c in with_uncommitted], ['', 'c2', 'c1'])\n"+
		"\n"+
		"        u = with_uncommitted[0]\n"+
		"        asserts.eq(u.message, '')\n"+
		"        asserts.eq(sorted(u.changed_files().keys()), ['a.txt'])\n"+
		"        asserts.eq(str(u.read_file('a.txt')), 'u1\\nu2\\n')\n"+
		"        asserts.eq(str(u.read_file('a.txt', size = 2)), 'u1')\n"+
		"        # Falls back to workspace files when not in uncommitted_files.\n"+
		"        asserts.eq(str(u.read_file('ws.txt')), 'workspace\\n')\n"+
		"        asserts.fails(lambda: ctx.emit.commit_message_finding(level = 'error', message = 'x', commit = u), 'uncommitted')\n"+
		"\n"+
		"        c2 = with_uncommitted[1]\n"+
		"        asserts.eq(sorted(c2.changed_files().keys()), ['a.txt'])\n"+
		"        asserts.eq(sorted(c2.changed_files(include_deleted = True).keys()), ['a.txt', 'del.txt'])\n"+
		"        asserts.eq(str(c2.read_file('a.txt')), 'line1\\nline3\\n')\n"+
		"        asserts.eq(str(c2.read_file('ctx.txt')), 'context\\n')\n"+
		"        asserts.fails(lambda: c2.read_file('del.txt'), 'not found')\n"+
		"        meta = c2.changed_files()['a.txt']\n"+
		"        asserts.eq(str(meta.old_content()), 'line1\\nline2\\nline3\\n')\n"+
		"        asserts.eq(str(meta.old_content(size = 5)), 'line1')\n"+
		"        asserts.eq(meta.affected_lines(), ())\n"+
		"\n"+
		"        c1 = with_uncommitted[2]\n"+
		"        asserts.eq(c1.changed_files(), {})\n"+
		"        asserts.fails(lambda: c1.read_file('a.txt'), 'not found')\n"+
		"\n"+
		"    testing.run(\n"+
		"        _check,\n"+
		"        files = {'ws.txt': 'workspace\\n'},\n"+
		"        uncommitted_files = {\n"+
		"            'a.txt': testing.file(content = 'u1\\nu2\\n', old_content = 'u1\\n'),\n"+
		"        },\n"+
		"        commits = [\n"+
		"            testing.commit(\n"+
		"                hash = 'c2',\n"+
		"                message = 'second',\n"+
		"                files = {\n"+
		"                    'a.txt': testing.file(\n"+
		"                        content = 'line1\\nline3\\n',\n"+
		"                        old_content = 'line1\\nline2\\nline3\\n',\n"+
		"                    ),\n"+
		"                    'ctx.txt': testing.file(content = 'context\\n', affected = False),\n"+
		"                    'del.txt': testing.file(action = 'D'),\n"+
		"                },\n"+
		"            ),\n"+
		"            testing.commit(hash = 'c1', message = 'first'),\n"+
		"        ],\n"+
		"    )\n"+
		"\n"+
		"def test_old_content():\n"+
		"    def _check(ctx):\n"+
		"        f = ctx.scm.affected_files()\n"+
		"        asserts.eq(str(f['replace.txt'].old_content()), 'a\\nb\\nc\\n')\n"+
		"        asserts.eq(f['replace.txt'].affected_lines(), ((2, 'b2'), (3, 'b3')))\n"+
		"        asserts.eq(f['trailing_nl.txt'].affected_lines(), ((2, 'b'),))\n"+
		"        asserts.eq(f['new.txt'].old_content(), None)\n"+
		"        unchanged = ctx.scm.all_files()['unchanged.txt']\n"+
		"        asserts.eq(str(unchanged.old_content()), 'same\\n')\n"+
		"        asserts.eq(unchanged.affected_lines(), ((1, 'same'), (2, '')))\n"+
		"        asserts.eq(unchanged.affected_lines(changed_only = True), ())\n"+
		"\n"+
		"    testing.run(\n"+
		"        _check,\n"+
		"        files = {\n"+
		"            'replace.txt': testing.file(old_content = 'a\\nb\\nc\\n', content = 'a\\nb2\\nb3\\nc\\n'),\n"+
		"            'trailing_nl.txt': testing.file(old_content = 'a\\nb\\n', content = 'a\\nb'),\n"+
		"            'new.txt': 'hi\\n',\n"+
		"            'unchanged.txt': testing.file(content = 'same\\n', old_content = 'same\\n', affected = False),\n"+
		"        },\n"+
		"    )\n"+
		"    asserts.fails(\n"+
		"        lambda: testing.file(action = 'A', old_content = 'x'),\n"+
		"        'cannot be specified when action is \"A\"',\n"+
		"    )\n"+
		"\n"+
		"def test_duplicate_commit_hashes_rejected():\n"+
		"    asserts.fails(\n"+
		"        lambda: testing.run(\n"+
		"            lambda ctx: None,\n"+
		"            commits = [testing.commit(message = 'a'), testing.commit(message = 'b')],\n"+
		"        ),\n"+
		"        'duplicate commit hash',\n"+
		"    )\n"+
		"    asserts.fails(\n"+
		"        lambda: testing.run(\n"+
		"            lambda ctx: None,\n"+
		"            commits = [struct(hash = '', message = 'a')],\n"+
		"        ),\n"+
		"        'must not be empty',\n"+
		"    )\n"+
		"\n"+
		"def test_subdir_commits_and_uncommitted():\n"+
		"    def _check(ctx):\n"+
		"        cs = ctx.scm.commits(include_uncommitted = True)\n"+
		"        asserts.eq([c.hash for c in cs], ['', 'c1'])\n"+
		"        asserts.eq(sorted(cs[0].changed_files().keys()), ['u.txt'])\n"+
		"        asserts.eq(str(cs[0].read_file('u.txt', size = None)), 'uncommitted\\n')\n"+
		"        asserts.eq(sorted(cs[1].changed_files().keys()), ['f.txt'])\n"+
		"        asserts.eq(str(cs[1].read_file('f.txt')), 'committed\\n')\n"+
		"\n"+
		"    testing.run(\n"+
		"        _check,\n"+
		"        subdir = 'sub',\n"+
		"        files = {'f.txt': 'committed\\n'},\n"+
		"        uncommitted_files = {'u.txt': 'uncommitted\\n'},\n"+
		"        commits = [testing.commit(hash = 'c1', files = {'f.txt': 'committed\\n'})],\n"+
		"    )\n"+
		"\n"+
		"def test_fix_preserves_old_content():\n"+
		"    def _check(ctx):\n"+
		"        meta = ctx.scm.affected_files()['a.txt']\n"+
		"        asserts.eq(str(meta.old_content()), 'orig\\n')\n"+
		"        content = str(ctx.io.read_file('a.txt'))\n"+
		"        if content.startswith('a'):\n"+
		"            ctx.emit.finding(\n"+
		"                level = 'error',\n"+
		"                message = 'fix a',\n"+
		"                filepath = 'a.txt',\n"+
		"                line = 1,\n"+
		"                col = 1,\n"+
		"                end_col = 2,\n"+
		"                replacements = ['b'],\n"+
		"            )\n"+
		"        if content.endswith('c\\n'):\n"+
		"            ctx.emit.finding(\n"+
		"                level = 'error',\n"+
		"                message = 'fix c',\n"+
		"                filepath = 'a.txt',\n"+
		"                line = 1,\n"+
		"                col = 3,\n"+
		"                end_col = 4,\n"+
		"                replacements = ['d'],\n"+
		"            )\n"+
		"\n"+
		"    res = testing.run(\n"+
		"        _check,\n"+
		"        files = {'a.txt': testing.file(content = 'a c\\n', old_content = 'orig\\n')},\n"+
		"    )\n"+
		"    asserts.eq(res.files['a.txt'], 'b d\\n')\n"+
		"\n"+
		"def test_commit_equality_and_is_merge():\n"+
		"    def _check(ctx):\n"+
		"        asserts.eq(ctx.scm.commits(), ctx.scm.commits())\n"+
		"        with_uncommitted = ctx.scm.commits(include_uncommitted = True)\n"+
		"        asserts.eq(with_uncommitted[1:], ctx.scm.commits())\n"+
		"        asserts.true(with_uncommitted[1] in ctx.scm.commits())\n"+
		"        asserts.eq([c.is_merge for c in with_uncommitted], [False, True, False])\n"+
		"\n"+
		"    files_dict = {'a.txt': 'v1\\n'}\n"+
		"    c1 = testing.commit(hash = 'c1', files = files_dict, is_merge = True)\n"+
		"    # Caller's files dict must not be frozen by testing.commit().\n"+
		"    files_dict['b.txt'] = 'v2\\n'\n"+
		"    c2 = testing.commit(hash = 'c2', files = files_dict)\n"+
		"    asserts.fails(\n"+
		"        lambda: testing.commit(hash = 'bad', files = {'../escape': 'x'}),\n"+
		"        'invalid relative path',\n"+
		"    )\n"+
		"    testing.run(\n"+
		"        _check,\n"+
		"        files = {'a.txt': 'v1\\n'},\n"+
		"        uncommitted_files = {'u.txt': 'dirty\\n'},\n"+
		"        commits = [c1, c2],\n"+
		"    )\n"+
		"\n"+
		"def test_old_content_disables_autojunk():\n"+
		"    old = 'x\\n' * 200\n"+
		"    new = 'y\\n' + ('x\\n' * 200)\n"+
		"    def _check(ctx):\n"+
		"        meta = ctx.scm.affected_files()['big.txt']\n"+
		"        asserts.eq(meta.affected_lines(changed_only = True), ((1, 'y'),))\n"+
		"\n"+
		"    testing.run(\n"+
		"        _check,\n"+
		"        files = {'big.txt': testing.file(content = new, old_content = old)},\n"+
		"    )\n"+
		"\n"+
		"def test_fix_updates_uncommitted_files_on_rerun():\n"+
		"    def _check(ctx):\n"+
		"        c = ctx.scm.commits(include_uncommitted = True)[0]\n"+
		"        meta = c.changed_files()['a.txt']\n"+
		"        asserts.eq(str(meta.old_content()), 'orig\\n')\n"+
		"        content = str(c.read_file('a.txt'))\n"+
		"        if content.startswith('a'):\n"+
		"            ctx.emit.finding(\n"+
		"                level = 'error',\n"+
		"                message = 'fix a',\n"+
		"                filepath = 'a.txt',\n"+
		"                line = 1,\n"+
		"                col = 1,\n"+
		"                end_col = 2,\n"+
		"                replacements = ['b'],\n"+
		"            )\n"+
		"        if content.endswith('c\\n'):\n"+
		"            ctx.emit.finding(\n"+
		"                level = 'error',\n"+
		"                message = 'fix c',\n"+
		"                filepath = 'a.txt',\n"+
		"                line = 1,\n"+
		"                col = 3,\n"+
		"                end_col = 4,\n"+
		"                replacements = ['d'],\n"+
		"            )\n"+
		"\n"+
		"    res = testing.run(\n"+
		"        _check,\n"+
		"        files = {'a.txt': testing.file(content = 'a c\\n', old_content = 'orig\\n')},\n"+
		"        uncommitted_files = {'a.txt': testing.file(content = 'a c\\n', old_content = 'orig\\n')},\n"+
		"    )\n"+
		"    asserts.eq(res.files['a.txt'], 'b d\\n')\n")

	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{Dir: root, TestReporter: rep}); err != nil {
		t.Fatalf("RunTests failed: %s (results: %+v)", err, rep.results)
	}
	if len(rep.results) != 8 {
		t.Fatalf("expected 8 test results, got %d: %+v", len(rep.results), rep.results)
	}
}

func TestRunTests_LazyPackages(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "repo")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, parent, "shared/api.star", "VALUE = 42\n")

	// Declare three dependencies: one present via parent-traversing local_path,
	// one missing local_path, and one unfetchable remote dependency.
	writeFile(t, root, "shac.textproto", ""+
		"requirements {\n"+
		"  direct {\n"+
		"    url: \"example.com/present\"\n"+
		"    alias: \"present\"\n"+
		"    local_path: \"../shared\"\n"+
		"  }\n"+
		"  direct {\n"+
		"    url: \"example.com/missing\"\n"+
		"    alias: \"missing\"\n"+
		"    local_path: \"third_party/missing\"\n"+
		"  }\n"+
		"  direct {\n"+
		"    url: \"example.invalid/unreachable\"\n"+
		"    alias: \"unreachable\"\n"+
		"    version: \"0123456789abcdef0123456789abcdef01234567\"\n"+
		"  }\n"+
		"}\n")

	writeFile(t, root, "unrelated_test.star", ""+
		"def test_ok():\n"+
		"    asserts.eq(1 + 1, 2)\n")
	writeFile(t, root, "present_test.star", ""+
		"load(\"@present//api.star\", \"VALUE\")\n"+
		"load(\"@example.com/present//api.star\", URL_VALUE = \"VALUE\")\n"+
		"def test_present():\n"+
		"    asserts.eq(VALUE, 42)\n"+
		"    asserts.eq(URL_VALUE, 42)\n")
	writeFile(t, root, "missing_test.star", ""+
		"load(\"@missing//api.star\", \"NOPE\")\n"+
		"def test_missing():\n"+
		"    asserts.eq(NOPE, 1)\n")
	writeFile(t, root, "unknown_test.star", ""+
		"load(\"@unknown//api.star\", \"NOPE\")\n"+
		"def test_unknown():\n"+
		"    asserts.eq(NOPE, 1)\n")

	// Running tests that do not load missing or unreachable dependencies must
	// succeed without touching missing directories or the network.
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		Files:        []string{filepath.Join(root, "unrelated_test.star"), filepath.Join(root, "present_test.star")},
		TestReporter: rep,
	}); err != nil {
		t.Fatalf("RunTests failed: %s", err)
	}
	if len(rep.results) != 2 {
		t.Fatalf("expected 2 test results, got %d: %+v", len(rep.results), rep.results)
	}

	// Loading a missing local_path dependency fails lazily with a clear error.
	err := RunTests(t.Context(), &Options{
		Dir:          root,
		Files:        []string{filepath.Join(root, "missing_test.star")},
		TestReporter: &capturingTestReporter{},
	})
	if err == nil || !strings.Contains(err.Error(), "local_path for example.com/missing") {
		t.Fatalf("expected missing local_path error, got: %s", err)
	}

	// Loading an undeclared package still reports "package not found".
	err = RunTests(t.Context(), &Options{
		Dir:          root,
		Files:        []string{filepath.Join(root, "unknown_test.star")},
		TestReporter: &capturingTestReporter{},
	})
	if err == nil || !strings.Contains(err.Error(), "package not found") {
		t.Fatalf("expected package not found error, got: %s", err)
	}
}

func TestRunTests_LazyRemotePackage(t *testing.T) {
	// Not parallel: uses t.Setenv for GIT_CONFIG_* URL rewriting.
	depRepo := t.TempDir()
	initGit(t, depRepo)
	writeFile(t, depRepo, "api.star", "REMOTE_VAL = \"from_git\"\n")
	runGit(t, depRepo, "add", "api.star")
	runGit(t, depRepo, "commit", "-m", "initial")
	sha := strings.TrimSpace(runGit(t, depRepo, "rev-parse", "HEAD"))

	root := t.TempDir()
	cacheDir := t.TempDir()
	writeFile(t, root, "shac.textproto", ""+
		"requirements {\n"+
		"  direct {\n"+
		"    url: \"example.com/remote\"\n"+
		"    alias: \"remote\"\n"+
		"    version: \""+sha+"\"\n"+
		"  }\n"+
		"}\n")
	writeFile(t, root, "remote_test.star", ""+
		"load(\"@remote//api.star\", \"REMOTE_VAL\")\n"+
		"def test_remote():\n"+
		"    asserts.eq(REMOTE_VAL, \"from_git\")\n")

	t.Setenv("GIT_CONFIG_GLOBAL", "")
	t.Setenv("GIT_CONFIG_SYSTEM", "")
	t.Setenv("GIT_CONFIG_NOGLOBAL", "true")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "true")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url."+depRepo+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "https://example.com/remote")

	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		cacheDir:     cacheDir,
		Files:        []string{filepath.Join(root, "remote_test.star")},
		TestReporter: rep,
	}); err != nil {
		t.Fatalf("RunTests with lazy remote package failed: %s", err)
	}
	if len(rep.results) != 1 || rep.results[0].err != "" {
		t.Fatalf("unexpected test results: %+v", rep.results)
	}
}

func TestRunTests_MultiEditFixes(t *testing.T) {
	t.Parallel()
	root := resolvedTempDir(t)
	writeFile(t, root, "multi_edit_fix_test.star", `
def _multi_edit_check(ctx):
    text = str(ctx.io.read_file("a.py"))
    if not text.startswith("import foo"):
        ctx.emit.finding(
            level = "error",
            message = "add import and replace call",
            filepath = "a.py",
            line = 2,
            edits = [
                shac.edit("import foo\n", line = 1, col = 1, end_col = 1),
                # Line 2: "x = '🚨' + bar() + baz()\n"
                # "x = '" (5) + "🚨" (4) + "' + " (4) = 13 -> "bar" at cols 14..17, "baz" at cols 22..25.
                shac.edit("foo.bar", line = 2, col = 14, end_col = 17),
                shac.edit("foo.baz", line = 2, col = 22, end_col = 25),
                shac.edit("# eof\n", line = 3, col = 1, end_col = 1),
            ],
        )

def test_multi_edit_applied_with_utf8_and_eof():
    src = "a = 1\nx = '🚨' + bar() + baz()\n"
    res = testing.run(_multi_edit_check, files = {"a.py": src})
    asserts.eq(
        res.files["a.py"],
        "import foo\na = 1\nx = '🚨' + foo.bar() + foo.baz()\n# eof\n",
    )
    asserts.eq(len(res.findings), 1)
    asserts.eq(len(res.findings[0].edits), 4)

def _register_conflicting():
    def f1(ctx):
        lines = str(ctx.io.read_file("f.txt")).splitlines()
        if lines[0] == "line1":
            ctx.emit.finding(
                level = "error",
                message = "f1",
                filepath = "f.txt",
                edits = [
                    shac.edit("TOP\n", line = 1),
                    shac.edit("A_", line = 5, col = 1, end_col = 3),
                ],
            )
    def f2(ctx):
        lines = str(ctx.io.read_file("f.txt")).splitlines()
        if lines[2].startswith("li"):
            ctx.emit.finding(
                level = "error",
                message = "f2",
                filepath = "f.txt",
                edits = [
                    shac.edit("B_", line = 3, col = 1, end_col = 3),
                    shac.edit("END", line = 5, col = 3, end_col = 6),
                ],
            )
    def f3(ctx):
        lines = str(ctx.io.read_file("f.txt")).splitlines()
        if lines[2].endswith("ne3"):
            ctx.emit.finding(
                level = "error",
                message = "f3",
                filepath = "f.txt",
                edits = [shac.edit("MID", line = 3, col = 3, end_col = 6)],
            )
    shac.register_check(f1)
    shac.register_check(f2)
    shac.register_check(f3)

def test_multi_edit_conflict_convergence():
    src = "line1\nline2\nline3\nline4\nline5\n"
    res = testing.run(_register_conflicting, files = {"f.txt": src})
    asserts.eq(res.files["f.txt"], "TOP\nline2\nB_MID\nline4\nA_END\n")
    # Pass-1 findings are preserved (all three emitted).
    asserts.eq(sorted([f.message for f in res.findings]), ["f1", "f2", "f3"])

def _fmt_edits(ctx):
    if str(ctx.io.read_file("x.txt")) == "1,2\n":
        ctx.emit.finding(
            level = "error",
            filepath = "x.txt",
            edits = [
                shac.edit("one", line = 1, col = 1, end_col = 2),
                shac.edit("two", line = 1, col = 3, end_col = 4),
            ],
        )

def test_formatter_multi_edit():
    res = testing.run(shac.check(_fmt_edits, formatter = True), files = {"x.txt": "1,2\n"})
    asserts.eq(res.files["x.txt"], "one,two\n")
    asserts.eq(
        res.findings,
        (
            testing.finding(
                level = "error",
                message = "File not formatted. Run `+"`shac fmt`"+` to fix.",
                filepath = "x.txt",
                edits = (
                    shac.edit("one", line = 1, col = 1, end_col = 2),
                    shac.edit("two", line = 1, col = 3, end_col = 4),
                ),
            ),
        ),
    )
`)
	rep := &capturingTestReporter{}
	if err := RunTests(t.Context(), &Options{
		Dir:          root,
		TestReporter: rep,
	}); err != nil {
		for _, r := range rep.results {
			if r.err != "" {
				t.Errorf("%s failed: %s", r.name, r.err)
			}
		}
		t.Fatalf("RunTests failed: %v", err)
	}
	if len(rep.results) != 3 {
		t.Fatalf("got %d results, want 3", len(rep.results))
	}
}
