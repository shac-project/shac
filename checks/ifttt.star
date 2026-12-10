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

"""Enforces LINT.IfChange / LINT.ThenChange directives per commit."""

_CLOSE_FOR_UNKNOWN_REGION_MSG = "error: found LINT.ThenChange with missing LINT.IfChange"
_UNCLOSED_REGION_MSG = "error: unclosed LINT.IfChange block"
_NESTED_REGION_MSG = "error: nested LINT.IfChange blocks are not allowed"
_MIXED_OPERATORS_MSG = "error: mixing , and | operators in a single LINT.ThenChange file list is not allowed"
_NO_LABEL_AND_NO_TARGET_MSG = "error: lint must have either IfChange label or ThenChange target"
_MALFORMED_REGION_CLOSE_MSG = "error: malformed LINT.ThenChange; expected LINT.ThenChange(path[:label], ...)"
_REGION_START_TYPO_FIX = "LINT.IfChange"
_REGION_CLOSE_TYPO_FIX = "LINT.ThenChange("

_LABEL_RE = r"[-_a-zA-Z.][-_a-zA-Z0-9.]*"
_PATH_CHARS = r"a-zA-Z0-9\-_/\."
_LINE_COMMENT_RE = r"^\s*(//|#|<!--|/\*|\*)\s*"
_MD_LINE_COMMENT_RE = r"^\s*(//|<!--)\s*"
_MD_FENCE_RE = r"^ {0,3}(`{3,}|~{3,})"
_REGION_START_SUFFIX = r"LINT\.IfChange(?:\((" + _LABEL_RE + r")\))?\s*(?:-->|\*/)?\s*$"
_REGION_CLOSE_START_SUFFIX = r"LINT\.ThenChange\("
_REGION_CLOSE_SUFFIX = r"LINT\.ThenChange\(\s*((?:[" + _PATH_CHARS + r":]*(?:\s*[|,]\s*)?)*)\s*\)\s*(?:-->|\*/)?\s*$"
_REGION_START_TYPO_RE = r"(?i)lint.{0,3}ifchange"
_REGION_CLOSE_TYPO_RE = r"(?i)lint.{0,3}thenchange\w*\s*[(/]"
_TARGET_PARSING_RE = r"^([" + _PATH_CHARS + r"]*)(?::(" + _LABEL_RE + r"))?$"
_NO_IFTTT_LINE_RE = r"^NO_IFTTT=[ \t]*\S"
_TRAILER_LINE_RE = r"^[A-Za-z][A-Za-z0-9_-]*(:[ \t]|=)"

def _make_syntax(comment_re):
    return struct(
        comment_re = comment_re,
        start_re = comment_re + _REGION_START_SUFFIX,
        close_start_re = comment_re + _REGION_CLOSE_START_SUFFIX,
        close_re = comment_re + _REGION_CLOSE_SUFFIX,
    )

_DEFAULT_SYNTAX = _make_syntax(_LINE_COMMENT_RE)
_MD_SYNTAX = _make_syntax(_MD_LINE_COMMENT_RE)

_MALFORMED_REGION_START_MSG = (
    "error: malformed LINT.IfChange; expected LINT.IfChange or " +
    "LINT.IfChange(label), where label matches " + _LABEL_RE
)

_OP_AND = "and"
_OP_OR = "or"

def _clean_posix_path(path):
    parts = []
    for part in path.split("/"):
        if not part or part == ".":
            continue
        if part == "..":
            if parts and parts[-1] != "..":
                parts.pop()
            else:
                parts.append("..")
        else:
            parts.append(part)
    return "/".join(parts)

def _resolve_path(source_file, target_path):
    """Resolves a target path relative to source_file, or from repo root if leading '/'."""
    if not target_path:
        return source_file
    if target_path.startswith("/"):
        return _clean_posix_path(target_path.lstrip("/"))
    slash_idx = source_file.rfind("/")
    if slash_idx == -1:
        return _clean_posix_path(target_path)
    return _clean_posix_path(source_file[:slash_idx] + "/" + target_path)

