# Copyright 2023 The Shac Authors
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

# This file contains pseudo-code that represents shac's runtime standard
# library solely for documentation purpose.

"""Shac runtime standard library

Shac uses the starlark language. Starlark is a python derivative.
https://bazel.build/rules/language is a great resource if the language is new to
you, just ignore the bazel references. The starlark language formal
specification is documented at
https://github.com/google/starlark-go/blob/HEAD/doc/spec.md.

While all [starlark-go's built-in constants and functions are
available](https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#built-in-constants-and-functions),
a few are explicitly documented here to highlight them.

These [experimental
options](https://pkg.go.dev/go.starlark.net/syntax#FileOptions) are enabled:

- Set: "set" built-in is enabled.
- While: while statements are allowed. This allows potentially unbounded
  runtime.
- Recursion: recursive function calls are allowed.
"""

# Note: The shac runtime standard library is implemented in native Go.

## Methods inside the shac object.

def _shac_check(impl, name = None, formatter = False):
    """Constructs a shac check object.

    Example:
      ```python
      def cb(ctx):
          fail("implement me")

      fail_often = shac.check(cb, name="fail_often")

      shac.register_check(fail_often)
      ```

    Args:
      impl: Starlark function that is called back to implement the check. The
        callback must accept one ctx(...) argument and return None.
      name: (optional) Name of the check. Defaults to the callback function name.
      formatter: (optional) Whether the check is a formatter. If set to True, the
        formatter will be run and have its results written to disk by `shac fmt`.
    """
    pass

def _shac_edit(replacement, *, line = None, col = None, end_line = None, end_col = None):
    """Constructs an immutable edit object for use with `ctx.emit.finding(edits = ...)`.

    An edit describes a single text replacement at a specific span within the
    finding's file. If all span fields are omitted (or None), the edit replaces
    the entire file.

    `line`, `col`, `end_line`, and `end_col` are keyword-only and follow the
    same 1-based span rules as `ctx.emit.finding()`, except explicit `0` is
    rejected (omit the argument or pass `None` instead).

    Example:
      ```python
      def cb(ctx):
          ctx.emit.finding(
              level = "error",
              message = "Pass by value and std::move",
              filepath = "foo.cc",
              line = 12,
              edits = [
                  shac.edit("#include <utility>\\n", line = 1, col = 1, end_col = 1),
                  shac.edit("std::move(s)", line = 12, col = 18, end_col = 19),
              ],
          )
      ```

    Args:
      replacement: Replacement text string.
      line: (optional) Line where the edit should start. 1 based.
      col: (optional) Column where the edit should start, as a 1-based byte
        offset. Requires `line`.
      end_line: (optional) Line where the edit should end, inclusive. 1 based.
        Requires `line` and must be >= `line`. Defaults to `line` when `line`
        is set.
      end_col: (optional) Column where the edit should end, as a 1-based
        exclusive byte offset. Requires `col`, and must be >= `col` when
        `end_line == line`.

    Returns:
      A `shac.edit` object with read-only `line`, `col`, `end_line`, `end_col`,
      and `replacement` fields (unset span fields are `None`).
    """
    pass

def _shac_register_check(check):
    """Registers a shac check.

    It must be called at least once for the starlark file to be a valid check
    file. Each callback will be run in parallel. Each check must have a different
    name.

    In `*_test.star` files it may only be called from within a function passed
    to `testing.run()`, since checks registered anywhere else would never run.

    Example:
      ```python
      def cb(ctx):
          fail("implement me")

      fail_often = shac.check(cb, name="fail_often")

      shac.register_check(fail_often)
      ```

      register_check also accepts a bare function for convenience when registering
      simple checks. The callback function name will be used as the check name.

      ```python
      def fail_often(ctx):
          fail("implement me")

      shac.register_check(cb, fail_often)
      ```

    Args:
      check: `shac.check()` object or Starlark function that is called back to
        implement the check.
    """
    pass

# shac is the global available at runtime when loading your starlark code.
shac = struct(
    check = _shac_check,
    # The git hash of shac.git where shac was built.
    commit_hash = "<hash>",
    edit = _shac_edit,
    register_check = _shac_register_check,
    # The semver version number of shac.
    version = (0, 0, 1),
)

## Methods on the shac.check object.

def _check_with_args(**kwargs):
    """Create a copy of the check with keyword arguments overridden.

    Example:

      ```python
      def cb(ctx, level = "warning"):
          ctx.emit.finding(
              level = level,
              message = "Found an issue",
          )

      warning_check = shac.check(cb)
      error_check = warning_check.with_args(level = "error")
      ```

    Args:
      **kwargs: Overridden keyword arguments.
    """
    pass

def _check_with_name(name):
    """Create a copy of the check with name overridden.

    Useful for changing the name of checks provided by shared Starlark
    libraries.

    Example:

      Shared library code:

      ```python
      def _check_with_bad_name(ctx):
        pass

      check_with_bad_name = shac.check(_check_with_bad_name)
      ```

      Downstream code:

      ```
      load("@library", "check_with_bad_name")

      shac.register_check(check_with_bad_name.with_name("better_name"))
      ```

    Args:
      name: The new name of the check.
    """
    pass

# check is the object returned by shac.check().
check = struct(
    with_args = _check_with_args,
    with_name = _check_with_name,
)

# edit is the object returned by shac.edit().
edit = struct(
    # 1-based start column as a byte offset, or None if unset.
    col = 1,
    # 1-based exclusive end column as a byte offset, or None if unset.
    end_col = 1,
    # 1-based inclusive end line (defaults to line when line is set), or None
    # for a whole-file edit.
    end_line = 1,
    # 1-based start line, or None for a whole-file edit.
    line = 1,
    # Replacement text for the edit span.
    replacement = "",
)

## Methods inside ctx object.

