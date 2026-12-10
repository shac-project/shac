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

load("ifttt.star", "ifttt")

def test_basic_missing_and_satisfied():
    old = "# LINT.IfChange\nval = 1\n# LINT.ThenChange(b.txt)\n"
    new = "# LINT.IfChange\nval = 2\n# LINT.ThenChange(b.txt)\n"

    res = testing.run(
        ifttt,
        files = {"a.txt": new, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "aaaa1111bbbb2222",
                message = "Update val",
                files = {"a.txt": testing.file(content = new, old_content = old)},
            ),
        ],
    )
    asserts.eq(
        res.findings,
        (
            testing.finding(
                level = "error",
                filepath = "a.txt",
                line = 3,
                col = 1,
                end_col = 25,
                message = (
                    "Changes in the preceding block may need to be reflected in /b.txt. " +
                    "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message"
                ),
            ),
        ),
    )

    # Empty commits produces no findings.
    asserts.eq(testing.run(ifttt).findings, ())

    # Satisfied when b.txt is also changed (or deleted) in the same commit.
    res_ok = testing.run(
        ifttt,
        files = {"a.txt": new},
        commits = [
            testing.commit(
                hash = "aaaa1111bbbb2222",
                message = "Update val",
                files = {
                    "a.txt": testing.file(content = new, old_content = old),
                    "b.txt": testing.file(action = "D"),
                },
            ),
        ],
    )
    asserts.eq(res_ok.findings, ())

