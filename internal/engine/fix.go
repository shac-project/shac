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
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// maxFixPasses bounds the number of times Fix re-runs checks in order to apply
// findings that were skipped in a previous pass because they overlapped with a
// finding that was applied. Multi-edit findings (such as adding an import or
// include at line 1 alongside an edit elsewhere) can serialize one finding per
// pass on line 1, while checks whose fixes don't make progress are already
// caught immediately by comparing file contents between passes, so this limit
// only exists as a safety net.
const maxFixPasses = 20

// Fix loads a main shac.star file from a root directory and runs checks defined
// in it, then applies suggested fixes to files on disk.
//
// Only findings with a single unambiguous fix (either a single entry in
// `replacements` or a non-empty `edits` sequence) and a level at or above
// o.FixLevel are fixed. A finding's `edits` are applied atomically
// (all-or-nothing).
//
// Findings whose edits overlap in line range are not applied together, since
// the later finding's fix was computed against file contents that the earlier
// finding changes. Inter-finding overlap is checked per edit (not by bounding
// box across distant edits); if any edit of a finding conflicts with an
// already-accepted finding, the entire finding is skipped without reserving its
// other lines, and the checks that had findings skipped are re-run until
// nothing is skipped. An error is returned if the fixes don't converge: either
// because a pass leaves the fixed files in a state already seen after an
// earlier pass (a no-op or oscillating fix), or because maxFixPasses is
// reached.
//
// If o.Report is set, the findings that remain once everything is fixed are
// reported to it, and ErrCheckFailed is returned if any of them is at or above
// o.FailLevel. Applying fixes can resolve or move other findings, and even cause
// new ones from checks that had none on the fixed files, so after any fix the
// checks are run again on all the files, both to fix the new findings and to
// report accurate results. To avoid running slow checks more than needed, the
// formatters are run and fixed first, like `shac fmt && shac check` would, so
// that the other checks normally run only once, on formatted files. All the
// checks are only re-run if the other checks' fixes change files.
//
// If o.Filter.FormatterFiltering is OnlyFormatters, o.Filter.AllowList is
// empty, and filtering leaves no formatter checks to run, Fix prints an
// informational message to stderr (unless quiet is true), writes the single
// file's unchanged contents to w if set, and returns nil.
func Fix(ctx context.Context, o *Options, quiet bool, w io.Writer) error {
	if o.FixLevel != Nothing && !o.FixLevel.isValid() {
		return fmt.Errorf("invalid fix level %q", o.FixLevel)
	}
	report := o.Report
	if report != nil && w != nil {
		return errors.New("cannot report findings when writing fixed contents")
	}
	if o.Stdin != nil && w == nil {
		return errors.New("cannot fix contents from stdin without writing fixed contents")
	}
	// Emitting formatted output to w (shac fmt --emit) only supports a single
	// file, not a directory.
	if w != nil && len(o.Files) == 1 {
		if fi, err := os.Stat(o.Files[0]); err == nil && fi.IsDir() {
			return fmt.Errorf("is a directory: %s", o.Files[0])
		}
	}
	// Passes narrow the checks and (possibly) the files; restore them so that
	// the caller's Options are unchanged on return.
	origFilter, origFiles := o.Filter, o.Files
	defer func() {
		o.Report = report
		o.Filter = origFilter
		o.Files = origFiles
		o.noDirWarning = false
	}()

	lo := loopOptions{quiet: quiet, warnDirs: !quiet, record: report != nil, w: w}
	if report == nil || o.Filter.FormatterFiltering != AllChecks {
		rec, _, err := fixLoop(ctx, o, lo)
		if errors.Is(err, errNoChecksToRun) && o.Filter.FormatterFiltering == OnlyFormatters && len(o.Filter.AllowList) == 0 {
			if !quiet {
				fmt.Fprintln(os.Stderr, "no formatters to run")
			}
			err = emitUnchanged(o, w)
		}
		return replay(ctx, report, err, rec)
	}

	o.Filter.FormatterFiltering = OnlyFormatters
	formatters, _, err := fixLoop(ctx, o, lo)
	noFormatters := errors.Is(err, errNoChecksToRun)
	if noFormatters {
		err = nil
	}
	if err != nil {
		return replay(ctx, report, err, formatters)
	}

	// If the other checks' fixes change files, all the checks run again below,
	// so there's no need to finish fixing in this phase.
	o.Filter.FormatterFiltering = OnlyNonFormatters
	// Without formatters, the first phase stopped before it could warn about
	// directories without affected files.
	others, changed, err := fixLoop(ctx, o, loopOptions{quiet: quiet, warnDirs: noFormatters && !quiet, record: true, stopOnChange: true})
	if errors.Is(err, errNoChecksToRun) && !noFormatters {
		err = nil
	}
	if err != nil || !changed {
		return replay(ctx, report, err, formatters, others)
	}

	// The other checks' fixes changed files, which may need formatting again
	// or otherwise affect any check's findings.
	if !quiet {
		fmt.Fprintln(os.Stderr, "re-running all checks since fixes changed files")
	}
	o.Filter.FormatterFiltering = AllChecks
	rec, _, err := fixLoop(ctx, o, loopOptions{quiet: quiet, record: true})
	return replay(ctx, report, err, rec)
}