def _starts_comment(ctx, syntax, line, match):
    """Returns True if match appears immediately after a leading comment prefix."""
    m = ctx.re.match(syntax.comment_re, line)
    if not m:
        return False
    return line[m.offset + len(m.groups[0]):].startswith(match)

def _typo_fix_message(what_they_wrote, correction):
    return (
        "\"%s\" should be \"%s\", or the provided file path and/or label name contains invalid characters." %
        (what_they_wrote, correction)
    )

def _parse_targets(ctx, target_string):
    """Parses a ThenChange target list into (targets, op, err).

    Returns (None, None, None) for an empty target list (valid when the opening
    LINT.IfChange has a label), or (None, None, err) on syntax errors.
    """
    stripped = target_string.strip()
    if not stripped:
        return None, None, None

    has_pipe = "|" in stripped
    has_comma = "," in stripped
    if has_pipe and has_comma:
        return None, None, _MIXED_OPERATORS_MSG

    if has_pipe:
        op = _OP_OR
        sep = "|"
    else:
        op = _OP_AND
        sep = ","

    # Allow a single trailing separator (and whitespace around it).
    if stripped.endswith(sep):
        stripped = stripped[:-len(sep)].strip()
    target_strings = stripped.split(sep)

    targets = []
    for raw in target_strings:
        trimmed = raw.strip()
        if not trimmed:
            return None, None, _MALFORMED_REGION_CLOSE_MSG
        m = ctx.re.match(_TARGET_PARSING_RE, trimmed)
        if not m:
            return None, None, "error: \"%s\" is not in the format %s" % (raw, _TARGET_PARSING_RE)
        targets.append(struct(path = m.groups[1], label = m.groups[2]))
    return targets, op, None

def _scan_end_block(ctx, syntax, scanner, text):
    """Scans single- or multi-line LINT.ThenChange(...) blocks.

    Returns (closed_text, unclosed_err), where at most one is non-None.
    Preserves text after ')' so syntax.close_re validates trailing tokens.
    """
    scanner["is_start_line"] = False
    if not scanner["collected"]:
        m = ctx.re.match(syntax.close_start_re, text)
        if not m:
            return None, None
        scanner["is_start_line"] = True
        if ")" in text:
            return text, None
        prefix = m.groups[1]
        if prefix == "<!--":
            block_close = "-->"
        elif prefix in ("/*", "*"):
            block_close = "*/"
        else:
            block_close = ""
        if block_close and block_close in text:
            return None, "error: unclosed LINT.ThenChange("
        scanner["collected"] = text.strip()
        scanner["block_close"] = block_close
        return None, None

    if ctx.re.match(syntax.start_re, text):
        scanner["collected"] = ""
        scanner["block_close"] = ""
        return None, "error: unclosed LINT.ThenChange("

    block_close = scanner["block_close"]
    if block_close:
        body = text.strip()
        if block_close == "*/" and body.startswith("*") and not body.startswith("*/"):
            body = body[1:].strip()
        close_paren = body.find(")")
        comment_end = body.find(block_close)
        if close_paren == -1:
            if comment_end != -1:
                scanner["collected"] = ""
                scanner["block_close"] = ""
                return None, "error: unclosed LINT.ThenChange("
            if body:
                scanner["collected"] += " " + body
            return None, None
        if comment_end != -1 and comment_end < close_paren:
            scanner["collected"] = ""
            scanner["block_close"] = ""
            return None, "error: unclosed LINT.ThenChange("
        result = scanner["collected"] + " " + body
        scanner["collected"] = ""
        scanner["block_close"] = ""
        return result, None

    m = ctx.re.match(syntax.comment_re, text)
    if not m:
        # Left the comment block without finding a closing ')'.
        scanner["collected"] = ""
        return None, "error: unclosed LINT.ThenChange("
    body = text[m.offset + len(m.groups[0]):].strip()
    if ")" not in body:
        scanner["collected"] += " " + body
        return None, None
    result = scanner["collected"] + " " + body
    scanner["collected"] = ""
    return result, None