def test_comment_prefixes_and_multiline_then_change():
    old_go = (
        "// LINT.IfChange\n" +
        "const x = 1\n" +
        "// LINT.ThenChange(\n" +
        "//   /dir/b.txt,\n" +
        "//   //dir/c.txt,\n" +
        "//   lint_ifchange_target.py,\n" +
        "// )\n"
    )
    new_go = old_go.replace("const x = 1", "const x = 2")
    old_html = (
        "<!-- LINT.IfChange --> \n" +
        "<p>a</p>\n" +
        "<!-- LINT.ThenChange(\n" +
        "  ../root.txt,\n" +
        ") --> \n"
    )
    new_html = old_html.replace("<p>a</p>", "<p>b</p>")
    old_c = (
        "/* LINT.IfChange */\n" +
        "int x = 1;\n" +
        "/* LINT.ThenChange(\n" +
        "  other.c,\n" +
        ") */\n"
    )
    new_c = old_c.replace("int x = 1;", "int x = 2;")
    old_doc = (
        "/*\n" +
        " * LINT.IfChange\n" +
        " * doc = 1\n" +
        " * LINT.ThenChange(\n" +
        " *   doc.md,\n" +
        " * )\n" +
        " */\n"
    )
    new_doc = old_doc.replace("doc = 1", "doc = 2")

    res = testing.run(
        ifttt,
        files = {
            "sub/a.go": new_go,
            "sub/a.html": new_html,
            "sub/a.c": new_c,
            "sub/a.h": new_doc,
        },
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Edit multiple comment styles",
                files = {
                    "sub/a.go": testing.file(content = new_go, old_content = old_go),
                    "sub/a.html": testing.file(content = new_html, old_content = old_html),
                    "sub/a.c": testing.file(content = new_c, old_content = old_c),
                    "sub/a.h": testing.file(content = new_doc, old_content = old_doc),
                    "dir/b.txt": "updated\n",
                    "sub/lint_ifchange_target.py": "updated\n",
                },
            ),
        ],
    )
    asserts.eq(
        [(f.filepath, f.line, f.message) for f in res.findings],
        [
            (
                "sub/a.c",
                5,
                "Changes in the preceding block may need to be reflected in /sub/other.c. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
            (
                "sub/a.go",
                7,
                "Changes in the preceding block may need to be reflected in /dir/c.txt. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
            (
                "sub/a.h",
                6,
                "Changes in the preceding block may need to be reflected in /sub/doc.md. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
            (
                "sub/a.html",
                5,
                "Changes in the preceding block may need to be reflected in /root.txt. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
        ],
    )

def test_or_operator_and_labeled_regions():
    old_a = (
        "# LINT.IfChange(alpha)\n" +
        "a = 1\n" +
        "# LINT.ThenChange(b.txt:beta | c.txt)\n"
    )
    new_a = old_a.replace("a = 1", "a = 2")
    old_b = (
        "# LINT.IfChange(beta)\n" +
        "b = 1\n" +
        "# LINT.ThenChange()\n" +
        "other = 1\n"
    )

    # Touching b.txt outside beta does not satisfy b.txt:beta; OR emits one
    # finding naming all candidate targets including labels.
    new_b_outside = old_b.replace("other = 1", "other = 2")
    res_miss = testing.run(
        ifttt,
        files = {"a.txt": new_a, "b.txt": new_b_outside},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Edit alpha only",
                files = {
                    "a.txt": testing.file(content = new_a, old_content = old_a),
                    "b.txt": testing.file(content = new_b_outside, old_content = old_b),
                },
            ),
        ],
    )
    asserts.eq(
        [(f.filepath, f.line, f.message) for f in res_miss.findings],
        [
            (
                "a.txt",
                3,
                "Changes in the preceding block may need to be reflected in at least one of these targets: /b.txt:beta, /c.txt. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
        ],
    )

    # Touching b.txt inside beta satisfies the OR expression.
    new_b_inside = old_b.replace("b = 1", "b = 2")
    res_ok = testing.run(
        ifttt,
        files = {"a.txt": new_a, "b.txt": new_b_inside},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Edit alpha and beta",
                files = {
                    "a.txt": testing.file(content = new_a, old_content = old_a),
                    "b.txt": testing.file(content = new_b_inside, old_content = old_b),
                },
            ),
        ],
    )
    asserts.eq(res_ok.findings, ())

    # Newly added labeled target block (not pre-existing) and deleted target
    # file both satisfy incoming labeled references.
    res_new_label = testing.run(
        ifttt,
        files = {"a.txt": new_a, "b.txt": old_b},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Add b.txt with beta label",
                files = {
                    "a.txt": testing.file(content = new_a, old_content = old_a),
                    "b.txt": testing.file(content = old_b, action = "A"),
                },
            ),
        ],
    )
    asserts.eq(res_new_label.findings, ())

    res_del_label = testing.run(
        ifttt,
        files = {"a.txt": new_a},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Delete b.txt",
                files = {
                    "a.txt": testing.file(content = new_a, old_content = old_a),
                    "b.txt": testing.file(action = "D"),
                },
            ),
        ],
    )
    asserts.eq(res_del_label.findings, ())

    # Multiple missing AND targets emit a single combined finding naming each label.
    old_multi = "# LINT.IfChange\nx = 1\n# LINT.ThenChange(b.txt:one, b.txt:two)\n"
    new_multi = old_multi.replace("x = 1", "x = 2")
    res_multi = testing.run(
        ifttt,
        files = {"a.txt": new_multi},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Miss two labels in same file",
                files = {"a.txt": testing.file(content = new_multi, old_content = old_multi)},
            ),
        ],
    )
    asserts.eq(
        [f.message for f in res_multi.findings],
        [
            "Changes in the preceding block may need to be reflected in these targets: /b.txt:one, /b.txt:two. If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
        ],
    )

    # Same-file label target (:beta) and binary target satisfying a labeled target.
    old_same = (
        "# LINT.IfChange(alpha)\n" +
        "a = 1\n" +
        "# LINT.ThenChange(:beta, bin.dat:lbl)\n" +
        "# LINT.IfChange(beta)\n" +
        "b = 1\n" +
        "# LINT.ThenChange()\n"
    )
    new_same = old_same.replace("a = 1", "a = 2").replace("b = 1", "b = 2")
    res_same = testing.run(
        ifttt,
        files = {"a.txt": new_same, "bin.dat": "x\x00y"},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Same-file label and binary target",
                files = {
                    "a.txt": testing.file(content = new_same, old_content = old_same),
                    "bin.dat": testing.file(content = "x\x00y", old_content = "x\x00z"),
                },
            ),
        ],
    )
    asserts.eq(res_same.findings, ())