// replay reports the output recorded by recs to report, if set, and returns
// err if set, or ErrCheckFailed if any recorded check failed.
func replay(ctx context.Context, report Report, err error, recs ...*recorder) error {
	if report == nil {
		return err
	}
	var failed bool
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		if err2 := rec.replay(ctx, report); errors.Is(err2, ErrCheckFailed) {
			failed = true
		} else if err2 != nil && err == nil {
			err = err2
		}
	}
	if err == nil && failed {
		return ErrCheckFailed
	}
	return err
}

// loopOptions configures fixLoop.
type loopOptions struct {
	quiet bool
	// warnDirs enables the warning about directory arguments without affected
	// files in the first pass.
	warnDirs bool
	// record makes fixLoop run the checks again on all the files after any
	// fix, until a pass changes no file, and return the output of that last
	// pass.
	record bool
	// stopOnChange makes fixLoop return as soon as a pass changes a file,
	// without a recorder.
	stopOnChange bool
	// w receives the fixed contents instead of the files, as in Fix().
	w io.Writer
}

// fixLoop runs the checks selected by o and applies their fixes until a pass
// leaves nothing to fix, as described by Fix().
//
// If the loop fails, the returned recorder holds the output of the failed pass
// if lo.record is set and the pass ran all the checks on all the files, since
// that output is then accurate. changed reports whether any file was changed.
func fixLoop(ctx context.Context, o *Options, lo loopOptions) (rec *recorder, changed bool, err error) {
	quiet, w := lo.quiet, lo.w
	origAllowList, origFiles := o.Filter.AllowList, o.Files
	// state holds the digest of every file fixed so far, keyed by absolute
	// path; files that were never fixed are unchanged since the first pass.
	// seen holds the fingerprint of the input of every re-run pass so far:
	// the on-disk state plus the checks and files the pass is narrowed to.
	state := map[string][sha256.Size]byte{}
	seen := map[[sha256.Size]byte]struct{}{}
	// full is true if the pass runs all the checks on all the files, rather
	// than only re-running the checks that had findings skipped.
	full := true
	// fixingPasses counts the passes that applied or skipped fixes. They are
	// bounded by maxFixPasses, unlike the full pass that finds nothing left to
	// fix and only confirms the findings to report.
	fixingPasses := 0
	for pass := 1; ; pass++ {
		fc := newFindingCollector(o.fixLevel(), quiet, pass > 1)
		rec = nil
		if lo.record && full {
			// Record the output of the checks so that it can be reported if
			// this pass turns out to be the last one.
			rec = &recorder{failLevel: o.failLevel()}
			fc.tee = rec
		}
		o.noDirWarning = !lo.warnDirs || pass > 1
		res, err := fixOnce(ctx, o, fc, w)
		if err != nil {
			return rec, changed, err
		}
		changed = changed || res.changed
		if lo.stopOnChange && res.changed {
			return nil, true, nil
		}

		var nextChecks, nextFiles []string
		var msg string
		noun := "finding"
		if res.numSkipped != 1 {
			noun += "s"
		}
		if res.numSkipped == 0 {
			if !lo.record || (full && !res.changed) {
				return rec, changed, nil
			}
			nextChecks, nextFiles, full = origAllowList, origFiles, true
			msg = fmt.Sprintf("re-running checks to find remaining findings (pass %d)", pass+1)
		} else {
			if w != nil {
				// When writing to w instead of modifying files in place,
				// re-running the checks would see the unmodified files and
				// produce the same findings, so there's no point in doing
				// another pass. This is a limitation of the mode rather than
				// a misbehaving check, so warn (even in quiet mode, since
				// silently leaving findings unfixed is worse than a bit of
				// noise) instead of failing.
				fmt.Fprintf(os.Stderr, "%d %s not applied due to overlap with other fixes; apply the emitted fixes and run again\n", res.numSkipped, noun)
				return nil, changed, nil
			}
			// Only the checks that had findings skipped need to run again;
			// the checks whose findings were all applied have nothing left to
			// do. Every skipped check ran in this pass, so it is allowed by
			// the original filter and the narrowed allowlist is a subset of
			// it.
			nextChecks = res.skippedChecks
			// Similarly only the files with skipped findings need to be
			// analyzed again, but only narrow o.Files when the caller already
			// specified files, so that every pass runs in the same mode.
			// Switching from git mode to files mode would change what the
			// checks see: affected_files() reports action == "" for specified
			// files, and the ignore list from shac.textproto is not applied to
			// them.
			nextFiles = origFiles
			if len(origFiles) > 0 {
				nextFiles = res.skippedFiles
			}
			full = false
			msg = fmt.Sprintf("%d %s not yet fixed due to overlap with applied fixes; re-running checks (pass %d)", res.numSkipped, noun, pass+1)
		}
		// The next pass is fully determined by the on-disk state and what it
		// is narrowed to, so if that input was already seen, the pass will
		// produce the same output as before and the fixes will never
		// converge: a no-op replacement repeats the previous input and
		// oscillating replacements repeat an older one. Stop right away
		// rather than running out the pass bound.
		if res.changed || res.numSkipped > 0 {
			fixingPasses++
		}
		maps.Copy(state, res.written)
		fp := rerunFingerprint(state, nextChecks, nextFiles)
		_, repeated := seen[fp]
		seen[fp] = struct{}{}
		if repeated || fixingPasses >= maxFixPasses {
			if res.numSkipped == 0 {
				return nil, changed, fmt.Errorf("fixes did not converge after %d passes", pass)
			} else if repeated {
				return nil, changed, fmt.Errorf("%d %s not fixed: fixes did not converge after %d passes", res.numSkipped, noun, pass)
			}
			return nil, changed, fmt.Errorf("%d %s still not fixed after %d passes due to overlap with other fixes", res.numSkipped, noun, pass)
		}
		if !quiet {
			fmt.Fprintln(os.Stderr, msg)
		}
		o.Filter.AllowList = nextChecks
		o.Files = nextFiles
	}
}

