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

package reporting

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mattn/go-colorable"
	"github.com/mattn/go-isatty"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
)

// Report is a closable engine.Report.
//
// Concurrency contract:
//   - Methods may be called concurrently across different check names.
//   - For any single check name, calls to EmitFinding, EmitArtifact, and CheckCompleted
//     are guaranteed to be called sequentially.
type Report interface {
	io.Closer
	engine.Report
}

// Get returns the right reporting implementation based on the current
// environment.
//
// If quiet is true, the reporters that write to stdout omit non-actionable
// output, namely the completion line for each check that passed. Findings and
// the completion lines of checks that failed or emitted warnings are always
// reported.
//
// failLevel is the minimum level of findings that causes a check to fail, as
// in engine.Options.FailLevel. It defaults to engine.Error.
func Get(ctx context.Context, quiet bool, failLevel engine.Level) (*MultiReport, error) {
	r := &MultiReport{}

	// On LUCI/Swarming. ResultDB!
	if os.Getenv("LUCI_CONTEXT") != "" {
		l := &luci{
			batchWaitDuration: 20 * time.Millisecond,
			failLevel:         failLevel,
		}
		if err := l.init(ctx); err != nil {
			return nil, err
		}
		r.Reporters = append(r.Reporters, l)
	}

	// The following reporters all emit to stdout so they are mutually
	// exclusive.
	switch {
	case os.Getenv("GITHUB_RUN_ID") != "":
		// On GitHub Actions. Emits GitHub Workflows commands.
		r.Reporters = append(r.Reporters, &synchronized{r: &github{out: os.Stdout}})
	case os.Getenv("TERM") != "dumb" && isatty.IsTerminal(os.Stderr.Fd()):
		// Active terminal. Colors! This includes VSCode's integrated terminal.
		r.Reporters = append(r.Reporters, &synchronized{r: &interactive{
			out:       colorable.NewColorableStdout(),
			quiet:     quiet,
			failLevel: failLevel,
		}})
	case os.Getenv("VSCODE_GIT_IPC_HANDLE") != "":
		// VSCode extension.
		// TODO(maruel): Return SARIF.
		r.Reporters = append(r.Reporters, &synchronized{r: &basic{out: os.Stdout, quiet: quiet, failLevel: failLevel}})
	default:
		// Anything else, e.g. redirected output.
		r.Reporters = append(r.Reporters, &synchronized{r: &basic{out: os.Stdout, quiet: quiet, failLevel: failLevel}})
	}

	return r, nil
}

// synchronized wraps a Report object and adds synchronization of calls to
// ensure that checks cannot emit potentially multi-line data simultaneously.
// For example, we don't want two checks to simultaneously emit multi-line
// chunks of output to the command line and have those chunks of output be
// interleaved.
//
// It should be used to wrap any reporter that writes to stdout.
type synchronized struct {
	r  Report
	mu sync.Mutex
}

func (s *synchronized) Close() error {
	return s.r.Close()
}

func (s *synchronized) EmitFinding(ctx context.Context, check string, level engine.Level, message, root, file string, span engine.Span, replacements []string, edits []engine.Edit, props map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.EmitFinding(ctx, check, level, message, root, file, span, replacements, edits, props)
}

func (s *synchronized) EmitCommitMessageFinding(ctx context.Context, check string, level engine.Level, message string, commitHash string, commitMessage string, span engine.Span, props map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.EmitCommitMessageFinding(ctx, check, level, message, commitHash, commitMessage, span, props)
}

func (s *synchronized) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.r.EmitArtifact(ctx, check, root, file, content)
}

func (s *synchronized) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level engine.Level, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r.CheckCompleted(ctx, check, start, d, level, err)
}

func (s *synchronized) Print(ctx context.Context, check, file string, line int, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.r.Print(ctx, check, file, line, message)
}

// isSuccess returns true if a check completed without an error and without
// emitting any findings that failed the check or warnings, i.e. there is
// nothing for the user to act on. level is the highest level emitted by the
// check.
func isSuccess(level, failLevel engine.Level, err error) bool {
	return err == nil && !level.AtLeast(engine.Warning) && !isFailure(level, failLevel)
}

// isFailure returns true if a check that emitted findings with a highest level
// of level failed. failLevel is the minimum level of findings that causes a
// check to fail, and defaults to engine.Error.
func isFailure(level, failLevel engine.Level) bool {
	if failLevel == engine.Nothing {
		failLevel = engine.Error
	}
	return level.AtLeast(failLevel)
}