def test_pure_deletion_and_preexisting_semantics():
    # Pure deletion inside a pre-existing block must trigger IFTTT.
    old_del = "# LINT.IfChange\nline1\nline2\n# LINT.ThenChange(b.txt)\n"
    new_del = "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n"
    res_del = testing.run(
        ifttt,
        files = {"a.txt": new_del},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Delete line inside block",
                files = {"a.txt": testing.file(content = new_del, old_content = old_del)},
            ),
        ],
    )
    asserts.eq(len(res_del.findings), 1)
    asserts.eq(res_del.findings[0].line, 3)

    # Pure deletion inside a labeled pre-existing block must also trigger IFTTT.
    old_lbl_del = "# LINT.IfChange(sec)\nline1\nline2\n# LINT.ThenChange(b.txt)\n"
    new_lbl_del = "# LINT.IfChange(sec)\nline1\n# LINT.ThenChange(b.txt)\n"
    res_lbl_del = testing.run(
        ifttt,
        files = {"a.txt": new_lbl_del},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Delete line inside labeled block",
                files = {"a.txt": testing.file(content = new_lbl_del, old_content = old_lbl_del)},
            ),
        ],
    )
    asserts.eq(len(res_lbl_del.findings), 1)
    asserts.eq(res_lbl_del.findings[0].line, 3)

    # Pure deletion of a target line inside a multi-line ThenChange must NOT
    # false-positive when the body is unchanged.
    old_ml_then = "# LINT.IfChange\nline1\n# LINT.ThenChange(\n#   b.txt,\n#   c.txt,\n# )\n"
    new_ml_then = "# LINT.IfChange\nline1\n# LINT.ThenChange(\n#   b.txt,\n# )\n"
    res_ml_then = testing.run(
        ifttt,
        files = {"a.txt": new_ml_then},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Remove one target from multi-line ThenChange",
                files = {"a.txt": testing.file(content = new_ml_then, old_content = old_ml_then)},
            ),
        ],
    )
    asserts.eq(res_ml_then.findings, ())

    # Newly added LINT.IfChange block (not pre-existing) should not fire.
    res_new = testing.run(
        ifttt,
        files = {"a.txt": old_del},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Add new block",
                files = {"a.txt": testing.file(content = old_del, action = "A")},
            ),
        ],
    )
    asserts.eq(res_new.findings, ())

    # Pure deletion outside a pre-existing block must NOT fire.
    old_out = "before\n# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\nafter\n"
    new_out = "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n"
    res_out = testing.run(
        ifttt,
        files = {"a.txt": new_out},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Delete outside block",
                files = {"a.txt": testing.file(content = new_out, old_content = old_out)},
            ),
        ],
    )
    asserts.eq(res_out.findings, ())

    # Collapsing a multi-line ThenChange or deleting a line right after
    # ThenChange must NOT false-positive.
    old_collapse = "# LINT.IfChange\nline1\n# LINT.ThenChange(\n#   b.txt,\n# )\nafter\n"
    new_collapse = "# LINT.IfChange\nline1\n# LINT.ThenChange(c.txt)\n"
    res_collapse = testing.run(
        ifttt,
        files = {"a.txt": new_collapse},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Collapse ThenChange and delete trailing line",
                files = {"a.txt": testing.file(content = new_collapse, old_content = old_collapse)},
            ),
        ],
    )
    asserts.eq(res_collapse.findings, ())

    # Deleting a line immediately before ThenChange AND editing ThenChange in
    # the same hunk must still fire.
    new_del_and_then = "# LINT.IfChange\nline1\n# LINT.ThenChange(c.txt)\n"
    res_del_and_then = testing.run(
        ifttt,
        files = {"a.txt": new_del_and_then},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Delete content line and edit ThenChange",
                files = {"a.txt": testing.file(content = new_del_and_then, old_content = old_del)},
            ),
        ],
    )
    asserts.eq(len(res_del_and_then.findings), 1)
    asserts.contains(res_del_and_then.findings[0].message, "/c.txt")

    # Deleting a line from one unlabeled block so its body matches another
    # unlabeled block with a different target must still flag the right block,
    # even when the sibling block is simultaneously edited or deleted.
    old_dup_body = (
        "# LINT.IfChange\nline1\nline2\n# LINT.ThenChange(b.txt)\n" +
        "# LINT.IfChange\nline1\n# LINT.ThenChange(c.txt)\n"
    )
    new_dup_body = (
        "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n" +
        "# LINT.IfChange\nline1\nline3\n# LINT.ThenChange(c.txt)\n"
    )
    res_dup_body = testing.run(
        ifttt,
        files = {"a.txt": new_dup_body, "c.txt": "updated\n"},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Delete line making body equal edited sibling block",
                files = {
                    "a.txt": testing.file(content = new_dup_body, old_content = old_dup_body),
                    "c.txt": "updated\n",
                },
            ),
        ],
    )
    asserts.eq(len(res_dup_body.findings), 1)
    asserts.eq(res_dup_body.findings[0].line, 3)
    asserts.contains(res_dup_body.findings[0].message, "/b.txt")

    # Replacing a binary file with a text file containing a new IFTTT block
    # must treat the block as newly added rather than firing on it.
    res_bin_to_text = testing.run(
        ifttt,
        files = {"data.txt": old_del},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Replace binary with text",
                files = {"data.txt": testing.file(content = old_del, old_content = "\x00\x01\x02")},
            ),
        ],
    )
    asserts.eq(res_bin_to_text.findings, ())

    # Editing only the ThenChange line does not count as changing the block.
    edited_then = old_del.replace("b.txt", "c.txt")
    res_then = testing.run(
        ifttt,
        files = {"a.txt": edited_then},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Update ThenChange target",
                files = {"a.txt": testing.file(content = edited_then, old_content = old_del)},
            ),
        ],
    )
    asserts.eq(res_then.findings, ())