// rerunFingerprint hashes the input of a re-run pass: the digests of the files
// fixed so far, keyed by absolute path, and the checks and files the pass is
// narrowed to. Each element is NUL-terminated and the sections are separated
// by an empty element so that different inputs can't hash the same.
func rerunFingerprint(state map[string][sha256.Size]byte, checks, files []string) [sha256.Size]byte {
	h := sha256.New()
	for _, path := range slices.Sorted(maps.Keys(state)) {
		digest := state[path]
		h.Write([]byte(path + "\x00"))
		h.Write(digest[:])
	}
	h.Write([]byte{0})
	for _, check := range checks {
		h.Write([]byte(check + "\x00"))
	}
	h.Write([]byte{0})
	for _, file := range files {
		h.Write([]byte(file + "\x00"))
	}
	var fp [sha256.Size]byte
	h.Sum(fp[:0])
	return fp
}

// passResult summarizes one pass of fixOnce.
type passResult struct {
	// numSkipped is the number of findings that were not applied because they
	// overlapped with an applied finding.
	numSkipped int
	// skippedChecks are the names of the checks with skipped findings, sorted.
	skippedChecks []string
	// skippedFiles are the absolute paths of the files with skipped findings,
	// sorted.
	skippedFiles []string
	// written holds the digest of the contents of each file written in this
	// pass, keyed by absolute path. It is unused when writing to w instead of
	// the files, since the checks are not re-run then.
	written map[string][sha256.Size]byte
	// changed is true if any file's contents were changed in this pass.
	changed bool
}