def _ctx_emit_finding(level, message, filepath = None, line = None, col = None, end_line = None, end_col = None, replacements = None, properties = None, edits = None):
    """Emits a finding from the current check.

    Example:
      A check level finding:

      ```python
      def cb(ctx):
          ctx.emit.finding(
              level="warning",
              message="Do not change anything",
          )

      shac.register_check(cb)
      ```

      A finding associated with a specific file:

      ```python
      def cb(ctx):
          for path, _ in ctx.scm.affected_files().items():
              ctx.emit.finding(
                  level="notice",
                  message="great code",
                  filepath=path,
              )

      shac.register_check(cb)
      ```

      A finding associated with a specific line within a file:

      ```python
      def cb(ctx):
          for path, meta in ctx.scm.affected_files().items():
              for num, line in meta.affected_lines():
                  ctx.emit.finding(
                      level="error",
                      message="This line is superfluous",
                      filepath=path,
                      line=num,
                      # Suggesting an empty string as a replacement results in the line
                      # being deleted when applying the replacement.
                      replacements=[""],
                  )

      shac.register_check(cb)
      ```

      A finding associated with a line and column within a file:

      ```python
      def cb(ctx):
          for path, meta in ctx.scm.affected_files().items():
              for num, line in meta.affected_lines():
                  idx = str.find("bad_word")
                  if idx < 0:
                      continue
                  ctx.emit.finding(
                      level="error",
                      message="Do not use bad_word",
                      filepath=path,
                      line=num,
                      col=idx+1,
                      end_col=idx+1+len("bad_word"),
                      replacements=["best_word", "good_word"],
                  )

      shac.register_check(cb)
      ```

      A finding with a multi-location fix made of several non-overlapping edits:

      ```python
      def cb(ctx):
          ctx.emit.finding(
              level="error",
              message="Missing import for foo",
              filepath="main.py",
              line=10,
              edits=[
                  shac.edit("import foo\\n", line=1, col=1, end_col=1),
                  shac.edit("foo.bar()", line=10, col=5, end_col=10),
              ],
          )

      shac.register_check(cb)
      ```

    Args:
      level: One of "notice", "warning" or "error".
      message: Message of the finding. May be omitted for checks marked with
        formatter=True, as long as filepath is specified and either replacements
        has a length of 1 or edits is non-empty.
      filepath: (optional) Path to the source file to annotate.
      line: (optional) Line where the finding should start. 1 based.
      col: (optional) Column where the finding should start, as a 1-based byte
        offset.
      end_line: (optional) Line where the finding should end if it represents a
        span, inclusive. 1 based.
      end_col: (optional) Column where the finding should end if it represents a
        span, as a 1-based exclusive byte offset.
      replacements: (optional) A sequence of str, representing possible
        replacement suggestions. The sequence can be a list or a tuple. The
        replacements apply to the entire file if no span is specified for the
        finding. Replacements that apply to entire lines should include trailing
        newlines, unless the line should be removed. Mutually exclusive with
        edits.
      properties: (optional) A dictionary with str keys, additional key-value
        metadata that may be interpreted by downstream tooling.
      edits: (optional) A list or tuple of `shac.edit()` objects representing a
        single atomic fix composed of one or more non-overlapping edits within
        `filepath`, independent of the finding's own span. Requires `filepath`.
        Overlapping edits (including a whole-file edit combined with any other
        edit, and two zero-length insertions at the same position) are rejected;
        adjacent disjoint spans are allowed. Mutually exclusive with
        replacements.
    """
    pass

def _ctx_emit_commit_message_finding(level, message, commit, line = None, col = None, end_line = None, end_col = None, properties = None):
    """Emits a finding related to a commit message.

    Example:
      ```python
      def cb(ctx):
          for commit in ctx.scm.commits():
              if "WIP" in commit.message:
                  ctx.emit.commit_message_finding(
                      level="warning",
                      message="Avoid 'WIP' in commit messages",
                      commit=commit,
                  )

      shac.register_check(cb)
      ```

    Args:
      level: One of "notice", "warning" or "error".
      message: Message of the finding.
      commit: The commit object (from `ctx.scm.commits()`) this finding applies to.
        Cannot be the synthetic uncommitted-changes commit returned by
        `ctx.scm.commits(include_uncommitted = True)`.
      line: (optional) Line where the finding should start. 1 based.
      col: (optional) Column where the finding should start, as a 1-based byte
        offset.
      end_line: (optional) Line where the finding should end if it represents a
        span, inclusive. 1 based.
      end_col: (optional) Column where the finding should end if it represents a
        span, as a 1-based exclusive byte offset.
      properties: (optional) A dictionary with str keys, additional key-value
        metadata that may be interpreted by downstream tooling.
    """
    pass

def _ctx_emit_artifact(filepath, content = None):
    """Emits an artifact from the current check.

    Example:
      ```python
      def cb(ctx):
          ctx.emit.artifact("result.txt", "fake data")

      shac.register_check(cb)
      ```

    Args:
      filepath: File name of the artifact. The path must be relative and in POSIX
        format, using / separator.
      content: (optional) Content. If content is omitted, the content of the file
        at filepath will be saved as an artifact.
    """
    pass

def _ctx_io_read_file(filepath, size = None):
    """Returns the content of a file.

    Example:
      ```python
      def cb(ctx):
          # Read at most 4Kib of "path/to/file.txt".
          content = str(ctx.io_read_file("path/to/file.txt", size=4096))
          # Usually run a regexp via ctx.re.match(), or other simple text
          # processing.
          print(content)

      shac.register_check(cb)
      ```

    Args:
      filepath: Path of the file to read. The file must be within the workspace.
        The path must be relative and in POSIX format, using / separator.
      size: (optional) Limits the maximum number of bytes to return. The file is
        silently truncated to this value. The whole file is buffered in memory.
        Defaults to 128Mib on 32 bits runtime, 4Gib on 64 bits runtime.

    Returns:
      Content of the file as bytes.
    """
    pass

def _ctx_io_stat(filepath):
    """Returns information about the file or directory at filepath.

    Symlinks are followed.

    Example:
      ```python
      def cb(ctx):
          info = ctx.io.stat(ctx.scm.root + "/out/tool")
          if not info or not info.is_file:
              fail("tool has not been built")

      shac.register_check(cb)
      ```

    Args:
      filepath: Path of the file or directory. Relative paths are resolved
        against the directory containing the shac.star file and must be in POSIX
        format, using / separator. Absolute paths are also accepted.

    Returns:
      None if nothing exists at filepath, including when a parent component of
      filepath is not a directory, filepath is a dangling symlink, or filepath
      is part of a symlink loop. Otherwise a struct with the following fields:

      - is_dir: True if filepath is a directory.
      - is_file: True if filepath is a regular file.

      Other errors, such as permission denied, fail the check.
    """
    pass