type basic struct {
	out io.Writer
	// quiet suppresses the completion line for checks that passed.
	quiet bool
	// failLevel is the minimum level of findings that causes a check to fail.
	failLevel engine.Level
}

func (b *basic) Close() error {
	return nil
}

func (b *basic) EmitFinding(ctx context.Context, check string, level engine.Level, message, root, file string, s engine.Span, replacements []string, edits []engine.Edit, props map[string]string) error {
	_, err := fmt.Fprintln(b.out, overviewString(false, unknownAnsi, check, level, message, root, file, s, replacements, props))
	return err
}

func (b *basic) EmitCommitMessageFinding(ctx context.Context, check string, level engine.Level, message string, commitHash string, commitMessage string, s engine.Span, props map[string]string) error {
	// Use "Commit <hash>" as the file name to reuse standard formatting.
	hashLen := min(len(commitHash), 8)
	_, err := fmt.Fprintln(b.out, overviewString(false, unknownAnsi, check, level, message, "", "Commit "+commitHash[:hashLen], s, nil, props))
	return err
}

func (b *basic) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	return errors.New("not implemented")
}

func (b *basic) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level engine.Level, err error) {
	success := isSuccess(level, b.failLevel, err)
	if b.quiet && success {
		return
	}
	if err != nil {
		level = engine.Error
	}
	l := string(level)
	if success {
		l = "success"
	}
	if err != nil {
		fmt.Fprintf(b.out, "- %s (%s in %s): %s\n", check, l, d.Round(time.Millisecond), err)
	} else {
		fmt.Fprintf(b.out, "- %s (%s in %s)\n", check, l, d.Round(time.Millisecond))
	}
}

func (b *basic) Print(ctx context.Context, check, file string, line int, message string) {
	if check != "" {
		fmt.Fprintf(b.out, "- %s [%s:%d] %s\n", check, file, line, message)
	} else {
		fmt.Fprintf(b.out, "[%s:%d] %s\n", file, line, message)
	}
}

var githubDataReplacer = strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")

// github is the Report implementation when running inside a GitHub Actions
// Workflow.
//
// See https://docs.github.com/en/actions/using-workflows/workflow-commands-for-github-actions
type github struct {
	out io.Writer
}

func (g *github) Close() error {
	return nil
}

func (g *github) EmitFinding(ctx context.Context, check string, level engine.Level, message, root, file string, s engine.Span, replacements []string, edits []engine.Edit, props map[string]string) error {
	var builder strings.Builder
	fmt.Fprintf(&builder, "::%s ", level)
	titlePrefix := "::"
	// TODO(eakammer): properties does not have an analog in github actions; however, we could
	// consider including the information in the title or error message
	if file != "" {
		titlePrefix = ","
		fmt.Fprintf(&builder, "::file=%s", file)
		// TODO(maruel): Do not drop replacements!
		if s.Start.Line > 0 {
			fmt.Fprintf(&builder, ",line=%d", s.Start.Line)
			if s.Start.Col > 0 {
				fmt.Fprintf(&builder, ",col=%d", s.Start.Col)
			}
			if s.End.Line > 0 {
				fmt.Fprintf(&builder, ",endLine=%d", s.End.Line)
				if s.End.Col > 0 {
					fmt.Fprintf(&builder, ",endCol=%d", s.End.Col)
				}
			}
		}
	}
	msg := message
	if len(edits) > 0 {
		msg += formatEditsSummary(edits)
	}
	msg = githubDataReplacer.Replace(msg)
	fmt.Fprintf(&builder, "%stitle=%s::%s", titlePrefix, check, msg)
	builder.WriteString("\n")
	_, err := fmt.Fprint(g.out, builder.String())
	return err
}

func (g *github) EmitCommitMessageFinding(ctx context.Context, check string, level engine.Level, message string, commitHash string, commitMessage string, s engine.Span, props map[string]string) error {
	var builder strings.Builder
	fmt.Fprintf(&builder, "::%s ", level)
	// GitHub Actions doesn't support commit message annotations directly in a way
	// that ties them to relations chains. Emit as a top-level finding with clarifying text.
	hashLen := min(len(commitHash), 8)
	msg := fmt.Sprintf("Commit %s", commitHash[:hashLen])
	if s.Start.Line > 0 {
		msg += fmt.Sprintf("(%d)", s.Start.Line)
	}
	msg += ": " + message
	fmt.Fprintf(&builder, "::title=%s::%s", check, msg)
	builder.WriteString("\n")
	_, err := fmt.Fprint(g.out, builder.String())
	return err
}