// fixOnce runs the checks once, collecting findings to fix with fc, and
// applies all non-overlapping findings.
func fixOnce(ctx context.Context, o *Options, fc *findingCollector, w io.Writer) (passResult, error) {
	var res passResult
	o.Report = fc
	if err := Run(ctx, o); err != nil && !errors.Is(err, ErrCheckFailed) {
		return res, err
	}

	orderedFiles := make([]findingFile, 0, len(fc.findingsByFile))
	for f := range fc.findingsByFile {
		orderedFiles = append(orderedFiles, f)
	}
	// Sort for determinism.
	slices.SortFunc(orderedFiles, func(a, b findingFile) int {
		return cmp.Compare(a.path, b.path)
	})

	if len(orderedFiles) == 0 && len(o.Files) == 1 && w != nil {
		// In this scenario, there are no fixes to perform, there is only one
		// file being requested to format, and we are being requested to
		// write the files contents out. Just emit the file right back out.
		return res, emitUnchanged(o, w)
	}

	skippedChecks := map[string]struct{}{}
	res.written = make(map[string][sha256.Size]byte, len(orderedFiles))
	for _, f := range orderedFiles {
		path := filepath.Join(f.root, f.path)
		b, err := contentsToFix(o, path)
		if err != nil {
			return res, err
		}
		fr, err := fixFindings(path, b, fc.findingsByFile[f], w)
		if err != nil {
			return res, err
		}
		res.written[path] = fr.digest
		res.changed = res.changed || fr.changed
		if fr.numSkipped > 0 {
			res.numSkipped += fr.numSkipped
			res.skippedFiles = append(res.skippedFiles, path)
			for _, check := range fr.skippedChecks {
				skippedChecks[check] = struct{}{}
			}
		}
		noun := "issue"
		if fr.numFixed != 1 {
			noun += "s"
		}
		if !fc.quiet {
			fmt.Fprintf(os.Stderr, "Fixed %d %s in %s\n", fr.numFixed, noun, f.path)
		}
	}
	res.skippedChecks = slices.Sorted(maps.Keys(skippedChecks))
	slices.Sort(res.skippedFiles)
	return res, nil
}