def _ctx_io_tempdir():
    """Returns a new temporary directory."""
    pass

def _ctx_io_tempfile(content, name):
    """Returns a new temporary file.

    Args:
      content: String or bytes to populate the file with.
      name: (optional) The basename to give the file. May contain path
        separators, in which case the file will be nested accordingly. Will be
        chosen randomly if not specified.

    Returns:
      Absolute path to the created file.
    """
    pass

def _ctx_os_exec(
        cmd,
        cwd = None,
        env = None,
        stdin = None,
        allow_network = False,
        ok_retcodes = None,
        raise_on_failure = True,
        env_prefixes = None):
    """Runs a command as a subprocess.

    Subprocesses are sandboxed on Linux and macOS: network access and writes to
    the checkout are denied by default. Use `allow_network = True` to grant the
    subprocess network access.

    Example:
      ```python
      def cb(ctx):
          res = ctx.os.exec(["echo", "hello world"], cwd=".").wait()
          print(res.stdout)  # "hello world"

      shac.register_check(cb)
      ```

      Use `raise_on_failure = False` to prevent a non-zero retcode from
      automatically failing the check:

      ```python
      def cb(ctx):
          res = ctx.os.exec(
              ["cat", "does-not-exist.txt"],
              raise_on_failure = False,
          ).wait()
          print(res.retcode)  # 1
          print(res.stderr)   # cat: does-not-exist.txt: No such file or directory

      shac.register_check(cb)
      ```

      Use `env` to pass environment variables, and `env_prefixes` to prepend
      entries to path-list variables such as `PATH`:

      ```python
      def cb(ctx):
          ctx.os.exec(
              ["foo"],
              env = {"FOO_CONFIG": "foo.config"},
              env_prefixes = {"PATH": [ctx.scm.root + "/prebuilt/bin"]},
          ).wait()

      shac.register_check(cb)
      ```

    Args:
      cmd: Subprocess command line.
      cwd: (optional) Relative path to cwd for the subprocess. Defaults to the
        directory containing shac.star.
      env: (optional) Dictionary of environment variables to set for the
        subprocess. `PATH` cannot be overridden via `env`; use `env_prefixes`
        instead.
      stdin: (optional) str or bytes to pass to the subprocess as standard input.
      allow_network: (optional) Allow network access. Defaults to false.
      ok_retcodes: (optional) List of exit codes that should be considered
        successes. Any other exit code will immediately fail the check. The
        effective default is [0].
      raise_on_failure: (optional) Whether the running check should automatically
        fail if the subcommand returns a non-zero exit code. Defaults to true.
        Cannot be false if ok_retcodes is also set.
      env_prefixes: (optional) Dictionary mapping environment variable names to
        sequences of strings to prepend to the variable, separated by the
        platform path list separator (`:` on Unix, `;` on Windows). Relative
        entries in `PATH` are resolved against the directory containing
        shac.star.

    Returns:
      A subprocess object with a wait() method. wait() returns a
      struct(retcode=..., stdout="...", stderr="...")
    """
    pass

def _ctx_re_allmatches(pattern, string):
    """Returns all the matches of the regexp pattern onto content.

    Example:
      ```python
      def cb(ctx):
          content = str(ctx.io_read_file("path/to/file.txt"))
          for match in ctx.re.allmatches("TODO\\(([^)]+)\\).*", content):
              print(match)

      shac.register_check(cb)
      ```

    Args:
      pattern: Regexp to run. The syntax as described at
        https://golang.org/s/re2syntax.
      string: String to run the regexp on.

    Returns:
      list(struct(offset=bytes_offset, groups=list(matches)))
    """
    pass

def _ctx_re_match(pattern, string):
    """Returns the first match of the regexp pattern onto content.

    Example:
      ```python
      def cb(ctx):
          content = str(ctx.io_read_file("path/to/file.txt"))
          # Only print the first match, if any.
          match = ctx.re.match("TODO\\(([^)]+)\\).*", "content/true")
          print(match)

      shac.register_check(cb)
      ```

    Args:
      pattern: Regexp to run. The syntax as described at
        https://golang.org/s/re2syntax.
      string: String to run the regexp on.

    Returns:
      struct(offset=bytes_offset, groups=list(matches))
    """
    pass

def _ctx_scm_affected_files(glob = None, include_deleted = False, include_symlinks = False):
    """Returns affected files as determined by the SCM.

    If shac detected that the tree is managed by a source control management
    system, e.g. git, it will detect the upstream branch (or use the revision
    passed to `--diff-base`) and return only the files currently modified.

    If the current directory is not controlled by a SCM, the result is equivalent
    to ctx.scm.all_files().

    If shac is run with the --all option, all files are returned, the same as
    ctx.scm.all_files(), and affected_lines() returns every line of every
    file. Use affected_lines(changed_only = True) to get only the lines that
    were changed relative to upstream.

    Example:
      ```python
      def new_todos(ctx):
          # Prints only the TODO that were added compared to upstream.
          for path, meta in ctx.scm.affected_files().items():
              for num, line in meta.affected_lines():
                  m = ctx.re.match("TODO\\(([^)]+)\\).*", line)
                  print(path + "(" + str(num) + "): " + m.groups[0])

      shac.register_check(new_todos)
      ```

    Args:
      glob: (optional) A string or sequence of strings containing patterns to
        filter files. Patterns follow gitignore syntax. If specified, only
        files matching at least one pattern are returned.
        Patterns without slashes (e.g. `BUILD.bazel`) match recursively at any
        level. Patterns containing slashes (e.g. `/BUILD.bazel` or
        `testing/foo.py`) are relative to the repository root and do not match
        recursively. `**/` can be used to force patterns containing slashes to
        match recursively (e.g. `**/testing/foo.py` matches `testing/foo.py` as
        well as `bar/testing/foo.py`).
      include_deleted: (optional) Whether to include deleted files. By default
        deleted files are excluded.
      include_symlinks: (optional) Whether to include symlinks to files. By
        default symlinks are excluded. Symlinks to directories are always
        excluded.

    Returns:
      A map of {path: struct()} where the struct has a string field `action`,
      a function `affected_lines(changed_only = False)`, and a function
      `old_content(size = None)`.

      The `action` field's value is a single letter corresponding to the
      `--diff-filter` representation of the action per
      https://git-scm.com/docs/git-diff#Documentation/git-diff.txt---diff-filterACDMRTUXB82308203
      Untracked files have action "A". In a git checkout, files that weren't
      modified relative to upstream have an empty action, e.g. unmodified
      files returned with --all or passed explicitly on the command line.

      `affected_lines()` returns a tuple of (line_number, line) tuples for the
      lines that checks should consider. That's every line of the file if shac
      is run with --all or the file wasn't modified relative to upstream (e.g.
      it was passed explicitly on the command line), and otherwise the lines
      added or modified relative to upstream.

      If `changed_only` is True, `affected_lines()` only returns lines added
      or modified relative to upstream, even with --all, so unmodified files
      have no lines. Deleted lines are never included. Renamed and copied
      files are compared against the file they were renamed or copied from,
      so only the lines that changed are included. `changed_only` has no
      effect outside of a git checkout or with --stdin, where every line is
      considered changed.

      `old_content(size = None)` returns the file's contents at the comparison
      base as `bytes` (following renamed/copied files to their source path), or
      `None` if the file did not exist at the comparison base (e.g. newly added
      or untracked files, git-ignored files passed on the command line, `--stdin`,
      or outside of a git checkout). `size` enforces the same truncation limits
      as `ctx.io.read_file()` and accepts `None`.
    """
    pass

