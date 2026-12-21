# Copyright 2026 The Shac Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

load("go.star", "gosec", "ineffassign", "no_fork_without_lock", "shadow", "staticcheck")

_GO_INSTALL_MOCK = testing.exec_mock(
    cmd = ["go", "install", testing.any_args],
)

def test_gosec_pass():
    res = testing.run(
        gosec,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [
                    ".tools/gobin/gosec",
                    "-fmt=json",
                    "-quiet",
                    "-exclude=G204,G304,G703",
                    "-exclude-dir=.tools",
                    "-exclude-dir=internal/engine/testdata",
                    "./...",
                ],
                retcode = 0,
                stdout = "",
            ),
        ],
    )
    asserts.eq(res.findings, ())

def test_gosec_fail():
    gosec_output = json.encode({
        "Golang errors": {
            testing.root + "/main.go": [
                {"line": "3", "column": "7", "error": "undefined: foo"},
            ],
            testing.root + "/unaffected.go": [
                {"line": "1", "column": "1", "error": "ignored"},
            ],
        },
        "Issues": [
            {
                "file": testing.root + "/main.go",
                "line": "12-14",
                "column": "4",
                "rule_id": "G101",
                "details": "Potential hardcoded credentials",
            },
            {
                "file": testing.root + "/unaffected.go",
                "line": "5",
                "column": "1",
                "rule_id": "G101",
                "details": "Ignored unaffected file",
            },
        ],
    })
    res = testing.run(
        gosec,
        files = {
            "main.go": "package main\n",
            "unaffected.go": testing.file(content = "package main\n", affected = False),
        },
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [
                    ".tools/gobin/gosec",
                    "-fmt=json",
                    "-quiet",
                    "-exclude=G204,G304,G703",
                    "-exclude-dir=.tools",
                    "-exclude-dir=internal/engine/testdata",
                    "./...",
                ],
                retcode = 1,
                stdout = gosec_output,
            ),
        ],
    )
    asserts.eq(
        res.findings,
        (
            testing.finding(
                filepath = "main.go",
                line = 3,
                col = 7,
                level = "error",
                message = "undefined: foo",
            ),
            testing.finding(
                filepath = "main.go",
                line = 12,
                col = 4,
                level = "error",
                message = "G101: Potential hardcoded credentials",
            ),
        ),
    )

def test_ineffassign_pass():
    res = testing.run(
        ineffassign,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/ineffassign", "./..."],
                retcode = 0,
            ),
        ],
    )
    asserts.eq(res.findings, ())

def test_ineffassign_fail():
    line = testing.root + "/main.go:10:5: ineffectual assignment to err"
    res = testing.run(
        ineffassign,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/ineffassign", "./..."],
                retcode = 3,
                stderr = line + "\n" + line + "\n",
            ),
        ],
    )
    asserts.eq(
        res.findings,
        (
            testing.finding(
                filepath = "main.go",
                line = 10,
                col = 5,
                level = "error",
                message = "ineffectual assignment to err",
            ),
        ),
    )

def test_staticcheck_pass():
    res = testing.run(
        staticcheck,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/staticcheck", "-f=json", "./..."],
                retcode = 0,
            ),
        ],
    )
    asserts.eq(res.findings, ())

def test_staticcheck_fail():
    finding_json = json.encode({
        "severity": "warning",
        "message": "SA1000: invalid regular expression",
        "location": {
            "file": testing.root + "/main.go",
            "line": 8,
            "column": 3,
        },
        "end": {
            "line": 8,
            "column": 12,
        },
    })
    res = testing.run(
        staticcheck,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/staticcheck", "-f=json", "./..."],
                retcode = 1,
                stdout = finding_json + "\n",
            ),
        ],
    )
    asserts.eq(
        res.findings,
        (
            testing.finding(
                filepath = "main.go",
                line = 8,
                col = 3,
                end_line = 8,
                end_col = 12,
                level = "warning",
                message = "SA1000: invalid regular expression",
            ),
        ),
    )