def test_stacked_commits_opt_out_and_uncommitted():
    old = "# LINT.IfChange\nx = 1\n# LINT.ThenChange(b.txt)\n"
    v1 = "# LINT.IfChange\nx = 2\n# LINT.ThenChange(b.txt)\n"
    v2 = "# LINT.IfChange\nx = 3\n# LINT.ThenChange(b.txt)\n"
    v3 = "# LINT.IfChange\nx = 4\n# LINT.ThenChange(b.txt)\n"

    res = testing.run(
        ifttt,
        files = {"a.txt": v3},
        uncommitted_files = {
            "a.txt": testing.file(content = v3, old_content = v2),
        },
        commits = [
            # HEAD: violates IFTTT, and a.txt is also dirty in working tree ->
            # patchset-level finding rather than stale inline line numbers.
            testing.commit(
                hash = "cccc3333cccc3333",
                message = "HEAD commit (mentions NO_IFTTT= in prose)",
                files = {"a.txt": testing.file(content = v2, old_content = v1)},
            ),
            # Middle commit: opted out with NO_IFTTT= footer (including optional
            # space after '='), while syntax errors are still reported.
            testing.commit(
                hash = "bbbb2222bbbb2222",
                message = "Opted out\n\nNO_IFTTT= docs only",
                files = {"a.txt": testing.file(content = v1, old_content = old)},
            ),
            # Bottom commit: violates IFTTT -> patchset-level finding.
            testing.commit(
                hash = "aaaa1111aaaa1111",
                message = "Bottom commit",
                files = {"a.txt": testing.file(content = v1, old_content = old)},
            ),
        ],
    )
    asserts.eq(len(res.findings), 3)

    # Uncommitted finding is inline on a.txt.
    asserts.eq(res.findings[0].filepath, "a.txt")
    asserts.eq(res.findings[0].line, 3)

    # HEAD (dirty on disk) and bottom commit are patchset-level findings.
    asserts.eq(res.findings[1].filepath, "")
    asserts.contains(res.findings[1].message, "Commit cccc3333cccc (HEAD commit (mentions NO_IFTTT= in prose)) — a.txt:3:")
    asserts.eq(res.findings[2].filepath, "")
    asserts.contains(res.findings[2].message, "Commit aaaa1111aaaa (Bottom commit) — a.txt:3:")

    # NO_IFTTT= footer suppresses missing targets but still catches syntax errors.
    res_syntax = testing.run(
        ifttt,
        files = {"bad.txt": "# LINT.IfChange\n"},
        commits = [
            testing.commit(
                hash = "eeee5555eeee5555",
                message = "Bad syntax\n\nNO_IFTTT=skip targets only",
                files = {"bad.txt": testing.file(content = "# LINT.IfChange\n", action = "A")},
            ),
        ],
    )
    asserts.eq(len(res_syntax.findings), 1)
    asserts.eq(res_syntax.findings[0].message, "error: unclosed LINT.IfChange block")

    # File deleted later in the stack (absent from all_files) falls back to a
    # patchset-level finding even for HEAD.
    res_del = testing.run(
        ifttt,
        files = {},
        commits = [
            testing.commit(
                hash = "dddd4444dddd4444",
                message = "Missing from workspace",
                files = {"gone.txt": testing.file(content = v1, old_content = old)},
            ),
        ],
    )
    asserts.eq(len(res_del.findings), 1)
    asserts.eq(res_del.findings[0].filepath, "")
    asserts.contains(res_del.findings[0].message, "Commit dddd4444dddd (Missing from workspace) — gone.txt:3:")