// emitUnchanged writes the single target file's unmodified contents to w when
// emitting output without applying any fixes.
func emitUnchanged(o *Options, w io.Writer) error {
	if w == nil || len(o.Files) != 1 {
		return nil
	}
	b, err := contentsToFix(o, o.Files[0])
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// contentsToFix returns the contents that fixes for the file at path apply to.
func contentsToFix(o *Options, path string) ([]byte, error) {
	// With stdin, the checks only see the one file, whose contents on disk may
	// differ from stdin.
	if o.Stdin != nil {
		return o.Stdin, nil
	}
	return os.ReadFile(path)
}

// fileFixResult summarizes the application of findings to one file.
type fileFixResult struct {
	// numFixed is the number of findings that were applied.
	numFixed int
	// numSkipped is the number of findings that were not applied because they
	// overlapped with an applied finding.
	numSkipped int
	// skippedChecks are the names of the checks that emitted the skipped
	// findings, possibly with duplicates.
	skippedChecks []string
	// digest is a hash of the file contents after applying the findings. It's
	// only set by fixFindings.
	digest [sha256.Size]byte
	// changed is true if applying the findings changed the file contents.
	// It's only set by fixFindings.
	changed bool
}

// fixFindings applies the given findings to b, the contents of the file at
// path, writing the result to w if non-nil or back to the file otherwise.
//
// IMPORTANT: When w is non-nil, path may point into a deleted temporary root
// (for Options.Stdin), so do not stat or read path in that branch.
func fixFindings(path string, b []byte, findings []findingToFix, w io.Writer) (fileFixResult, error) {
	content, res, err := applyReplacements(string(b), findings)
	if err != nil {
		return res, err
	}
	res.digest = sha256.Sum256([]byte(content))
	res.changed = content != string(b)
	if w != nil {
		if _, err := io.WriteString(w, content); err != nil {
			return res, err
		}
	} else {
		fi, err := os.Stat(path)
		if err != nil {
			return res, err
		}
		if err := os.WriteFile(path, []byte(content), fi.Mode()); err != nil {
			return res, err
		}
	}
	return res, nil
}

// applyReplacements applies non-overlapping findings to content and returns the
// updated content along with which findings were fixed and skipped.
//
// Each finding's edits are treated atomically: if any edit of a finding shares
// a line with any edit of an already-accepted finding, the entire finding is
// skipped without reserving its non-conflicting lines.
func applyReplacements(content string, findings []findingToFix) (string, fileFixResult, error) {
	var res fileFixResult
	lines := strings.SplitAfter(content, "\n")
	// lines ends with an empty element if content ends with a newline, which
	// doesn't count as a line of the file.
	numLines := len(lines)
	if lines[numLines-1] == "" {
		numLines--
	}

	// Copy and sort each finding's edits in ascending span order so callers'
	// slices are untouched and findings compare canonically regardless of the
	// order their edits were emitted.
	prepared := make([]findingToFix, 0, len(findings))
	for _, f := range findings {
		if len(f.edits) == 0 {
			continue
		}
		sortedEdits := slices.Clone(f.edits)
		slices.SortFunc(sortedEdits, func(a, b Edit) int {
			return cmp.Or(
				compareEditSpan(a.Span, b.Span, lines),
				cmp.Compare(a.Replacement, b.Replacement),
			)
		})
		prepared = append(prepared, findingToFix{
			check: f.check,
			edits: sortedEdits,
		})
	}

	// Sort findings deterministically across their ordered edits so that
	// overlapping findings from different checks are applied in a stable order
	// rather than goroutine completion order. Whole-file edits (Start.Line == 0)
	// sort first so full-file replacements take precedence over line edits.
	slices.SortStableFunc(prepared, func(a, b findingToFix) int {
		for i := range min(len(a.edits), len(b.edits)) {
			if c := compareEditSpan(a.edits[i].Span, b.edits[i].Span, lines); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(len(a.edits), len(b.edits)); c != 0 {
			return c
		}
		if c := cmp.Compare(a.check, b.check); c != 0 {
			return c
		}
		for i := range len(a.edits) {
			if c := cmp.Compare(a.edits[i].Replacement, b.edits[i].Replacement); c != 0 {
				return c
			}
		}
		return 0
	})

	var acceptedEdits []Edit
	var occupied []lineRange
	for _, f := range prepared {
		// Validate and normalize ALL edits in the finding before checking
		// inter-finding overlap.
		for j := range f.edits {
			ed := &f.edits[j]
			// Validate before normalizing because normalize() indexes into lines.
			endLine := ed.Span.End.Line
			if endLine == 0 {
				endLine = ed.Span.Start.Line
			}
			// The empty element after a trailing newline is a valid line to
			// target because it allows inserting text at the end of the file.
			if ed.Span.Start.Line > len(lines) || endLine > len(lines) {
				lineCount := fmt.Sprintf("%d lines", numLines)
				if numLines == 1 {
					lineCount = "1 line"
				}
				return "", fileFixResult{}, fmt.Errorf(
					"check %q emitted finding with span (lines %d-%d) beyond end of file (%s)",
					f.check, ed.Span.Start.Line, endLine, lineCount)
			}
			ed.normalize(lines)
			startLineLen := len(lines[ed.Span.Start.Line-1])
			endLineLen := len(lines[ed.Span.End.Line-1])
			if ed.Span.Start.Col-1 > startLineLen || ed.Span.End.Col-1 > endLineLen {
				return "", fileFixResult{}, fmt.Errorf(
					"check %q emitted finding with column out of bounds on lines %d-%d",
					f.check, ed.Span.Start.Line, ed.Span.End.Line)
			}
		}

		// Skip fixing any finding if ANY of its edits overlaps in line range
		// with an edit of an already-accepted finding. Checking per edit (not
		// bounding box) lets non-conflicting findings between distant edits
		// apply in the same pass, while skipping all-or-nothing avoids partial
		// fixes or reserving lines for a skipped finding.
		conflicts := false
		for _, ed := range f.edits {
			if overlapsAnyLineRange(occupied, lineRange{start: ed.Span.Start.Line, end: ed.Span.End.Line}) {
				conflicts = true
				break
			}
		}
		if conflicts {
			res.numSkipped++
			res.skippedChecks = append(res.skippedChecks, f.check)
			continue
		}

		for _, ed := range f.edits {
			occupied = addLineRange(occupied, lineRange{start: ed.Span.Start.Line, end: ed.Span.End.Line})
		}
		acceptedEdits = append(acceptedEdits, f.edits...)
		res.numFixed++
	}

	// Sort all accepted normalized edits in ascending span order and reverse so
	// edits are applied from bottom-right to top-left without invalidating
	// earlier edits' line numbers or column offsets (including multiple
	// non-overlapping edits on the same line and zero-length insertions).
	slices.SortFunc(acceptedEdits, func(a, b Edit) int {
		return cmp.Or(
			cmp.Compare(a.Span.Start.Line, b.Span.Start.Line),
			cmp.Compare(a.Span.Start.Col, b.Span.Start.Col),
			cmp.Compare(a.Span.End.Line, b.Span.End.Line),
			cmp.Compare(a.Span.End.Col, b.Span.End.Col),
			cmp.Compare(a.Replacement, b.Replacement),
		)
	})
	slices.Reverse(acceptedEdits)

	for _, ed := range acceptedEdits {
		replLines := strings.SplitAfter(ed.Replacement, "\n")
		// Update replacement to contain entire lines so we can replace all the
		// affected lines in one go.
		replLines[0] = lines[ed.Span.Start.Line-1][:ed.Span.Start.Col-1] + replLines[0]
		replLines[len(replLines)-1] += lines[ed.Span.End.Line-1][ed.Span.End.Col-1:]

		lines = slices.Replace(
			lines,
			ed.Span.Start.Line-1,
			ed.Span.End.Line,
			replLines...)
	}

	return strings.Join(lines, ""), res, nil
}

func compareEditSpan(a, b Span, lines []string) int {
	effectiveEndCol := func(s Span, endLine int) int {
		if s.End.Col != 0 || endLine < 1 || endLine > len(lines) {
			return s.End.Col
		}
		return len(lines[endLine-1]) + 1
	}
	aEndLine := max(a.End.Line, a.Start.Line)
	bEndLine := max(b.End.Line, b.Start.Line)
	return cmp.Or(
		cmp.Compare(a.Start.Line, b.Start.Line),
		cmp.Compare(max(a.Start.Col, 1), max(b.Start.Col, 1)),
		cmp.Compare(aEndLine, bEndLine),
		cmp.Compare(effectiveEndCol(a, aEndLine), effectiveEndCol(b, bEndLine)),
	)
}

// lineRange is an inclusive 1-based line interval [start, end].
type lineRange struct {
	start int
	end   int
}

// overlapsAnyLineRange reports whether r overlaps any range in the sorted,
// disjoint slice occupied.
func overlapsAnyLineRange(occupied []lineRange, r lineRange) bool {
	idx, _ := slices.BinarySearchFunc(occupied, r.start, func(o lineRange, target int) int {
		if o.end < target {
			return -1
		}
		if o.start > target {
			return 1
		}
		return 0
	})
	return idx < len(occupied) && occupied[idx].start <= r.end && r.start <= occupied[idx].end
}

// addLineRange inserts r into the sorted, disjoint slice occupied, merging any
// overlapping or adjacent intervals.
func addLineRange(occupied []lineRange, r lineRange) []lineRange {
	idx, _ := slices.BinarySearchFunc(occupied, r.start-1, func(o lineRange, target int) int {
		if o.end < target {
			return -1
		}
		if o.start > target {
			return 1
		}
		return 0
	})
	end := idx
	for end < len(occupied) && occupied[end].start <= r.end+1 {
		r.start = min(r.start, occupied[end].start)
		r.end = max(r.end, occupied[end].end)
		end++
	}
	return slices.Replace(occupied, idx, end, r)
}

type findingFile struct {
	root string
	path string
}

type findingToFix struct {
	// check is the name of the check that emitted the finding.
	check string
	// edits holds one or more non-overlapping edits forming a single atomic fix.
	edits []Edit
}

// newFindingToFix converts a finding's replacements or edits into a uniform
// findingToFix if the finding carries a single unambiguous fix.
func newFindingToFix(check string, s Span, replacements []string, edits []Edit) (findingToFix, bool) {
	if len(replacements) == 1 {
		return findingToFix{
			check: check,
			edits: []Edit{{Span: s, Replacement: replacements[0]}},
		}, true
	}
	if len(edits) > 0 {
		return findingToFix{
			check: check,
			edits: slices.Clone(edits),
		}, true
	}
	return findingToFix{}, false
}

// normalize applies all default values to the edit's span, updating it
// in-place.
func (e *Edit) normalize(fileLines []string) {
	// If start_line is unset then all other span fields will also be unset, and
	// the span defaults to the whole file.
	if e.Span.Start.Line == 0 {
		e.Span.Start.Line = 1
		e.Span.End.Line = len(fileLines)
	}
	// end_line defaults to start_line.
	if e.Span.End.Line == 0 {
		e.Span.End.Line = e.Span.Start.Line
	}
	// start_col defaults to 1.
	if e.Span.Start.Col == 0 {
		e.Span.Start.Col = 1
	}
	// end_col defaults to the last column of the ending line.
	if e.Span.End.Col == 0 {
		idx := e.Span.End.Line - 1
		e.Span.End.Col = len(fileLines[idx]) + 1
	}
}

// findingCollector is the Report used while fixing. It collects the findings
// to fix, and forwards everything to tee, if set.
type findingCollector struct {
	mu             sync.Mutex
	findingsByFile map[findingFile][]findingToFix
	countsByCheck  map[string]int
	// minLevel is the minimum level of findings to fix.
	minLevel Level
	quiet    bool
	// rerun is true when the checks are being re-run to apply findings that
	// were skipped in a previous pass. Checks that have nothing to fix are
	// not logged in that case, since they were already reported.
	rerun bool
	// tee receives everything reported by the checks. When set, it is
	// responsible for showing the checks' output, so the collector doesn't
	// log check results or print() output itself.
	tee Report
	out io.Writer
}

func newFindingCollector(minLevel Level, quiet, rerun bool) *findingCollector {
	return &findingCollector{
		findingsByFile: map[findingFile][]findingToFix{},
		countsByCheck:  map[string]int{},
		minLevel:       minLevel,
		quiet:          quiet,
		rerun:          rerun,
		out:            os.Stderr,
	}
}

var _ Report = (*findingCollector)(nil)

func (c *findingCollector) EmitFinding(ctx context.Context, check string, level Level, message, root, file string, s Span, replacements []string, edits []Edit, props map[string]string) error {
	if c.tee != nil {
		if err := c.tee.EmitFinding(ctx, check, level, message, root, file, s, replacements, edits, props); err != nil {
			return err
		}
	}
	// Only findings with a single unambiguous fix (a single replacement or a
	// non-empty multi-edit list) are automatically fixed. Findings with more
	// than one entry in replacements represent alternative fixes that cannot be
	// automatically chosen.
	if level.AtLeast(c.minLevel) {
		if f, ok := newFindingToFix(check, s, replacements, edits); ok {
			c.mu.Lock()
			defer c.mu.Unlock()
			key := findingFile{root: root, path: filepath.FromSlash(file)}
			c.findingsByFile[key] = append(c.findingsByFile[key], f)
			c.countsByCheck[check]++
		}
	}
	return nil
}

func (c *findingCollector) EmitCommitMessageFinding(ctx context.Context, check string, level Level, message string, commitHash string, commitMessage string, s Span, props map[string]string) error {
	if c.tee != nil {
		return c.tee.EmitCommitMessageFinding(ctx, check, level, message, commitHash, commitMessage, s, props)
	}
	return nil
}

func (c *findingCollector) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	if c.tee != nil {
		return c.tee.EmitArtifact(ctx, check, root, file, content)
	}
	return nil
}

func (c *findingCollector) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level Level, err error) {
	if c.tee != nil {
		c.tee.CheckCompleted(ctx, check, start, d, level, err)
		return
	}
	c.mu.Lock()
	count := c.countsByCheck[check]
	c.mu.Unlock()

	// TODO(olivernewman): Make this output colorful.
	d = d.Round(time.Millisecond)
	if err != nil {
		c.logf("- %s (error in %s): %s", check, d, err)
	} else if count == 0 {
		if !c.rerun {
			c.logf("- %s (all good in %s)", check, d)
		}
	} else {
		noun := "finding"
		if count > 1 {
			noun += "s"
		}
		c.logf("- %s (%d %s to fix in %s)", check, count, noun, d)
	}
}