def test_shadow_pass():
    res = testing.run(
        shadow,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/shadow", "-test=false", "-json", "./..."],
                stdout = "{}",
            ),
        ],
    )
    asserts.eq(res.findings, ())

def test_shadow_fail():
    shadow_out = json.encode({
        "example.com/pkg": {
            "shadow": [
                {
                    "posn": testing.root + "/main.go:15:6",
                    "message": 'declaration of "err" shadows declaration at line 10',
                },
            ],
        },
    })
    res = testing.run(
        shadow,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/shadow", "-test=false", "-json", "./..."],
                stdout = shadow_out,
            ),
        ],
    )
    asserts.eq(
        res.findings,
        (
            testing.finding(
                filepath = "main.go",
                line = 15,
                col = 6,
                level = "error",
                message = 'declaration of "err" shadows declaration at line 10',
            ),
        ),
    )

def test_no_fork_without_lock_pass():
    out = json.encode({
        "go.fuchsia.dev/shac-project/shac/internal/execsupport": {
            "fork_check": [
                {"posn": testing.root + "/internal/execsupport/execsupport.go:10:2", "message": "ok"},
            ],
        },
    })
    res = testing.run(
        no_fork_without_lock,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            testing.exec_mock(
                cmd = ["go", "run", "./internal/go_checks/fork_check", "-test=false", "-json", "./..."],
                stdout = out,
            ),
        ],
    )
    asserts.eq(res.findings, ())

def test_no_fork_without_lock_fail():
    out = json.encode({
        "go.fuchsia.dev/shac-project/shac/internal/execsupport": {
            "fork_check": [
                {"posn": testing.root + "/internal/execsupport/execsupport.go:10:2", "message": "ok"},
            ],
        },
        "go.fuchsia.dev/shac-project/shac/internal/other": {
            "fork_check": [
                {"posn": testing.root + "/main.go:22:9", "message": "do not call cmd.Run directly"},
            ],
        },
    })
    res = testing.run(
        no_fork_without_lock,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            testing.exec_mock(
                cmd = ["go", "run", "./internal/go_checks/fork_check", "-test=false", "-json", "./..."],
                stdout = out,
            ),
        ],
    )
    asserts.eq(
        res.findings,
        (
            testing.finding(
                filepath = "main.go",
                line = 22,
                col = 9,
                level = "error",
                message = "do not call cmd.Run directly",
            ),
        ),
    )

def test_no_fork_without_lock_missing_execsupport():
    asserts.fails(
        lambda: testing.run(
            no_fork_without_lock,
            files = {"main.go": "package main\n"},
            exec_mocks = [
                testing.exec_mock(
                    cmd = ["go", "run", "./internal/go_checks/fork_check", "-test=false", "-json", "./..."],
                    stdout = "{}",
                ),
            ],
        ),
        "execsupport package was not found",
    )

def test_shadow_end_positions():
    def posn(s):
        return testing.root + "/main.go:" + s

    stdout = json.encode({
        "example.com/pkg": {
            "shadow": [
                {"posn": posn("3:5"), "end": posn("3:9"), "message": "same line"},
                {"posn": posn("3:5"), "end": posn("5:2"), "message": "multiple lines"},
                # Ends that aren't after the start, aren't valid positions, or
                # are missing are ignored.
                {"posn": posn("3:5"), "end": posn("2:1"), "message": "end before start"},
                {"posn": posn("3:5"), "end": "-", "message": "invalid end"},
                {"posn": posn("3:5"), "message": "no end"},
                # A start without a column is reported without an end.
                {"posn": posn("3"), "end": posn("3:9"), "message": "no start column"},
            ],
        },
    })
    res = testing.run(
        shadow,
        files = {"main.go": "package main\n"},
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/shadow", "-test=false", "-json", "./..."],
                stdout = stdout,
            ),
        ],
    )
    asserts.eq(
        [(f.message, f.line, f.col, f.end_line, f.end_col) for f in res.findings],
        [
            ("same line", 3, 5, 3, 9),
            ("multiple lines", 3, 5, 5, 2),
            ("end before start", 3, 5, 0, 0),
            ("invalid end", 3, 5, 0, 0),
            ("no end", 3, 5, 0, 0),
            ("no start column", 3, 0, 0, 0),
        ],
    )