def _parse_regions(ctx, filepath, content):
    """Parses IFTTT regions and syntax/typo findings from file content."""
    lines = content.splitlines()
    is_md = filepath.endswith(".md")
    syntax = _MD_SYNTAX if is_md else _DEFAULT_SYNTAX
    results = []
    findings = []
    declared_labels = set()
    unclosed = None
    nested = 0
    fence_char = ""
    fence_len = 0
    end_scanner = {
        "collected": "",
        "block_close": "",
        "is_start_line": False,
        "start_line": 0,
        "start_line_len": 0,
    }

    for idx, text in enumerate(lines):
        line_num = idx + 1

        if is_md:
            fm = ctx.re.match(_MD_FENCE_RE, text)
            if not fence_char:
                if fm:
                    marker = fm.groups[1]
                    rest = text[fm.offset + len(fm.groups[0]):]
                    if marker[0] != "`" or "`" not in rest:
                        fence_char = marker[0]
                        fence_len = len(marker)
                        continue
            else:
                if fm:
                    marker = fm.groups[1]
                    rest = text[fm.offset + len(fm.groups[0]):]
                    if marker[0] == fence_char and len(marker) >= fence_len and not rest.strip():
                        fence_char = ""
                        fence_len = 0
                continue

        # Fast path: skip regex matching on lines that cannot contain a
        # directive or continue a multi-line ThenChange block.
        if not end_scanner["collected"] and "lint" not in text.lower():
            continue

        closed_text, unclosed_then_err = _scan_end_block(ctx, syntax, end_scanner, text)
        if end_scanner["is_start_line"]:
            end_scanner["start_line"] = line_num
            end_scanner["start_line_len"] = len(text)
            if unclosed != None and nested == 0:
                unclosed["then_start"] = line_num

        if unclosed_then_err:
            findings.append(struct(
                message = unclosed_then_err,
                filepath = filepath,
                line = end_scanner["start_line"],
                col = 1,
                end_col = end_scanner["start_line_len"] + 1,
            ))
            if nested > 0:
                nested -= 1
            else:
                unclosed = None
            if end_scanner["is_start_line"]:
                continue

        if closed_text != None:
            m = ctx.re.match(syntax.close_re, closed_text)
            if m:
                if unclosed == None:
                    findings.append(struct(
                        message = _CLOSE_FOR_UNKNOWN_REGION_MSG,
                        filepath = filepath,
                        line = line_num,
                        col = 1,
                        end_col = len(text) + 1,
                    ))
                elif nested > 0:
                    nested -= 1
                else:
                    targets, op, err = _parse_targets(ctx, m.groups[2])
                    if err:
                        findings.append(struct(
                            message = err,
                            filepath = filepath,
                            line = line_num,
                            col = 1,
                            end_col = len(text) + 1,
                        ))
                    elif not targets and not unclosed["label"]:
                        findings.append(struct(
                            message = _NO_LABEL_AND_NO_TARGET_MSG,
                            filepath = filepath,
                            line = line_num,
                            col = 1,
                            end_col = len(text) + 1,
                        ))
                    else:
                        unclosed["targets"] = targets or []
                        unclosed["op"] = op
                        unclosed["ends_at"] = line_num
                        unclosed["ending_line_len"] = len(text)
                        unclosed["body"] = "\n".join(lines[unclosed["declared_at"]:unclosed["then_start"] - 1])
                        results.append(unclosed)
                    unclosed = None
            else:
                findings.append(struct(
                    message = _MALFORMED_REGION_CLOSE_MSG,
                    filepath = filepath,
                    line = line_num,
                    col = 1,
                    end_col = len(text) + 1,
                ))
                if nested > 0:
                    nested -= 1
                else:
                    unclosed = None
            continue

        if end_scanner["collected"]:
            # Still inside a multi-line LINT.ThenChange(...); do not check
            # target paths against start/close typo regexes.
            continue

        m = ctx.re.match(_REGION_CLOSE_TYPO_RE, text)
        if m and _starts_comment(ctx, syntax, text, m.groups[0]):
            findings.append(struct(
                message = _typo_fix_message(m.groups[0], _REGION_CLOSE_TYPO_FIX),
                filepath = filepath,
                line = line_num,
                col = 1,
                end_col = len(text) + 1,
            ))

        m = ctx.re.match(syntax.start_re, text)
        if m:
            if unclosed != None:
                findings.append(struct(
                    message = _NESTED_REGION_MSG,
                    filepath = filepath,
                    line = line_num,
                    col = 1,
                    end_col = len(text) + 1,
                ))
                nested += 1
            else:
                label = m.groups[2]
                unclosed = {
                    "file": filepath,
                    "label": label,
                    "targets": [],
                    "op": None,
                    "has_changes": False,
                    "pre_existing": False,
                    "declared_at": line_num,
                    "then_start": 0,
                    "ends_at": 0,
                    "body": "",
                    "decl_line_len": len(text),
                    "ending_line_len": 0,
                }
                if label:
                    if label in declared_labels:
                        findings.append(struct(
                            message = "label \"%s\" is already declared in this file" % label,
                            filepath = filepath,
                            line = line_num,
                            col = 1,
                            end_col = len(text) + 1,
                        ))
                    else:
                        declared_labels.add(label)
        else:
            m = ctx.re.match(_REGION_START_TYPO_RE, text)
            if m and _starts_comment(ctx, syntax, text, m.groups[0]):
                if m.groups[0] == _REGION_START_TYPO_FIX:
                    msg = _MALFORMED_REGION_START_MSG
                else:
                    msg = _typo_fix_message(m.groups[0], _REGION_START_TYPO_FIX)
                findings.append(struct(
                    message = msg,
                    filepath = filepath,
                    line = line_num,
                    col = 1,
                    end_col = len(text) + 1,
                ))

    if end_scanner["collected"]:
        findings.append(struct(
            message = "error: unclosed LINT.ThenChange(",
            filepath = filepath,
            line = end_scanner["start_line"],
            col = 1,
            end_col = end_scanner["start_line_len"] + 1,
        ))
        unclosed = None

    if unclosed != None:
        findings.append(struct(
            message = _UNCLOSED_REGION_MSG,
            filepath = filepath,
            line = unclosed["declared_at"],
            col = 1,
            end_col = unclosed["decl_line_len"] + 1,
        ))

    return results, findings