def _ctx_scm_commits(include_uncommitted = False):
    """Returns the list of commits since the upstream (auto-detected, or set with `--diff-base`).

    Most checks should use `ctx.scm.affected_files()` to inspect the current
    workspace state. Only per-commit invariant checks (such as commit message
    linters or checks that enforce invariants on every commit in a stack)
    should inspect individual commits with `commit.changed_files()`.

    Example:
      ```python
      def check_commit_messages(ctx):
          for commit in ctx.scm.commits():
              if "WIP" in commit.message:
                  ctx.emit.commit_message_finding(
                      level = "warning",
                      message = "Avoid putting WIP in commit messages.",
                      commit = commit,
                      line = 1,
                  )

      shac.register_check(check_commit_messages)
      ```

    Args:
      include_uncommitted: (optional) If True and running in a git repository
        with uncommitted changes (`HEAD..working_tree`, including untracked
        files unless `--no-untracked` is passed), prepends a synthetic commit
        with `hash = ""` and `message = ""` representing the uncommitted
        changes. No synthetic commit is prepended when the working tree is
        clean or outside of a git repository. The synthetic commit cannot be
        passed to `ctx.emit.commit_message_finding()`.

    Returns:
      A tuple of structs, in reverse chronological order (newest first), each
      with:
      - `hash`: Commit hash string (empty string for the synthetic uncommitted
        changes commit).
      - `message`: Commit message string (empty string for the synthetic
        uncommitted changes commit).
      - `is_merge`: True if this is a merge commit (more than one parent),
        False otherwise (including for the synthetic uncommitted changes
        commit).
      - `changed_files(glob = None, include_deleted = False, include_symlinks = False)`:
        Returns a frozen dict of `{path: file_meta}` scoped strictly to that
        commit relative to its parent (or `HEAD..working_tree` for the
        synthetic uncommitted commit). Merge commits use combined diff
        semantics so unchanged files from merged upstream branches are not
        blamed; `affected_lines()` and `old_content()` on those files compare
        against the first parent. Results respect `shac.textproto` `ignore`
        patterns and nested `shac.star` subdirectories, and are independent of
        `--all` and explicit CLI file arguments.
      - `read_file(filepath, size = None)`: Returns the file contents at that
        commit as `bytes` (or from disk for the synthetic uncommitted commit).
        `filepath` must be a clean, relative POSIX path within the repository
        (unlike `ctx.io.read_file()`, absolute paths are not accepted). `size`
        enforces the same truncation limits as `ctx.io.read_file()` and accepts
        `None`.

      Note: if running shac in a subdirectory, this still returns all commits in
      the repository range, while each commit's `changed_files()` and
      `read_file()` are scoped to the subdirectory.
    """
    pass

def _ctx_scm_all_files(glob = None, include_deleted = False, include_symlinks = False):
    """Returns all files found in the current workspace.

    Unlike ctx.scm.affected_files(), this includes files that weren't modified
    relative to upstream.

    Example:
      ```python
      def all_todos(ctx):
          for path, meta in ctx.scm.all_files().items():
              for num, line in meta.affected_lines():
                  m = ctx.re.match("TODO\\(([^)]+)\\).*", line)
                  print(path + "(" + str(num) + "): " + m.groups[0])

      shac.register_check(all_todos)
      ```

    Args:
      glob: (optional) A string or sequence of strings containing patterns to
        filter files. Patterns follow gitignore syntax. If specified, only
        files matching at least one pattern are returned.
        Patterns without slashes (e.g. `BUILD.bazel`) match recursively at any
        level. Patterns containing slashes (e.g. `/BUILD.bazel` or
        `testing/foo.py`) are relative to the repository root and do not match
        recursively. `**/` can be used to force patterns containing slashes to
        match recursively (e.g. `**/testing/foo.py` matches `testing/foo.py` as
        well as `bar/testing/foo.py`).
      include_deleted: (optional) Whether to include deleted files. By default
        deleted files are excluded.
      include_symlinks: (optional) Whether to include symlinks to files. By
        default symlinks are excluded. Symlinks to directories are always
        excluded.

    Returns:
      A map of {path: struct()} where the struct has a string field `action`,
      a function `affected_lines(changed_only = False)`, and a function
      `old_content(size = None)`.

      The `action` field's value is a single letter corresponding to the
      `--diff-filter` representation of the action per
      https://git-scm.com/docs/git-diff#Documentation/git-diff.txt---diff-filterACDMRTUXB82308203
      Untracked files have action "A". In a git checkout, files that weren't
      modified relative to upstream have an empty action, e.g. unmodified
      files returned with --all or passed explicitly on the command line.

      See ctx.scm.affected_files() for details about `affected_lines()` and
      `old_content()`.
    """
    pass