func (g *github) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	return errors.New("not implemented")
}

func (g *github) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, l engine.Level, err error) {
}

func (g *github) Print(ctx context.Context, check, file string, line int, message string) {
	// Use debug here instead of notice since the file/line reference comes from
	// starlark, which will likely not be in the delta or even in your source
	// tree for load()'ed packages. This means GitHub may not be able to
	// reference it anyway.
	if check != "" {
		fmt.Fprintf(g.out, "::debug::%s [%s:%d] %s\n", check, file, line, message)
	} else {
		fmt.Fprintf(g.out, "::debug::[%s:%d] %s\n", file, line, message)
	}
}

type interactive struct {
	out io.Writer
	// quiet suppresses the completion line for checks that passed.
	quiet bool
	// failLevel is the minimum level of findings that causes a check to fail.
	failLevel engine.Level
}

func (i *interactive) Close() error {
	return nil
}

func formatSpan(s engine.Span) string {
	if s.Start.Line <= 0 {
		return "whole file"
	}
	if s.Start.Col <= 0 {
		if s.End.Line > s.Start.Line {
			return fmt.Sprintf("lines %d-%d", s.Start.Line, s.End.Line)
		}
		return fmt.Sprintf("line %d", s.Start.Line)
	}
	endLine := s.End.Line
	if endLine <= 0 {
		endLine = s.Start.Line
	}
	if s.End.Col <= 0 {
		return fmt.Sprintf("%d:%d-%d:eol", s.Start.Line, s.Start.Col, endLine)
	}
	return fmt.Sprintf("%d:%d-%d:%d", s.Start.Line, s.Start.Col, endLine, s.End.Col)
}

func formatEditsSummary(edits []engine.Edit) string {
	if len(edits) == 0 {
		return ""
	}
	const maxShown = 5
	n := min(len(edits), maxShown)
	locs := make([]string, n)
	for idx := range n {
		locs[idx] = formatSpan(edits[idx].Span)
	}
	if len(edits) > maxShown {
		locs = append(locs, fmt.Sprintf("+%d more", len(edits)-maxShown))
	}
	noun := "edits"
	if len(edits) == 1 {
		noun = "edit"
	}
	return fmt.Sprintf(" (%d %s: %s)", len(edits), noun, strings.Join(locs, ", "))
}

func formatEditPreview(text string) string {
	const maxRunes = 80
	count := 0
	for i := range text {
		if count == maxRunes {
			return fmt.Sprintf("%q...", text[:i])
		}
		count++
	}
	return fmt.Sprintf("%q", text)
}

func extractSpanText(lines [][]byte, s engine.Span) (string, bool) {
	contentLines := lines
	if len(contentLines) > 0 && len(contentLines[len(contentLines)-1]) == 0 {
		contentLines = contentLines[:len(contentLines)-1]
	}
	if s.Start.Line <= 0 || s.Start.Line > len(contentLines) {
		return "", false
	}
	endLine := s.End.Line
	if endLine <= 0 {
		endLine = s.Start.Line
	}
	if endLine < s.Start.Line || endLine > len(contentLines) {
		return "", false
	}
	// Preserve the trailing newline on line-level and to-EOL spans when the
	// file had one after endLine, matching shac fix and SARIF.
	trailingNL := ""
	if (s.Start.Col <= 0 || s.End.Col <= 0) && endLine < len(lines) {
		trailingNL = "\n"
	}
	if s.Start.Col <= 0 {
		return string(bytes.Join(contentLines[s.Start.Line-1:endLine], []byte("\n"))) + trailingNL, true
	}
	first := contentLines[s.Start.Line-1]
	if s.Start.Col-1 > len(first) {
		return "", false
	}
	if s.Start.Line == endLine {
		if s.End.Col <= 0 {
			return string(first[s.Start.Col-1:]) + trailingNL, true
		}
		if s.End.Col < s.Start.Col || s.End.Col-1 > len(first) {
			return "", false
		}
		return string(first[s.Start.Col-1 : s.End.Col-1]), true
	}
	last := contentLines[endLine-1]
	if s.End.Col > 0 && s.End.Col-1 > len(last) {
		return "", false
	}
	var sb strings.Builder
	sb.Write(first[s.Start.Col-1:])
	for l := s.Start.Line; l < endLine-1; l++ {
		sb.WriteByte('\n')
		sb.Write(contentLines[l])
	}
	sb.WriteByte('\n')
	if s.End.Col <= 0 {
		sb.Write(last)
		sb.WriteString(trailingNL)
	} else {
		sb.Write(last[:s.End.Col-1])
	}
	return sb.String(), true
}