def test_syntax_and_typo_errors_without_code_or_prose_false_positives():
    cases = [
        (
            "# LINT.ThenChange(b.txt)\n",
            [(1, "error: found LINT.ThenChange with missing LINT.IfChange")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(a.txt, b.txt | c.txt)\n",
            [(2, "error: mixing , and | operators in a single LINT.ThenChange file list is not allowed")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange()\n",
            [(2, "error: lint must have either IfChange label or ThenChange target")],
        ),
        (
            "# LINT.IfChange(dup)\n# LINT.ThenChange()\n# LINT.IfChange(dup)\n# LINT.ThenChange()\n",
            [(3, "label \"dup\" is already declared in this file")],
        ),
        (
            "# LINT_IfChange\n# LINT_ThenChange(b.txt)\n",
            [
                (1, "\"LINT_IfChange\" should be \"LINT.IfChange\", or the provided file path and/or label name contains invalid characters."),
                (2, "\"LINT_ThenChange(\" should be \"LINT.ThenChange(\", or the provided file path and/or label name contains invalid characters."),
            ],
        ),
        (
            "# LINT.IfChange(bad label!)\n",
            [(1, "error: malformed LINT.IfChange; expected LINT.IfChange or LINT.IfChange(label), where label matches [-_a-zA-Z.][-_a-zA-Z0-9.]*")],
        ),
        (
            "# LINT.IfChange\n# LINT.IfChange\n# LINT.ThenChange(b.txt)\n# LINT.ThenChange(b.txt)\n",
            [(2, "error: nested LINT.IfChange blocks are not allowed")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(a.txt:)\n",
            [(2, "error: \"a.txt:\" is not in the format ^([a-zA-Z0-9\\-_/\\.]*)(?::([-_a-zA-Z.][-_a-zA-Z0-9.]*))?$")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(bad$path.txt)\n",
            [(2, "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)")],
        ),
        (
            "# LINT\\.IfChange\n",
            [(1, "\"LINT\\.IfChange\" should be \"LINT.IfChange\", or the provided file path and/or label name contains invalid characters.")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(\nnot_a_comment = 1\n# LINT.IfChange\n# LINT.ThenChange(b.txt)\n",
            [(2, "error: unclosed LINT.ThenChange(")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(\n# LINT.IfChange\n# LINT.ThenChange(b.txt)\n",
            [(2, "error: unclosed LINT.ThenChange(")],
        ),
        (
            "/* LINT.IfChange */\n/* LINT.ThenChange( */\n",
            [(2, "error: unclosed LINT.ThenChange(")],
        ),
        (
            "/* LINT.IfChange */\n/* LINT.ThenChange(\n  a.txt\n*/\n",
            [(2, "error: unclosed LINT.ThenChange(")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(a.txt, , b.txt)\n",
            [(2, "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(,,,)\n",
            [(2, "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(\n#   a.txt\n#   b.txt\n# )\n",
            [(5, "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(a.txt) trailing_garbage\n",
            [(2, "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)")],
        ),
        (
            "# LINT.IfChange\n# LINT.ThenChange(\n",
            [(2, "error: unclosed LINT.ThenChange(")],
        ),
        (
            "<!-- LINT.IfChange -->\n<!-- LINT.ThenChange(\n  *a.txt\n) -->\n",
            [(4, "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)")],
        ),
    ]

    for snippet, want in cases:
        res = testing.run(
            ifttt,
            files = {"bad.txt": snippet},
            commits = [
                testing.commit(
                    hash = "1111222233334444",
                    message = "Syntax error case",
                    files = {"bad.txt": testing.file(content = snippet, action = "A")},
                ),
            ],
        )
        asserts.eq([(f.line, f.message) for f in res.findings], want)

    prose_and_code = (
        "def lint_ifchange():\n" +
        "    return lintThenChange(1)\n" +
        "s = \"LINT_IfChange and LINT.IfChange in a string\"\n" +
        "re = r\"LINT\\.IfChange\"\n" +
        "# Mentioning LINT.IfChange or LINT_IfChange in prose is fine.\n"
    )
    res_prose = testing.run(
        ifttt,
        files = {"prose.py": prose_and_code},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Prose and code mentions",
                files = {"prose.py": testing.file(content = prose_and_code, action = "A")},
            ),
        ],
    )
    asserts.eq(res_prose.findings, ())

def test_markdown_fences_and_headings():
    old_md = (
        "# LINT.IfChange heading\n" +
        "* LINT.IfChange bullet\n" +
        "```python\n" +
        "# LINT.IfChange(dup)\n" +
        "x = 1\n" +
        "# LINT.ThenChange(foo.py)\n" +
        "# LINT.IfChange(dup)\n" +
        "```\n" +
        "~~~\n" +
        "// LINT.IfChange\n" +
        "~~~\n" +
        "<!-- LINT.IfChange -->\n" +
        "live doc v1\n" +
        "<!-- LINT.ThenChange(code.py) -->\n" +
        "<!--\n" +
        "// LINT.IfChange(c_in_html)\n" +
        "-->\n" +
        "doc section v1\n" +
        "<!--\n" +
        "// LINT.ThenChange(other.py)\n" +
        "-->\n"
    )
    new_md = old_md.replace("live doc v1", "live doc v2").replace("doc section v1", "doc section v2")

    res = testing.run(
        ifttt,
        files = {"doc.md": new_md, "code.py": "x\n", "other.py": "y\n"},
        commits = [
            testing.commit(
                hash = "1111222233334444",
                message = "Update markdown doc",
                files = {"doc.md": testing.file(content = new_md, old_content = old_md)},
            ),
        ],
    )
    asserts.eq(
        [(f.line, f.message) for f in res.findings],
        [
            (
                14,
                "Changes in the preceding block may need to be reflected in /code.py. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
            (
                20,
                "Changes in the preceding block may need to be reflected in /other.py. " +
                "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message",
            ),
        ],
    )

def test_no_ifttt_structural_opt_out():
    old = "# LINT.IfChange\nval = 1\n# LINT.ThenChange(b.txt)\n"
    new = "# LINT.IfChange\nval = 2\n# LINT.ThenChange(b.txt)\n"

    # Must NOT opt out: subject line, wrapped prose starting at col 1, or empty NO_IFTTT=.
    non_opt_out_msgs = [
        "NO_IFTTT=subject line is not a footer",
        "Update val\n\nExplain behavior (respecting per-commit\nNO_IFTTT= opt-outs) in prose.",
        "Update val\n\nNO_IFTTT=\nBug: 123",
    ]
    for idx, msg in enumerate(non_opt_out_msgs):
        res = testing.run(
            ifttt,
            files = {"a.txt": new, "b.txt": "x\n"},
            commits = [
                testing.commit(
                    hash = "aaa%d" % idx,
                    message = msg,
                    files = {"a.txt": testing.file(content = new, old_content = old)},
                ),
            ],
        )
        asserts.eq(len(res.findings), 1)

    # MUST opt out when continuing a trailer block.
    res_trailer = testing.run(
        ifttt,
        files = {"a.txt": new, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "bbbb1111",
                message = "Update val\n\nBug: 123\nNO_IFTTT=unrelated refactor\nChange-Id: I123",
                files = {"a.txt": testing.file(content = new, old_content = old)},
            ),
        ],
    )
    asserts.eq(res_trailer.findings, ())

def test_alignment_reindent_relabel_hunk_slide_siblings_and_syntax_fix():
    # 1. Re-indenting an existing block (including IfChange line) still fires.
    old_indent = "# LINT.IfChange\nx = 1\n# LINT.ThenChange(b.txt)\n"
    new_indent = "    # LINT.IfChange\n    x = 1\n    # LINT.ThenChange(b.txt)\n"
    res_indent = testing.run(
        ifttt,
        files = {"a.txt": new_indent, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "1111",
                message = "Reindent",
                files = {"a.txt": testing.file(content = new_indent, old_content = old_indent)},
            ),
        ],
    )
    asserts.eq([f.line for f in res_indent.findings], [3])

    # 2. Relabeling an existing block while editing its body still fires.
    old_relabel = "# LINT.IfChange\nx = 1\n# LINT.ThenChange(b.txt)\n"
    new_relabel = "# LINT.IfChange(lbl)\nx = 2\n# LINT.ThenChange(b.txt)\n"
    res_relabel = testing.run(
        ifttt,
        files = {"a.txt": new_relabel, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "2222",
                message = "Relabel and edit",
                files = {"a.txt": testing.file(content = new_relabel, old_content = old_relabel)},
            ),
        ],
    )
    asserts.eq([f.line for f in res_relabel.findings], [3])

    # 3. Adding a new block immediately above an existing unlabeled block
    # (which causes git diff -U0 hunk sliding) does not false-positive on the
    # new block, and still catches edits to the existing block.
    old_slide = "# LINT.IfChange\nexisting = 1\n# LINT.ThenChange(b.txt)\n"
    new_slide_clean = (
        "# LINT.IfChange\nbrand_new = 1\n# LINT.ThenChange(c.txt)\n" +
        "# LINT.IfChange\nexisting = 1\n# LINT.ThenChange(b.txt)\n"
    )
    res_slide_clean = testing.run(
        ifttt,
        files = {"a.txt": new_slide_clean, "b.txt": "x\n", "c.txt": "y\n"},
        commits = [
            testing.commit(
                hash = "3333",
                message = "Insert adjacent block",
                files = {
                    "a.txt": testing.file(
                        content = new_slide_clean,
                        old_content = old_slide,
                        # Explicit hunk-slid lines matching git diff -U0.
                        affected_lines = [(2, "brand_new = 1"), (3, "# LINT.ThenChange(c.txt)"), (4, "# LINT.IfChange")],
                    ),
                },
            ),
        ],
    )
    asserts.eq(res_slide_clean.findings, ())

    new_slide_edited = new_slide_clean.replace("existing = 1", "existing = 2")
    res_slide_edited = testing.run(
        ifttt,
        files = {"a.txt": new_slide_edited, "b.txt": "x\n", "c.txt": "y\n"},
        commits = [
            testing.commit(
                hash = "3334",
                message = "Insert adjacent block and edit existing",
                files = {
                    "a.txt": testing.file(
                        content = new_slide_edited,
                        old_content = old_slide,
                        affected_lines = [
                            (2, "brand_new = 1"),
                            (3, "# LINT.ThenChange(c.txt)"),
                            (4, "# LINT.IfChange"),
                            (5, "existing = 2"),
                        ],
                    ),
                },
            ),
        ],
    )
    asserts.eq([f.line for f in res_slide_edited.findings], [6])

    # 4. Duplicate unlabeled sibling blocks: deleting a line from Block 1 must
    # blame Block 1 (not steal Block 2's old body or blame Block 2).
    old_sib = (
        "# LINT.IfChange\nline1\nline2\n# LINT.ThenChange(b.txt)\n" +
        "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n"
    )
    new_sib_untouched = (
        "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n" +
        "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n"
    )
    res_sib_untouched = testing.run(
        ifttt,
        files = {"a.txt": new_sib_untouched, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "4444",
                message = "Delete line2 in block 1",
                files = {"a.txt": testing.file(content = new_sib_untouched, old_content = old_sib)},
            ),
        ],
    )
    asserts.eq([f.line for f in res_sib_untouched.findings], [3])

    new_sib_both = (
        "# LINT.IfChange\nline1\n# LINT.ThenChange(b.txt)\n" +
        "# LINT.IfChange\nline1\nline3\n# LINT.ThenChange(b.txt)\n"
    )
    res_sib_both = testing.run(
        ifttt,
        files = {"a.txt": new_sib_both, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "4445",
                message = "Delete line2 in block 1 and add line3 in block 2",
                files = {"a.txt": testing.file(content = new_sib_both, old_content = old_sib)},
            ),
        ],
    )
    asserts.eq([f.line for f in res_sib_both.findings], [3, 7])

    # 5. Fixing a previously broken LINT.ThenChange without editing the body
    # must not falsely fire.
    old_broken = (
        "# LINT.IfChange(lbl)\nx = 1\n# LINT.ThenChange(\n"
    )
    new_fixed = (
        "# LINT.IfChange(lbl)\nx = 1\n# LINT.ThenChange(b.txt)\n"
    )
    res_fixed = testing.run(
        ifttt,
        files = {"a.txt": new_fixed, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "5555",
                message = "Fix broken ThenChange",
                files = {"a.txt": testing.file(content = new_fixed, old_content = old_broken)},
            ),
        ],
    )
    asserts.eq(res_fixed.findings, ())

def test_merge_commit_skipped():
    old = "# LINT.IfChange\nval = 1\n# LINT.ThenChange(b.txt)\n"
    new = "# LINT.IfChange\nval = 2\n# LINT.ThenChange(b.txt)\n"

    res = testing.run(
        ifttt,
        files = {"a.txt": new, "b.txt": "x\n"},
        commits = [
            testing.commit(
                hash = "mmmm1111",
                message = "Merge main",
                is_merge = True,
                files = {"a.txt": testing.file(content = new, old_content = old)},
            ),
            testing.commit(
                hash = "cccc2222",
                message = "Real commit",
                files = {"a.txt": testing.file(content = new, old_content = old)},
            ),
        ],
    )
    asserts.eq(len(res.findings), 1)
    asserts.contains(res.findings[0].message, "Commit cccc2222 (Real commit)")