def _ctx_vars_get(name):
    """Returns the value of a runtime-configurable variable.

    The value may be specified at runtime by using the `--var name=value` flag
    when running shac. In order to be set at runtime, a variable must be
    registered in shac.textproto.

    If not set via the command line, the value will be the default declared in
    shac.textproto.

    Raises an error if the requested variable is not registered in the project's
    shac.textproto config file.

    Example:
      ```python
      def cb(ctx):
          build_dir = ctx.vars.get("build_directory")
          ctx.os.exec([build_dir + "/compiled_tool"]).wait()

      shac.register_check(cb)
      ```

    Args:
      name: The name of the variable.

    Returns:
      A string corresponding to the current value of the variable.
    """
    pass

# ctx is the object passed to shac.register_check(...) callback.
ctx = struct(
    # ctx.emit is the object that exposes the API to emit results for checks.
    emit = struct(
        finding = _ctx_emit_finding,
        commit_message_finding = _ctx_emit_commit_message_finding,
        artifact = _ctx_emit_artifact,
    ),
    # ctx.io is the object that exposes the API to interact with the file system.
    io = struct(
        read_file = _ctx_io_read_file,
        stat = _ctx_io_stat,
        tempdir = _ctx_io_tempdir,
        tempfile = _ctx_io_tempfile,
    ),
    # ctx.os is the object that exposes the API to interact with the operating
    # system.
    os = struct(
        exec = _ctx_os_exec,
    ),
    # ctx.platform exposes data about the underlying platform.
    platform = struct(
        # ctx.platform.os contains the OS as described by GOOS. Frequent values are
        # "windows", "linux" and "darwin". The full exact list can be retrieved with
        # the command "go tool dist list | cut -f 1 -d / | uniq"
        os = "",
        # ctx.platform.arch contains the CPU architecture as described by GOARCH.
        # Frequent values are "amd64" and "arm64". The full exact list can be
        # retrieved with the command "go tool dist list | cut -f 2 -d / | sort |
        # uniq"
        arch = "",
    ),
    # ctx.re is the object that exposes the API to run regular expressions on
    # starlark strings.
    re = struct(
        allmatches = _ctx_re_allmatches,
        match = _ctx_re_match,
    ),
    # ctx.scm is the object exposes the API to query the source control
    # management (e.g. git).
    scm = struct(
        # ctx.scm.root is the absolute path to the project root.
        root = "",
        affected_files = _ctx_scm_affected_files,
        all_files = _ctx_scm_all_files,
        commits = _ctx_scm_commits,
    ),
    # ctx.vars provides access to runtime-configurable variables.
    vars = struct(
        get = _ctx_vars_get,
    ),
)

def dir(x):
    """Starlark builtin that returns all the attributes of an object.

    Primarily used to explore and debug a starlark file.

    See the official documentation at
    https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#dir.

    Args:
      x: Object that has its properties enumerated.

    Example:
      ```python
      def print_attributes(name, obj):
          for attrname in dir(obj):
            attrval = getattr(obj, attrname)
            attrtype = type(attrval)
            fullname = name + "." + attrname
            if attrtype in ("builtin_function_or_method", "function"):
                print(fullname + "()")
            elif attrtype == "struct":
                print_attributes(fullname, attrval)
            else:
                print(fullname + "=" + repr(attrval))

      def cb(ctx):
          print_attributes("ctx", ctx)
          print_attributes("str", "")
          print_attributes("dict", {})
          print_attributes("set", set())
          print_attributes("struct", struct(foo = "bar", p = print_attributes))

      shac.register_check(cb)
      ```

    Returns:
      List of x object properties as strings. You can use getattr() to retrieve
      each attributes in a loop.
    """
    pass

def fail(*args, sep = " "):
    """Starlark builtin that fails immediately the execution.

    This function will abort execution. When called in the first phase, outside a
    check callback, it will prevent execution of checks.

    When called within a check, it stops the check execution and annotates it with
    an abnormal failure. It also prevents checks that were not yet started from
    running.

    See the official documentation at
    https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#fail.

    Example:
      The code after the fail() call will not be executed:

      ```python
      fail("implement me")
      ```

      The check will be annotated with the abnormal failure:

      ```python
      def cb1(ctx):
          fail("implement me")

      def cb2(ctx):
          # This check may or may not run, depending on concurrency.
          pass

      shac.register_check(cb1)
      shac.register_check(cb2)
      ```

    Args:
      *args: Arguments to print out.
      sep: (optional) Separator between the items in args. Defaults to " ".
    """
    pass

## Methods inside the json object.

def _json_decode(x):
    """Decodes a JSON encoded string into the Starlark value that the string
    denotes.

    Supported types include null, bool, int, float, str, dict and list.

    See the full documentation at https://bazel.build/rules/lib/json#decode.

    Example:
      ```python
      data = json.decode('{"foo":"bar}')
      print(data["foo"])

      def cb(ctx):
          # Load a configuration from a json file in the tree, containing a
          # dict with a "version" key.
          decoded = ctx.io.read_file("config.json")
          print(decoded["version"])

      shac.register_check(cb)
      ```

    Args:
      x: String or bytes of JSON encoded data to convert back to starlark.
    """
    pass

def _json_encode(x):
    """Encodes the starlark value into a JSON encoded string.

    Supported types include null, bool, int, float, str, dict, list and struct.

    See the full documentation at https://bazel.build/rules/lib/json#encode.

    Example:
      ```python
      config = struct(
          foo = "bar",
      )
      print(json.encode(config))
      ```

    Args:
      x: Starlark value to encode to a JSON encoded string.
    """
    pass

def _json_indent(s, *, prefix = "", indent = "\t"):
    """Returns the indented form of a valid JSON-encoded string.

    See the full documentation at https://bazel.build/rules/lib/json#indent.

    Example:
      ```python
      config = struct(
          foo = "bar",
      )
      d = json.encode(config)
      print(json.indent(d))
      ```

    Args:
      s: String or bytes of JSON encoded data to reformat.
      prefix: (optional) Prefix for each new line. Defaults to "".
      indent: (optional) Indent for nested fields. Defaults to "\t".
    """
    pass

# json is a global module that exposes json functions.
#
# The documentation here is listed as a struct instead of a module. The two are
# functionally equivalent.
#
# The implementation matches the official bazel's documentation at
# https://bazel.build/rules/lib/json except that encode_indent is not
# implemented.
json = struct(
    decode = _json_decode,
    encode = _json_encode,
    indent = _json_indent,
)