def _targets_key(region):
    return tuple([(t.path, t.label) for t in region["targets"]])

def _stripped_lines(body):
    return [line.strip() for line in body.splitlines() if line.strip()]

def _region_pair_score(old_r, new_r, old_meta, new_meta):
    """Scores how strongly old_r and new_r represent the same block (0 = unrelated)."""
    same_targets = bool(old_meta.targets) and old_meta.targets == new_meta.targets
    same_body = old_r["body"] == new_r["body"]
    same_stripped = bool(old_meta.stripped) and old_meta.stripped == new_meta.stripped
    shared_lines = 0
    if not same_body and not same_stripped and old_meta.line_set and new_meta.line_set:
        for line in new_meta.line_set:
            if line in old_meta.line_set:
                shared_lines += 1

    if not (same_targets or (same_body and bool(old_meta.stripped)) or same_stripped or shared_lines > 0):
        return 0

    score = 1000
    if same_body:
        score += 200
    elif same_stripped:
        score += 120
    elif shared_lines > 0:
        score += min(shared_lines * 10, 100)
    if same_targets:
        score += 100

    dist = old_r["declared_at"] - new_r["declared_at"]
    if dist < 0:
        dist = -dist
    return score - min(dist, 50)

def _align_regions_in_order(rem_old, rem_new):
    """Returns a monotone list of (old_r, new_r) pairs maximizing total match score."""
    m = len(rem_old)
    n = len(rem_new)
    if m == 0 or n == 0:
        return []

    old_metas = [
        struct(targets = _targets_key(r), stripped = _stripped_lines(r["body"]), line_set = set(_stripped_lines(r["body"])))
        for r in rem_old
    ]
    new_metas = [
        struct(targets = _targets_key(r), stripped = _stripped_lines(r["body"]), line_set = set(_stripped_lines(r["body"])))
        for r in rem_new
    ]

    if m * n > 10000:
        # Fallback for pathological files with hundreds of blocks: greedy in-order pairing.
        pairs = []
        oi = 0
        for nj in range(n):
            best_i = -1
            best_s = 0
            for i in range(oi, m):
                s = _region_pair_score(rem_old[i], rem_new[nj], old_metas[i], new_metas[nj])
                if s > best_s:
                    best_s = s
                    best_i = i
            if best_i != -1:
                pairs.append((rem_old[best_i], rem_new[nj]))
                oi = best_i + 1
        return pairs

    # Standard monotone sequence alignment DP.
    dp = [[0] * (n + 1) for _ in range(m + 1)]
    choice = [[0] * (n + 1) for _ in range(m + 1)]
    for i in range(1, m + 1):
        for j in range(1, n + 1):
            best = dp[i - 1][j]
            act = 1
            if dp[i][j - 1] > best:
                best = dp[i][j - 1]
                act = 2
            s = _region_pair_score(rem_old[i - 1], rem_new[j - 1], old_metas[i - 1], new_metas[j - 1])
            if s > 0 and dp[i - 1][j - 1] + s > best:
                best = dp[i - 1][j - 1] + s
                act = 3
            dp[i][j] = best
            choice[i][j] = act

    pairs = []
    i = m
    j = n
    for _ in range(m + n):
        if i == 0 or j == 0:
            break
        act = choice[i][j]
        if act == 3:
            pairs.append((rem_old[i - 1], rem_new[j - 1]))
            i -= 1
            j -= 1
        elif act == 1:
            i -= 1
        else:
            j -= 1
    return list(reversed(pairs))