def test_shadow_unrecognized_position():
    asserts.fails(
        lambda: testing.run(
            shadow,
            files = {"main.go": "package main\n"},
            exec_mocks = [
                _GO_INSTALL_MOCK,
                testing.exec_mock(
                    cmd = [".tools/gobin/shadow", "-test=false", "-json", "./..."],
                    stdout = json.encode({"example.com/pkg": {"shadow": [{"posn": "/elsewhere/main.go:1:1", "message": "m"}]}}),
                ),
            ],
        ),
        "unrecognized position",
    )

def test_windows_paths():
    win_file = testing.root + "\\pkg\\main.go"
    files = {"pkg/main.go": "package pkg\n"}

    res = testing.run(
        gosec,
        files = files,
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [
                    ".tools/gobin/gosec",
                    "-fmt=json",
                    "-quiet",
                    "-exclude=G204,G304,G703",
                    "-exclude-dir=.tools",
                    "-exclude-dir=internal/engine/testdata",
                    "./...",
                ],
                retcode = 1,
                stdout = json.encode({
                    "Golang errors": {win_file: [{"line": "2", "column": "3", "error": "err"}]},
                    "Issues": [{"file": win_file, "line": "4", "column": "5", "rule_id": "G101", "details": "sec"}],
                }),
            ),
        ],
    )
    asserts.eq([f.filepath for f in res.findings], ["pkg/main.go", "pkg/main.go"])

    res = testing.run(
        ineffassign,
        files = files,
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/ineffassign", "./..."],
                retcode = 3,
                stderr = win_file + ":10:5: ineffectual assignment: x\n",
            ),
        ],
    )
    asserts.eq([(f.filepath, f.message) for f in res.findings], [("pkg/main.go", "ineffectual assignment: x")])

    res = testing.run(
        staticcheck,
        files = files,
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/staticcheck", "-f=json", "./..."],
                retcode = 1,
                stdout = json.encode({
                    "severity": "warning",
                    "message": "SA1000: bad regex",
                    "location": {"file": win_file, "line": 8, "column": 3},
                    "end": {"line": 0, "column": 0},
                }) + "\n",
            ),
        ],
    )
    asserts.eq([f.filepath for f in res.findings], ["pkg/main.go"])

    res = testing.run(
        shadow,
        files = files,
        exec_mocks = [
            _GO_INSTALL_MOCK,
            testing.exec_mock(
                cmd = [".tools/gobin/shadow", "-test=false", "-json", "./..."],
                stdout = json.encode({"pkg": {"shadow": [{"posn": win_file + ":15:6", "message": "shadowed"}]}}),
            ),
        ],
    )
    asserts.eq([f.filepath for f in res.findings], ["pkg/main.go"])

    res = testing.run(
        no_fork_without_lock,
        files = files,
        exec_mocks = [
            testing.exec_mock(
                cmd = ["go", "run", "./internal/go_checks/fork_check", "-test=false", "-json", "./..."],
                stdout = json.encode({
                    "go.fuchsia.dev/shac-project/shac/internal/execsupport": {"fork_check": [{"posn": win_file + ":1:1", "message": "ok"}]},
                    "go.fuchsia.dev/shac-project/shac/internal/other": {"fork_check": [{"posn": win_file + ":22:9", "message": "bad"}]},
                }),
            ),
        ],
    )
    asserts.eq([f.filepath for f in res.findings], ["pkg/main.go"])