# It is illegal to have a function named load(). Use a hack that the document
# processor detects to rename the function from load_() to load().
def load_(module, *symbols, **kwsymbols):
    """Starlark builtin that loads an additional shac starlark package and make
    symbols (var, struct, functions) from this file accessible.

    See the official documentation at
    https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#name-binding-and-variables
    and at
    https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#load-statements.

    After a starlark module is loaded, its values are frozen as described at
    https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#freezing-a-value.

    Example:

      There are 5 forms for the module to load:

      1. Loads a file in the same directory as the calling code. In this case,
      ".." is allowed as long as it stays within the root directory of the current
      project:

      ```python
      load("../common/go.star", "gosec")

      register_check(gosec)
      ```

      2. Loads a file relative to the root directory:

      ```python
      load("//common/go.star", "gosec")

      register_check(gosec)
      ```

      3. Loading an external package via a package alias and default api.star.
      This uses the aliases defined in shac.textproto and loads api.star in this
      dependency:

      ```python
      # Implicitly loads api.star
      load("@static-checks", "go")

      register_check(go.gosec)
      ```

      4. Loading an external package via a package alias and a specific file. This
      uses the aliases defined in shac.textproto and loads the specified file in
      this dependency:

      ```python
      load("@static-checks//go.star", "go")

      register_check(go.gosec)
      ```

      5. and 6. Loading a specific file in external package, using a fully
      qualified URI instead of an alias. The delimitation is still "//" between
      the resource and the path within the package:

      ```python
      # Implicitly loads api.star
      load("@go.fuchsia.dev/shac-project/static-checks", "gosec")
      # or
      load("@go.fuchsia.dev/shac-project/static-checks//go.star", "gosec")

      register_check(gosec)
      ```

    Args:
      module: Path to a module to load. Three forms are accepted. The default is
        a relative path relative to the current module path. Second, it can be
        relative to the root of the project by using the "//" prefix. Third it can
        be an external package by using the "@" prefix. External references can
        either be fully qualified or an alias. Either way, it has to be specified
        in shac.textproto. An optional part, delimited by "//" can be appended,
        which specifies a file within the package. If omitted, the file api.star
        is loaded. When loading an external dependency and a path is specified,
        the path cannot contain ".." or "internal". Unlike bazel, the ":<target>"
        form is not allowed.
      *symbols: Symbols to load from the module.
      **kwsymbols: Symbols to load from the module that will be accessible under a
        new name.
    """
    pass

def print(*args, sep = " "):
    """Starlark builtin that prints a debug log.

    This function should only be used while debugging the starlark code.

    Example:
      ```python
      print("shac", "is", "great")
      ```

    See the official documentation at
    https://github.com/google/starlark-go/blob/HEAD/doc/spec.md#print.

    Args:
      *args: Arguments to print out.
      sep: (optional) Separator between the items in args. Defaults to " ".
    """
    pass

def struct_(**kwargs):
    """Creates and return a structure instance.

    Create an "object" that has immutable properties. It is similar to a
    dictionary is usage. It is intentionally not as powerful as a python class
    instance.

    Example:
      ```python
      def _do():
          print("it works")

      obj = struct(
          value = "a value",
          do = _do,
      )

      print(obj.value)
      obj.do()
      ```

    Args:
      **kwargs: structure's fields. The argument name becomes the property name,
        and the argument value becomes the property value.
    """
    pass

## Methods inside the asserts object.

def _assert_contains(container, item, msg = ""):
    """Asserts that container contains item.

    Example:
      ```python
      def test_contains():
          asserts.contains("hello world", "world")
          asserts.contains(["alice", "bob"], "bob")
          asserts.contains({"alice": 1, "bob": 2}, "alice")
      ```

    Args:
      container: An iterable, mapping, or string.
      item: The element, key, or substring expected to be in container.
      msg: (optional) Message to prefix the failure details with.
    """
    pass

def _assert_eq(actual, expected, msg = ""):
    """Asserts that actual and expected are equal.

    When comparing multi-line strings or nested structs/sequences, a unified
    diff is included in the failure message.

    Example:
      ```python
      def test_split():
          asserts.eq("alice,bob".split(","), ["alice", "bob"])
      ```

    Args:
      actual: The value produced by the code under test.
      expected: The expected value.
      msg: (optional) Message to prefix the failure details with.
    """
    pass

def _assert_fails(fn, msg = ""):
    """Asserts that calling fn() raises an error or calls fail().

    Example:
      ```python
      def _validate_name(name):
          if not name:
              fail("name must not be empty")

      def test_validate_name_empty():
          asserts.fails(lambda: _validate_name(""), "must not be empty")
      ```

    Args:
      fn: A 0-argument callable expected to fail.
      msg: (optional) Substring or regular expression that the failure message
        must match.
    """
    pass

def _assert_false(cond, msg = ""):
    """Asserts that cond is falsy.

    Example:
      ```python
      def test_startswith():
          asserts.false("bob".startswith("a"), "bob should not start with 'a'")
      ```

    Args:
      cond: Value to check for falsiness.
      msg: (optional) Custom failure message.
    """
    pass

def _assert_ne(actual, expected, msg = ""):
    """Asserts that actual and expected are not equal.

    Example:
      ```python
      def test_upper():
          asserts.ne("alice".upper(), "alice")
      ```

    Args:
      actual: The value produced by the code under test.
      expected: A value that actual must not equal.
      msg: (optional) Message to prefix the failure details with.
    """
    pass

def _assert_true(cond, msg = ""):
    """Asserts that cond is truthy.

    Example:
      ```python
      def test_startswith():
          asserts.true("alice".startswith("a"), "alice should start with 'a'")
      ```

    Args:
      cond: Value to check for truthiness.
      msg: (optional) Custom failure message.
    """
    pass

# asserts is a global module exposing test assertion helpers. It is only
# available in `*_test.star` files run by `shac test`.
asserts = struct(
    contains = _assert_contains,
    eq = _assert_eq,
    fails = _assert_fails,
    false = _assert_false,
    ne = _assert_ne,
    true = _assert_true,
)

## Methods inside the testing object.