func (c *findingCollector) Print(ctx context.Context, check, file string, line int, message string) {
	if c.tee != nil {
		c.tee.Print(ctx, check, file, line, message)
		return
	}
	if check != "" {
		c.logf("- %s [%s:%d] %s", check, file, line, message)
	} else {
		c.logf("[%s:%d] %s", file, line, message)
	}
}

func (c *findingCollector) logf(s string, a ...any) {
	if !c.quiet {
		fmt.Fprintf(c.out, s+"\n", a...)
	}
}

// recorder is a Report that records everything reported to it so that it can
// be replayed to another Report later.
type recorder struct {
	// failLevel is the minimum level of findings that causes a check to fail.
	failLevel Level

	mu     sync.Mutex
	events []func(context.Context, Report) error
	failed bool
}

var _ Report = (*recorder)(nil)

func (r *recorder) record(f func(context.Context, Report) error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, f)
}

// replay reports everything that was recorded to report, in the original
// order, and returns ErrCheckFailed if any check failed.
func (r *recorder) replay(ctx context.Context, report Report) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.events {
		if err := f(ctx, report); err != nil {
			return err
		}
	}
	if r.failed {
		return ErrCheckFailed
	}
	return nil
}

func (r *recorder) EmitFinding(ctx context.Context, check string, level Level, message, root, file string, s Span, replacements []string, edits []Edit, props map[string]string) error {
	r.record(func(ctx context.Context, report Report) error {
		return report.EmitFinding(ctx, check, level, message, root, file, s, replacements, edits, props)
	})
	return nil
}

func (r *recorder) EmitCommitMessageFinding(ctx context.Context, check string, level Level, message string, commitHash string, commitMessage string, s Span, props map[string]string) error {
	r.record(func(ctx context.Context, report Report) error {
		return report.EmitCommitMessageFinding(ctx, check, level, message, commitHash, commitMessage, s, props)
	})
	return nil
}

func (r *recorder) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	if root != "" {
		// The file may disappear once this returns, so read it now and replay
		// it as content.
		b, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			return err
		}
		root, content = "", b
	}
	r.record(func(ctx context.Context, report Report) error {
		return report.EmitArtifact(ctx, check, root, file, content)
	})
	return nil
}

func (r *recorder) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level Level, err error) {
	r.record(func(ctx context.Context, report Report) error {
		report.CheckCompleted(ctx, check, start, d, level, err)
		return nil
	})
	if level.AtLeast(r.failLevel) {
		r.mu.Lock()
		r.failed = true
		r.mu.Unlock()
	}
}

func (r *recorder) Print(ctx context.Context, check, file string, line int, message string) {
	r.record(func(ctx context.Context, report Report) error {
		report.Print(ctx, check, file, line, message)
		return nil
	})
}