func overviewString(withColor bool, color ansiCode, check string, level engine.Level, message, root, file string, s engine.Span, replacements []string, props map[string]string) string {
	var builder strings.Builder
	if withColor {
		fmt.Fprintf(&builder, "%s[%s%s%s/%s%s%s] ", reset, fgHiCyan, check, reset, color, level, reset)
	} else {
		fmt.Fprintf(&builder, "[%s/%s] ", check, level)
	}
	if file != "" {
		builder.WriteString(file)
		if s.Start.Line > 0 {
			fmt.Fprintf(&builder, "(%d)", s.Start.Line)
		}
		builder.WriteString(": ")
	}
	builder.WriteString(message)
	// TODO(maruel): Do not drop replacements!
	if props != nil {
		// create a string for each property then sort them to keep this deterministic
		propStrs := make([]string, 0, len(props))
		for k, v := range props {
			propStrs = append(propStrs, fmt.Sprintf("%q:%v", k, v))
		}
		slices.Sort(propStrs)

		builder.WriteString(" properties: {")
		builder.WriteString(strings.Join(propStrs, ", "))
		builder.WriteString("}")
	}
	return builder.String()
}

func (i *interactive) EmitFinding(ctx context.Context, check string, level engine.Level, message, root, file string, s engine.Span, replacements []string, edits []engine.Edit, props map[string]string) error {
	c := levelColor[level]
	_, err := fmt.Fprintln(i.out, overviewString(true, c, check, level, message, root, file, s, replacements, props))
	if err != nil {
		return err
	}
	showEdits := len(edits) > 0 && !(len(edits) == 1 && edits[0].Span.Start.Line <= 0)
	// If there is no file or start line (and no edits to preview), fast exit.
	if (file == "" || s.Start.Line <= 0) && !showEdits {
		return nil
	}
	// Emit the line and a bit of context in interactive mode.
	var lines [][]byte
	if file != "" {
		b, readErr := os.ReadFile(filepath.Join(root, file))
		if readErr != nil {
			if len(edits) == 0 || !errors.Is(readErr, fs.ErrNotExist) {
				return readErr
			}
		} else {
			lines = bytes.Split(b, []byte("\n"))
		}
	}
	if lines != nil && s.Start.Line > 0 {
		if err = i.printHighlightedLines(lines, s, c); err != nil {
			return err
		}
	}
	if showEdits {
		return i.printEdits(lines, edits)
	}
	return nil
}

func (i *interactive) printEdits(lines [][]byte, edits []engine.Edit) error {
	if len(edits) == 1 && edits[0].Span.Start.Line <= 0 {
		return nil
	}
	const maxShown = 5
	shown := edits
	if len(shown) > maxShown {
		shown = shown[:maxShown]
	}
	for _, ed := range shown {
		loc := formatSpan(ed.Span)
		isInsertion := ed.Span.Start.Line > 0 &&
			ed.Span.Start.Col > 0 &&
			ed.Span.End.Col == ed.Span.Start.Col &&
			(ed.Span.End.Line == 0 || ed.Span.End.Line == ed.Span.Start.Line)
		var err error
		if ed.Span.Start.Line <= 0 {
			_, err = fmt.Fprintf(i.out, "  edit (%s)\n", loc)
		} else if isInsertion {
			_, err = fmt.Fprintf(i.out, "  edit (%s): insert %s\n", loc, formatEditPreview(ed.Replacement))
		} else if old, ok := extractSpanText(lines, ed.Span); ok {
			if ed.Replacement == "" {
				_, err = fmt.Fprintf(i.out, "  edit (%s): delete %s\n", loc, formatEditPreview(old))
			} else {
				_, err = fmt.Fprintf(i.out, "  edit (%s): %s -> %s\n", loc, formatEditPreview(old), formatEditPreview(ed.Replacement))
			}
		} else {
			_, err = fmt.Fprintf(i.out, "  edit (%s): %s\n", loc, formatEditPreview(ed.Replacement))
		}
		if err != nil {
			return err
		}
	}
	if len(edits) > maxShown {
		_, err := fmt.Fprintf(i.out, "  ... (+%d more)\n", len(edits)-maxShown)
		return err
	}
	return nil
}