def _testing_commit(hash = "0000000000000000000000000000000000000000", message = "", files = None, is_merge = False):
    """Constructs a commit spec for testing.run(commits = [...]).

    Example:
      ```python
      load("//checks/commit_msg.star", "commit_msg")

      def test_commit_msg_missing_bug():
          res = testing.run(
              commit_msg,
              commits = [
                  testing.commit(hash = "abc123", message = "Fix the frobnicator"),
                  testing.commit(hash = "def456", message = "Add a widget\\n\\nBug: 123"),
              ],
          )
          asserts.eq(
              res.findings,
              (testing.finding(message = "abc123: missing Bug: footer"),),
          )
      ```

    Args:
      hash: (optional) Non-empty commit hash string. Must be unique across all
        commits passed to testing.run(commits = [...]).
      message: (optional) Commit message string.
      files: (optional) Dict mapping file paths to string contents or
        testing.file() specs representing files at this commit. Files with
        affected = True (the default) are returned by commit.changed_files();
        all non-deleted files are readable via commit.read_file().
      is_merge: (optional) Whether commit.is_merge is True. Defaults to False.

    Returns:
      A commit struct with hash, message, files, and is_merge attributes.
    """
    pass

def _testing_exec_mock(cmd, retcode = 0, stdout = "", stderr = "", handler = None):
    """Constructs a mock specification for ctx.os.exec() calls in testing.run().

    Example:
      ```python
      load("//checks/ruff.star", "ruff")

      def test_ruff_clean():
          res = testing.run(
              ruff,
              files = {"main.py": "print('hi')\\n"},
              exec_mocks = [
                  testing.exec_mock(
                      cmd = ["ruff", "check", "--output-format=json", testing.any_args],
                      stdout = "[]",
                  ),
              ],
          )
          asserts.eq(res.findings, ())

      def test_ruff_unused_import():
          res = testing.run(
              ruff,
              files = {"main.py": "import os\\n"},
              exec_mocks = [
                  testing.exec_mock(
                      cmd = ["ruff", "check", "--output-format=json", "main.py"],
                      retcode = 1,
                      stdout = json.encode([{
                          "filename": testing.root + "/main.py",
                          "location": {"row": 1},
                          "message": "`os` imported but unused",
                      }]),
                  ),
              ],
          )
          asserts.eq(
              res.findings,
              (
                  testing.finding(
                      filepath = "main.py",
                      line = 1,
                      message = "`os` imported but unused",
                  ),
              ),
          )
      ```

    Args:
      cmd: Sequence of strings (or testing.any_args wildcards) matching the
        command arguments passed to ctx.os.exec(). Each testing.any_args
        matches zero or more arguments, like "*" in a shell glob, so mocks can
        tolerate flags being added or reordered. On Windows, the first element
        also matches the same command with an extension listed in %PATHEXT%
        appended (such as ".exe"), so the same mock works on every OS even
        when a check appends ".exe" to tool paths on Windows.
      retcode: (optional) Exit code returned by the mocked process. Defaults to
        0. Cannot be combined with handler.
      stdout: (optional) Standard output returned by the mocked process. Any
        occurrences of testing.root are replaced with the test checkout root.
      stderr: (optional) Standard error returned by the mocked process. Any
        occurrences of testing.root are replaced with the test checkout root.
      handler: (optional) A callable taking (cmd) that dynamically handles the
        command and optionally returns testing.exec_result(). It may be called
        more than once per command, since `testing.run()` re-runs checks to
        apply overlapping fixes.

    Returns:
      An exec_mock struct for passing to testing.run(exec_mocks = [...]).
    """
    pass

def _testing_exec_result(retcode = 0, stdout = "", stderr = ""):
    """Constructs a subprocess result to return from an exec_mock handler.

    Example:
      ```python
      load("//checks/black.star", "black")

      def _fake_black(cmd):
          if cmd[-1] == "bad.py":
              return testing.exec_result(retcode = 123, stderr = "cannot parse\\n")
          return testing.exec_result(stdout = "x = 1\\n")

      def test_black():
          res = testing.run(
              black,
              files = {"bad.py": "x = (\\n", "ugly.py": "x=1\\n"},
              exec_mocks = [
                  testing.exec_mock(
                      cmd = ["black", "-q", "-", "--stdin-filename", testing.any_args],
                      handler = _fake_black,
                  ),
              ],
          )
          asserts.eq(res.findings[0].message, "cannot parse")
          asserts.eq(res.files["ugly.py"], "x = 1\\n")
      ```

    Args:
      retcode: (optional) Exit code of the subprocess. Defaults to 0.
      stdout: (optional) Standard output string. Defaults to "".
      stderr: (optional) Standard error string. Defaults to "".

    Returns:
      A completed_subprocess struct.
    """
    pass

def _testing_file(content = "", action = "M", affected_lines = None, affected = True, old_content = None):
    """Constructs a virtual file specification for testing.run(files = {...}).

    Example:
      ```python
      load("//checks/no_tabs.star", "no_tabs")

      def test_no_tabs_only_checks_affected_lines():
          res = testing.run(
              no_tabs,
              files = {
                  "new.txt": testing.file("\\tadded\\n", action = "A"),
                  "old.txt": testing.file("\\tunchanged\\n", affected = False),
                  "partial.txt": testing.file(
                      "\\told\\n\\tnew\\n",
                      affected_lines = [(2, "\\tnew")],
                  ),
              },
          )
          asserts.eq([(f.filepath, f.line) for f in res.findings], [
              ("new.txt", 1),
              ("partial.txt", 2),
          ])
      ```

    Args:
      content: (optional) File contents as a string. Defaults to "".
      action: (optional) SCM action code (e.g. "A", "M", "D", or "" for an
        unmodified file included via --all or explicit file arguments).
        Defaults to "M".
      affected_lines: (optional) Sequence of (line_num, text) pairs or dict of
        {line_num: text} overriding meta.affected_lines(). If None,
        affected_lines() is computed from old_content (if set) or content.
      affected: (optional) Whether the file is included in
        ctx.scm.affected_files(). Defaults to True. Like unmodified files in a
        git checkout, unaffected files that aren't deleted have an empty action
        and, unless affected_lines is set, no lines from
        affected_lines(changed_only = True).
      old_content: (optional) Previous file contents as a string. When set,
        meta.old_content() returns it as bytes and (unless affected_lines is
        set) meta.affected_lines() is computed by diffing old_content against
        content.

    Returns:
      A file_spec struct for passing in the files dictionary of testing.run().
    """
    pass