def _mark_changed_regions(ctx, path, meta, regions):
    """Populates `pre_existing` and `has_changes` on each parsed region.

    Uses meta.affected_lines(changed_only = True) as a fast path when no
    directive markers moved and every block has added/modified body lines;
    otherwise aligns all blocks against meta.old_content() to handle pure
    deletions, re-indentation, relabeling, hunk sliding, and syntax fixes.
    """
    if not regions or meta.action == "A":
        return

    changed_lines = set([num for num, _ in meta.affected_lines(changed_only = True)])
    fast_ok = True
    for r in regions:
        marker_changed = (
            r["declared_at"] in changed_lines or
            any([n in changed_lines for n in range(r["then_start"], r["ends_at"] + 1)])
        )
        body_added = any([n in changed_lines for n in range(r["declared_at"] + 1, r["then_start"])])
        if marker_changed or not body_added:
            fast_ok = False
            break
    if fast_ok:
        for r in regions:
            r["pre_existing"] = True
            r["has_changes"] = True
        return

    old_raw = meta.old_content()
    if old_raw == None or 0 in old_raw:
        return

    old_regions, _ = _parse_regions(ctx, path, str(old_raw))
    if not old_regions:
        return

    old_by_label = {}
    for idx, old_r in enumerate(old_regions):
        if old_r["label"] and old_r["label"] not in old_by_label:
            old_by_label[old_r["label"]] = idx

    matched_old = set()
    rem_new = []
    for r in regions:
        if r["label"] and r["label"] in old_by_label:
            oi = old_by_label[r["label"]]
            matched_old.add(oi)
            r["pre_existing"] = True
            r["has_changes"] = old_regions[oi]["body"] != r["body"]
        else:
            rem_new.append(r)

    rem_old = [old_r for idx, old_r in enumerate(old_regions) if idx not in matched_old]
    for old_r, new_r in _align_regions_in_order(rem_old, rem_new):
        new_r["pre_existing"] = True
        new_r["has_changes"] = old_r["body"] != new_r["body"]

def _has_no_ifttt_opt_out(ctx, message):
    """Returns True if message contains NO_IFTTT=<reason> as a paragraph or trailer."""
    lines = message.splitlines()
    if len(lines) <= 1:
        return False
    prev_blank = False
    in_trailer_block = False
    for line in lines[1:]:
        if not line.strip():
            prev_blank = True
            in_trailer_block = False
            continue
        if prev_blank or in_trailer_block:
            if ctx.re.match(_NO_IFTTT_LINE_RE, line):
                return True
            if in_trailer_block and line[0] in (" ", "\t"):
                in_trailer_block = True
            else:
                in_trailer_block = bool(ctx.re.match(_TRAILER_LINE_RE, line))
        else:
            in_trailer_block = False
        prev_blank = False
    return False