func (i *interactive) printHighlightedLines(lines [][]byte, s engine.Span, c ansiCode) error {
	end := max(s.End.Line, s.Start.Line)
	if s.Start.Line <= 0 || s.Start.Line >= len(lines) {
		// Consider raising an alert so the check can be fixed.
		return nil
	}
	fmt.Fprintf(i.out, "\n")
	for l := s.Start.Line - 2; l <= end && l < len(lines); l++ {
		if l < 0 {
			continue
		}
		if l == s.Start.Line-1 {
			// First highlighted line.
			if s.Start.Col > 0 {
				// Clamp start/end columns to avoid slice panics on misaligned spans.
				sc := min(s.Start.Col, len(lines[l])+1)
				if s.End.Line == s.Start.Line && s.End.Col > 0 {
					ec := max(min(s.End.Col, len(lines[l])+1), sc)
					// Intra-line highlight.
					fmt.Fprintf(i.out, "  %s%s%s%s%s\n", lines[l][:sc-1], c, lines[l][sc-1:ec-1], reset, lines[l][ec-1:])
				} else {
					fmt.Fprintf(i.out, "  %s%s%s%s\n", lines[l][:sc-1], c, lines[l][sc-1:], reset)
				}
			} else {
				fmt.Fprintf(i.out, "  %s%s%s\n", c, lines[l], reset)
			}
		} else if l > s.Start.Line-1 && l < end-1 {
			// Middle lines.
			fmt.Fprintf(i.out, "  %s%s%s\n", c, lines[l], reset)
		} else if l >= s.Start.Line && l == end-1 {
			// Last highlighted line.
			if s.End.Col > 0 {
				// Silently ignore when the ending offset is misaligned. It's easy to get wrong.
				// Consider raising an alert so the check can be fixed.
				ec := min(s.End.Col, len(lines[l])+1)
				fmt.Fprintf(i.out, "  %s%s%s%s\n", c, lines[l][:ec-1], reset, lines[l][ec-1:])
			} else {
				fmt.Fprintf(i.out, "  %s%s%s\n", c, lines[l], reset)
			}
		} else {
			fmt.Fprintf(i.out, "  %s\n", lines[l])
		}
	}
	_, err := fmt.Fprintf(i.out, "\n")
	return err
}

func (i *interactive) EmitCommitMessageFinding(ctx context.Context, check string, level engine.Level, message string, commitHash string, commitMessage string, s engine.Span, props map[string]string) error {
	c := levelColor[level]
	// Use "Commit <hash>" as the file name to reuse standard formatting.
	hashLen := min(len(commitHash), 8)
	_, err := fmt.Fprintln(i.out, overviewString(true, c, check, level, message, "", "Commit "+commitHash[:hashLen], s, nil, props))
	if err != nil {
		return err
	}
	if s.Start.Line <= 0 {
		return nil
	}
	lines := bytes.Split([]byte(commitMessage), []byte("\n"))
	return i.printHighlightedLines(lines, s, c)
}

func (i *interactive) EmitArtifact(ctx context.Context, root, check, file string, content []byte) error {
	return errors.New("not implemented")
}

func (i *interactive) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level engine.Level, err error) {
	success := isSuccess(level, i.failLevel, err)
	if i.quiet && success {
		return
	}
	if err != nil {
		level = engine.Error
	}
	c := levelColor[level]
	l := string(level)
	if success {
		l = "success"
	}
	if err != nil {
		fmt.Fprintf(i.out, "%s- %s%s%s (%s in %s): %s\n", reset, c, check, reset, l, d.Round(time.Millisecond), err)
	} else {
		fmt.Fprintf(i.out, "%s- %s%s%s (%s in %s)\n", reset, c, check, reset, l, d.Round(time.Millisecond))
	}
}

func (i *interactive) Print(ctx context.Context, check, file string, line int, message string) {
	if check != "" {
		fmt.Fprintf(i.out, "%s- %s%s %s[%s%s:%d%s] %s%s%s\n", reset, fgYellow, check, reset, fgHiBlue, file, line, reset, bold, message, reset)
	} else {
		fmt.Fprintf(i.out, "%s[%s%s:%d%s] %s%s%s\n", reset, fgHiBlue, file, line, reset, bold, message, reset)
	}
}

var levelColor = map[engine.Level]ansiCode{
	engine.Notice:  fgGreen,
	engine.Warning: fgYellow,
	engine.Error:   fgRed,
	engine.Nothing: fgGreen,
}