def _testing_finding(
        message = "",
        level = "error",
        filepath = "",
        line = 0,
        col = 0,
        end_line = 0,
        end_col = 0,
        replacements = (),
        properties = None,
        commit_hash = "",
        edits = ()):
    """Constructs a finding struct for comparing against testing.run().findings.

    Example:
      ```python
      load("//checks/no_tabs.star", "no_tabs")

      def test_no_tabs():
          res = testing.run(no_tabs, files = {"a.txt": "one\\n\\ttwo\\n"})
          asserts.eq(
              res.findings,
              (
                  testing.finding(
                      level = "warning",
                      message = "tab found",
                      filepath = "a.txt",
                      line = 2,
                      col = 1,
                      end_col = 2,
                      replacements = ("  ",),
                  ),
              ),
          )
      ```

    Args:
      message: (optional) Finding message.
      level: (optional) Finding level ("notice", "warning", or "error").
        Defaults to "error".
      filepath: (optional) Relative file path.
      line: (optional) 1-based start line.
      col: (optional) 1-based start column, as a byte offset.
      end_line: (optional) 1-based end line.
      end_col: (optional) 1-based exclusive end column, as a byte offset.
      replacements: (optional) Sequence of replacement strings. Mutually
        exclusive with edits.
      properties: (optional) Dict of finding properties.
      commit_hash: (optional) Commit hash for commit message findings.
      edits: (optional) List or tuple of `shac.edit()` objects. Mutually
        exclusive with replacements.

    Returns:
      A finding struct matching the elements of testing.run().findings.
    """
    pass

def _testing_run(check, *, files = None, commits = None, vars = None, exec_mocks = None, args = None, subdir = None, uncommitted_files = None):
    """Executes a check (or 0-argument check registration function) hermetically.

    Can only be called during `shac test`.

    Example:
      ```python
      load("//checks/no_tabs.star", "no_tabs")

      def test_no_tabs():
          res = testing.run(
              no_tabs,
              files = {
                  "clean.txt": "no tabs here\\n",
                  "messy.txt": "one\\n\\ttwo\\n",
              },
          )
          asserts.eq([f.filepath for f in res.findings], ["messy.txt"])
          asserts.eq(res.files["messy.txt"], "one\\n  two\\n")
      ```

    Args:
      check: A shac.check object, a check implementation function taking ctx, or
        a 0-argument function that registers checks via shac.register_check().
      files: (optional) Dict mapping file paths (relative to subdir, if set)
        to either string contents or testing.file() specs.
      commits: (optional) Sequence of testing.commit() specs returned by
        ctx.scm.commits().
      vars: (optional) Dict of runtime variable overrides for ctx.vars.get().
      exec_mocks: (optional) Sequence of testing.exec_mock() specs intercepting
        ctx.os.exec() calls. Unmatched commands execute in the real sandbox,
        with the same access to the repository as they have under shac check
        (including write access if shac.textproto sets writable_root).
      args: (optional) Dict of keyword arguments to bind to the check via
        with_args().
      subdir: (optional) Relative subdirectory within the repository root to
        scope the check run to, matching the behavior of nested shac.star
        entrypoints. When set, ctx.scm.root points to this subdirectory, and
        all paths are relative to it rather than to the repository root: the
        keys of files, the filepath of each finding, and the keys of the
        result's files. For example, with subdir = "build", pass
        files = {"BUILD.gn": ...} to create //build/BUILD.gn, and expect
        findings for it to have filepath = "BUILD.gn".
      uncommitted_files: (optional) Dict mapping file paths (relative to subdir,
        if set) to string contents or testing.file() specs representing
        uncommitted working-tree changes. When at least one entry has
        affected = True (the default), ctx.scm.commits(include_uncommitted = True)
        prepends a synthetic commit with hash = "" and message = "" exposing
        these files. This only populates ctx.scm.commits(); pass files to
        populate ctx.scm.all_files(), ctx.scm.affected_files(), and disk.

    Returns:
      A result struct with fields:
        findings: Tuple of finding structs emitted during the run.
        artifacts: Dict mapping artifact filepaths to string contents.
        files: Dict mapping non-deleted virtual file paths to their contents
          after applying fixable findings (single-replacement or `edits`) the
          way `shac fix` does: overlapping findings (including multiple findings
          on the same line) are applied by re-running the checks that emitted
          them against the partially-fixed files until all are applied, with
          multi-edit findings applied atomically (all-or-nothing) and checked
          for conflicts per edit. Re-runs don't affect findings or artifacts,
          and their print() output is discarded. testing.run() fails if the
          fixes don't converge.
    """
    pass

def _testing_write_file(filepath, content):
    """Writes a file inside the test checkout from within `testing.run()`.

    Typically used in a `testing.exec_mock()` handler to simulate a tool that
    modifies files in place. Fails if called outside of `testing.run()`, since
    each `testing.run()` call creates a fresh test checkout.

    Example:
      ```python
      load("//checks/buildifier.star", "buildifier")

      def _buildifier_in_place(cmd):
          testing.write_file(cmd[-1], "x = 1\\n")

      def test_buildifier():
          res = testing.run(
              buildifier,
              files = {"BUILD.bazel": "x=1\\n"},
              exec_mocks = [
                  testing.exec_mock(
                      cmd = ["buildifier", testing.any_args],
                      handler = _buildifier_in_place,
                  ),
              ],
          )
          asserts.eq(res.files["BUILD.bazel"], "x = 1\\n")
      ```

    Args:
      filepath: Relative path (resolved against the test checkout root) or
        absolute path within the test temporary directory.
      content: String or bytes to write to the file.
    """
    pass

# testing is a global module exposing test harness primitives for `shac test`.
# It is only available in `*_test.star` files run by `shac test`.
#
# Unlike other files, `*_test.star` files can load() private ("_"-prefixed)
# symbols, e.g. `load("//checks/foo.star", "_foo_check")`, so tests can
# exercise a check's internal helpers without the check file having to export
# them.
testing = struct(
    # testing.any_args is a wildcard sentinel for matching zero or more
    # arguments in testing.exec_mock(cmd = [...]).
    any_args = struct(),
    commit = _testing_commit,
    exec_mock = _testing_exec_mock,
    exec_result = _testing_exec_result,
    file = _testing_file,
    finding = _testing_finding,
    # testing.root is a placeholder string that expands to the test checkout
    # root path inside testing.exec_mock() and testing.write_file().
    root = "",
    run = _testing_run,
    write_file = _testing_write_file,
)