def _targets_missing_changes(region, changed_paths, opaque_paths, changed_labels):
    """Returns formatted `/path[:label]` strings for unsatisfied targets in region.

    opaque_paths contains binary and deleted files whose internal labels cannot
    be parsed; changing or deleting them satisfies labeled targets in that file.
    """
    targets = region["targets"]
    if not targets:
        return []

    missing = []
    for target in targets:
        target_path = _resolve_path(region["file"], target.path)
        if not target.label:
            changed = target_path in changed_paths
        else:
            changed = (
                target_path in opaque_paths or
                (target_path, target.label) in changed_labels
            )
        if not changed:
            formatted = "/" + target_path
            if target.label:
                formatted += ":" + target.label
            missing.append(formatted)

    if region["op"] == _OP_OR:
        if len(missing) < len(targets):
            return []
        return missing
    return missing

def _emit_commit_finding(ctx, commit, finding, can_emit_inline):
    """Emits finding inline when safe on HEAD/working tree, else at check level."""
    if can_emit_inline:
        ctx.emit.finding(
            level = "error",
            message = finding.message,
            filepath = finding.filepath,
            line = finding.line,
            col = finding.col,
            end_col = finding.end_col,
        )
        return

    if commit.hash:
        subject = commit.message.splitlines()[0] if commit.message else ""
        prefix = "Commit %s (%s) — %s:%d: " % (commit.hash[:12], subject, finding.filepath, finding.line)
    else:
        prefix = "Uncommitted changes — %s:%d: " % (finding.filepath, finding.line)
    ctx.emit.finding(
        level = "error",
        message = prefix + finding.message,
    )

def ifttt(ctx):
    """Enforces LINT.IfChange / LINT.ThenChange blocks on every unsubmitted commit."""
    commits = ctx.scm.commits(include_uncommitted = True)
    if not commits:
        return

    all_files = None
    uncommitted_paths = set()
    head_hash = ""
    for c in commits:
        if c.hash == "":
            uncommitted_paths = set(c.changed_files(include_deleted = True))
        elif not head_hash:
            head_hash = c.hash

    for commit in commits:
        if commit.is_merge:
            continue
        changed_files = commit.changed_files(include_deleted = True)
        if not changed_files:
            continue

        opted_out = _has_no_ifttt_opt_out(ctx, commit.message)
        changed_paths = set(changed_files)
        opaque_paths = set()
        regions = []
        findings = []

        for path, meta in changed_files.items():
            if meta.action == "D":
                opaque_paths.add(path)
                continue
            raw_bytes = commit.read_file(path)
            if 0 in raw_bytes:
                opaque_paths.add(path)
                continue
            raw = str(raw_bytes)
            file_regions, file_findings = _parse_regions(ctx, path, raw)
            _mark_changed_regions(ctx, path, meta, file_regions)
            regions.extend(file_regions)
            findings.extend(file_findings)

        if not opted_out:
            changed_labels = set()
            for region in regions:
                if region["label"] and (region["has_changes"] or not region["pre_existing"]):
                    changed_labels.add((region["file"], region["label"]))

            for region in regions:
                if not region["has_changes"]:
                    continue
                missing = _targets_missing_changes(region, changed_paths, opaque_paths, changed_labels)
                if not missing:
                    continue
                if region["op"] == _OP_OR:
                    target_clause = "at least one of these targets: " + ", ".join(missing)
                elif len(missing) == 1:
                    target_clause = missing[0]
                else:
                    target_clause = "these targets: " + ", ".join(missing)
                findings.append(struct(
                    message = (
                        "Changes in the preceding block may need to be reflected in %s. " +
                        "If this does not apply, add 'NO_IFTTT=some reason...' to your commit message"
                    ) % target_clause,
                    filepath = region["file"],
                    line = region["ends_at"],
                    col = 1,
                    end_col = region["ending_line_len"] + 1,
                ))

        if findings and all_files == None:
            all_files = set(ctx.scm.all_files())

        for finding in findings:
            can_inline = (
                finding.filepath in all_files and
                (
                    commit.hash == "" or
                    (commit.hash == head_hash and finding.filepath not in uncommitted_paths)
                )
            )
            _emit_commit_finding(ctx, commit, finding, can_inline)
