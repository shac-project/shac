# Shac Design

Why do we need another system for static code analysis? Shac does a few things
that no known existing system does.

At a high level, shac's goals are simple:

* Run checks safely and deterministically
* _Really fast_ — maximize utilization of available resources to minimize
  wall-clock delay for interactive developers, CI, and automated agents alike.

These goals inform the chosen design and its architectural constraints:

* Use a two-stage Starlark execution model (`shac.star` load/registration
  followed by parallel check evaluation)
* Sandbox check subprocesses across platforms (`nsjail` on Linux,
  `sandbox-exec` on macOS) so checks cannot mutate the checkout or reach the
  network unless explicitly declared
* Converge formatters and auto-fixes deterministically (`shac fmt` and
  `shac fix`) via declarative replacement spans rather than in-place mutations
* Test Starlark checks hermetically with `shac test` (`*_test.star`)

## Execution & Fix Convergence

Shac first evaluates `shac.star` (and loaded `.star` modules) to discover
registered checks, freezing global Starlark state before running checks
concurrently. Checks never modify tracked files on disk directly; instead they
emit findings and optional `replacements` via `ctx.emit.finding(...)`.

During `shac fix`, shac applies non-overlapping replacements in deterministic
order—running formatters before non-formatter fixers and re-running checks
when fixes alter files—and can emit structured SARIF output via
`--json-output`. `shac fmt` runs only formatters and applies their
replacements.

## Cross-Platform Subprocess Sandboxing

Subprocesses launched through `ctx.os.exec(...)` run inside an OS-specific
sandbox (`internal/sandbox`):

* **Linux (`nsjail`):** Runs inside an isolated mount and network namespace
  (unless `allow_network = True`), mounting the checkout read-only by default
  (unless `writable_root: true` is set) and mounting configured
  `passthrough_env` paths read-only or writable as declared. Writable scratch
  space is exposed for temporary files and directories (`ctx.io.tempdir()`,
  `ctx.io.tempfile()`, and `TMPDIR`), along with `/dev/null` and a tmpfs
  `/dev/shm`.
* **macOS (`sandbox-exec`):** Enforces `(deny network*)` (unless
  `allow_network = True` is passed to `ctx.os.exec(...)`; the `allow_network`
  field in `shac.textproto` is not currently enforced) and `(deny file-write*)`
  by default, allowing writes only to symlink-resolved writable mounts (such
  as `ctx.io.tempdir()`, `ctx.io.tempfile()`, `TMPDIR`, `writable_root: true`,
  and writable `passthrough_env` paths) and standard device nodes while denying
  writes to nested read-only submounts.

Toolchains located in relative repo directories or hermetic caches can be
prepended onto `PATH` (or other path-list variables) via the `env_prefixes`
parameter of `ctx.os.exec(...)`.

## Standard Library `ctx` Surface

Each check receives a read-only `ctx` struct providing hermetic access to
finding emission, workspace I/O and scratch files, sandboxed subprocesses, host
platform metadata, regular expressions, SCM diffs and commits, and declared
runtime variables. See [stdlib.md](stdlib.md) (generated from `doc/stdlib.star`
and verified against the live runtime by `checks/check_doc.star`) for the
complete API reference.

## Hermetic Starlark Check Testing (`shac test`)

Checks are unit-tested in `*_test.star` files executed by `shac test` (with
optional `--only`, `--skip`, and `--json-output` flags). Test files gain access
to the predeclared `testing` and `asserts` modules (documented in
[stdlib.md](stdlib.md)), enabling `testing.run(...)` and `testing.exec_mock(...)`
to verify diagnostics, spans, and applied `replacements` against synthetic
files and commits in milliseconds.
