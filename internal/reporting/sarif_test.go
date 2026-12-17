// Copyright 2025 The Shac Authors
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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
	"go.fuchsia.dev/shac-project/shac/internal/sarif"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/testing/protocmp"
)

func TestReplacementsForDiff(t *testing.T) {
	a := strings.Split("ABCDEFGHIJLKMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", "")
	for i := range a {
		a[i] += "\n"
	}

	// Copy the original and make some modifications. Modifications are in
	// reverse order so that the line numbers here correspond (with an offset of
	// one) to the line numbers in the expected data.
	b := slices.Clone(a)

	var want []*sarif.Replacement

	// Add a new line at the end without a trailing new line.
	b = append(b, "9")
	want = append(want, &sarif.Replacement{
		DeletedRegion: &sarif.Region{
			StartLine:   53,
			EndLine:     53,
			StartColumn: 1,
			EndColumn:   1,
		},
		InsertedContent: &sarif.ArtifactContent{
			Text: "9",
		},
	})

	// Replace one line with multiple lines.
	b = slices.Replace(b, 30, 31, "2\n", "3\n", "4\n", "5\n", "6\n")
	want = append(want, &sarif.Replacement{
		DeletedRegion: &sarif.Region{
			StartLine: 31,
			EndLine:   31,
		},
		InsertedContent: &sarif.ArtifactContent{
			Text: "2\n3\n4\n5\n6\n",
		},
	})

	// Insert a blank line.
	b = slices.Insert(b, 24, "\n")
	want = append(want, &sarif.Replacement{
		DeletedRegion: &sarif.Region{
			StartLine: 25,
			EndLine:   25,
		},
		InsertedContent: &sarif.ArtifactContent{
			Text: "\nY\n",
		},
	})

	// Delete a few elements.
	b = slices.Delete(b, 13, 18)
	want = append(want, &sarif.Replacement{
		DeletedRegion: &sarif.Region{
			StartLine: 14,
			EndLine:   18,
		},
		InsertedContent: &sarif.ArtifactContent{
			Text: "",
		},
	})

	// Change a single line.
	b[3] = "1\n"
	want = append(want, &sarif.Replacement{
		DeletedRegion: &sarif.Region{
			StartLine: 4,
			EndLine:   4,
		},
		InsertedContent: &sarif.ArtifactContent{
			Text: "1\n",
		},
	})

	slices.Reverse(want)
	got := replacementsForDiff(a, b)

	if d := cmp.Diff(want, got, protocmp.Transform()); d != "" {
		t.Errorf("Wrong parsed diff (-want +got):\n%s", d)
	}
}

type mockBacktraceableError struct {
	msg   string
	trace string
}

func (m mockBacktraceableError) Error() string     { return m.msg }
func (m mockBacktraceableError) Backtrace() string { return m.trace }

func TestSarifReportCheckCompletedException(t *testing.T) {
	sr := &SarifReport{}
	ctx := t.Context()
	start := time.Now()

	err := mockBacktraceableError{
		msg:   "fail: something crashed",
		trace: "Traceback:\n  file.star:10\nfail: something crashed",
	}

	sr.CheckCompleted(ctx, "my-check", start, time.Second, engine.Error, err)

	if len(sr.resultsByCheck["my-check"]) != 1 {
		t.Fatalf("expected 1 result, got %d", len(sr.resultsByCheck["my-check"]))
	}

	res := sr.resultsByCheck["my-check"][0]
	if res.Level != sarif.Error {
		t.Errorf("expected level %s, got %s", sarif.Error, res.Level)
	}
	want := err.msg + "\n\n" + err.trace
	if res.Message.Text != want {
		t.Errorf("expected message text %q, got %q", want, res.Message.Text)
	}

	// Test regular error without backtrace.
	err2 := errors.New("regular error")
	sr.CheckCompleted(ctx, "my-check2", start, time.Second, engine.Error, err2)

	res2 := sr.resultsByCheck["my-check2"][0]
	if res2.Message.Text != "regular error" {
		t.Errorf("expected message text %q, got %q", "regular error", res2.Message.Text)
	}
}

func TestSarifReportMultibyteColumns(t *testing.T) {
	t.Parallel()

	// Each emoji is 4 bytes in UTF-8 and 2 UTF-16 code units (a surrogate
	// pair).
	const fileContent = "hi 🚨 there\n🚨🔥 x\n"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "foo.md"), []byte(fileContent), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		// If set, the finding is emitted on this commit message rather than on
		// fileContent.
		commitMessage string
		span          engine.Span
		want          *sarif.Region
	}{
		{
			// "🚨" starts after the 3 ASCII bytes of "hi ".
			name: "emoji",
			span: engine.Span{
				Start: engine.Cursor{Line: 1, Col: 4},
				End:   engine.Cursor{Line: 1, Col: 8},
			},
			want: &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 4, EndColumn: 6},
		},
		{
			// "🔥" starts after "🚨", which is 4 bytes but 2 UTF-16 code units.
			name: "emoji after another emoji",
			span: engine.Span{
				Start: engine.Cursor{Line: 2, Col: 5},
				End:   engine.Cursor{Line: 2, Col: 9},
			},
			want: &sarif.Region{StartLine: 2, EndLine: 2, StartColumn: 3, EndColumn: 5},
		},
		{
			// "x" starts after "🚨🔥 ", which is 9 bytes but 5 UTF-16 code units.
			name: "ASCII after emojis",
			span: engine.Span{
				Start: engine.Cursor{Line: 2, Col: 10},
				End:   engine.Cursor{Line: 2, Col: 11},
			},
			want: &sarif.Region{StartLine: 2, EndLine: 2, StartColumn: 6, EndColumn: 7},
		},
		{
			// "x" starts after "Body 🚨 ", which is 10 bytes but 8 UTF-16 code
			// units.
			name:          "commit message",
			commitMessage: "Subject\n\nBody 🚨 x\n",
			span: engine.Span{
				Start: engine.Cursor{Line: 3, Col: 11},
				End:   engine.Cursor{Line: 3, Col: 12},
			},
			want: &sarif.Region{StartLine: 3, EndLine: 3, StartColumn: 9, EndColumn: 10},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var buf bytes.Buffer
			sr := &SarifReport{Out: &buf}
			if tc.commitMessage != "" {
				if err := sr.EmitCommitMessageFinding(ctx, "my-check", engine.Warning, "msg", "deadbeef", tc.commitMessage, tc.span, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := sr.EmitFinding(ctx, "my-check", engine.Warning, "msg", root, "foo.md", tc.span, []string{"!"}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := sr.Close(); err != nil {
				t.Fatal(err)
			}

			var doc sarif.Document
			if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			got := doc.Runs[0].Results[0]
			if d := cmp.Diff(tc.want, got.Locations[0].PhysicalLocation.Region, protocmp.Transform()); d != "" {
				t.Errorf("location region diff (-want +got):\n%s", d)
			}
			for _, fix := range got.Fixes {
				if d := cmp.Diff(tc.want, fix.ArtifactChanges[0].Replacements[0].DeletedRegion, protocmp.Transform()); d != "" {
					t.Errorf("fix region diff (-want +got):\n%s", d)
				}
			}
		})
	}
}

func TestSarifReportMultiEdit(t *testing.T) {
	t.Parallel()

	t.Run("multiple edits with UTF-16 columns and insertion", func(t *testing.T) {
		t.Parallel()
		// Line 1: "hi " (3 bytes/UTF-16) + "🚨" (4 bytes, 2 UTF-16) + " there"
		//   byte 8 == UTF-16 6 (right after 🚨); byte 9 == UTF-16 7 ("there").
		// Line 2: "🚨" (4 bytes, 2 UTF-16) + "🔥" (4 bytes, 2 UTF-16) + " x"
		//   byte 5 == UTF-16 3 (start of 🔥); byte 10 == UTF-16 6 ("x"); byte 11 == UTF-16 7.
		const fileContent = "hi 🚨 there\n🚨🔥 x\nplain line\n"
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "foo.md"), []byte(fileContent), 0o600); err != nil {
			t.Fatal(err)
		}

		// Primary span matches one of the edit spans to verify distinct
		// *sarif.Region pointers are never double-converted.
		primarySpan := engine.Span{
			Start: engine.Cursor{Line: 2, Col: 10},
			End:   engine.Cursor{Line: 2, Col: 11},
		}
		edits := []engine.Edit{
			{
				// Zero-length insertion after emoji on line 1.
				Span: engine.Span{
					Start: engine.Cursor{Line: 1, Col: 8},
					End:   engine.Cursor{Line: 1, Col: 8},
				},
				Replacement: "!",
			},
			{
				// Multi-line edit across two emoji lines.
				Span: engine.Span{
					Start: engine.Cursor{Line: 1, Col: 9},
					End:   engine.Cursor{Line: 2, Col: 5},
				},
				Replacement: "world\n",
			},
			{
				// Same span as primarySpan.
				Span:        primarySpan,
				Replacement: "y",
			},
			{
				// Whole-line edit (no columns).
				Span:        engine.Span{Start: engine.Cursor{Line: 3}},
				Replacement: "updated\n",
			},
		}

		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		if err := sr.EmitFinding(t.Context(), "my-check", engine.Error, "multi-edit fix", root, "foo.md", primarySpan, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}

		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		got := doc.Runs[0].Results[0]
		wantLoc := &sarif.Region{StartLine: 2, EndLine: 2, StartColumn: 6, EndColumn: 7}
		if d := cmp.Diff(wantLoc, got.Locations[0].PhysicalLocation.Region, protocmp.Transform()); d != "" {
			t.Errorf("location region diff (-want +got):\n%s", d)
		}
		wantFixes := []*sarif.Fix{
			{
				ArtifactChanges: []*sarif.ArtifactChange{
					{
						ArtifactLocation: &sarif.ArtifactLocation{Uri: "foo.md"},
						Replacements: []*sarif.Replacement{
							{
								DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 4, EndColumn: 6},
								InsertedContent: &sarif.ArtifactContent{Text: "🚨!"},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 2, StartColumn: 7, EndColumn: 3},
								InsertedContent: &sarif.ArtifactContent{Text: "world\n"},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 2, EndLine: 2, StartColumn: 6, EndColumn: 7},
								InsertedContent: &sarif.ArtifactContent{Text: "y"},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 3},
								InsertedContent: &sarif.ArtifactContent{Text: "updated\n"},
							},
						},
					},
				},
			},
		}
		if d := cmp.Diff(wantFixes, got.Fixes, protocmp.Transform()); d != "" {
			t.Errorf("fixes diff (-want +got):\n%s", d)
		}
	})

	t.Run("whole-file edit is split while keeping finding location", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.h"), []byte("a\nb\nc\nd\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		primarySpan := engine.Span{Start: engine.Cursor{Line: 1}}
		edits := []engine.Edit{{Replacement: "a\nB\nc\nD\n"}}
		if err := sr.EmitFinding(t.Context(), "guards", engine.Warning, "bad guard", root, "a.h", primarySpan, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}

		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		got := doc.Runs[0].Results[0]
		if d := cmp.Diff(&sarif.Region{StartLine: 1}, got.Locations[0].PhysicalLocation.Region, protocmp.Transform()); d != "" {
			t.Errorf("location region diff (-want +got):\n%s", d)
		}
		wantFixes := []*sarif.Fix{
			{
				ArtifactChanges: []*sarif.ArtifactChange{
					{
						ArtifactLocation: &sarif.ArtifactLocation{Uri: "a.h"},
						Replacements: []*sarif.Replacement{
							{
								DeletedRegion:   &sarif.Region{StartLine: 2, EndLine: 2},
								InsertedContent: &sarif.ArtifactContent{Text: "B\n"},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 4, EndLine: 4},
								InsertedContent: &sarif.ArtifactContent{Text: "D\n"},
							},
						},
					},
				},
			},
		}
		if d := cmp.Diff(wantFixes, got.Fixes, protocmp.Transform()); d != "" {
			t.Errorf("fixes diff (-want +got):\n%s", d)
		}
	})

	t.Run("whole-file edit fallback when file missing", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		edits := []engine.Edit{{Replacement: "new\n"}}
		if err := sr.EmitFinding(t.Context(), "guards", engine.Warning, "bad guard", root, "missing.h", engine.Span{}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}

		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		wantFixes := []*sarif.Fix{
			{
				ArtifactChanges: []*sarif.ArtifactChange{
					{
						ArtifactLocation: &sarif.ArtifactLocation{Uri: "missing.h"},
						Replacements: []*sarif.Replacement{
							{
								DeletedRegion:   &sarif.Region{},
								InsertedContent: &sarif.ArtifactContent{Text: "new\n"},
							},
						},
					},
				},
			},
		}
		if d := cmp.Diff(wantFixes, doc.Runs[0].Results[0].Fixes, protocmp.Transform()); d != "" {
			t.Errorf("fixes diff (-want +got):\n%s", d)
		}
	})

	t.Run("no-op whole-file edit omits empty Fix", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "same.h"), []byte("a\nb\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		edits := []engine.Edit{{Replacement: "a\nb\n"}}
		if err := sr.EmitFinding(t.Context(), "guards", engine.Warning, "unchanged", root, "same.h", engine.Span{Start: engine.Cursor{Line: 1}}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}
		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if got := doc.Runs[0].Results[0].Fixes; len(got) != 0 {
			t.Errorf("expected no Fixes for no-op whole-file edit, got %+v", got)
		}
	})

	t.Run("col=1 pure insertion expands to whole line when standalone, or one rune on shared line", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "foo.cc"), []byte("#include <string>\nvoid f(std::string s) {\n  use(s);\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		edits := []engine.Edit{
			// Standalone col=1 insertion on line 1 -> expanded to full line 1.
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}},
				Replacement: "#include <utility>\n",
			},
			// Col=1 insertion on line 3 shared with another edit on line 3 -> expanded right by one rune.
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 3, Col: 1}, End: engine.Cursor{Line: 3, Col: 1}},
				Replacement: "  ",
			},
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 3, Col: 7}, End: engine.Cursor{Line: 3, Col: 8}},
				Replacement: "std::move(s)",
			},
			// EOF insertion after trailing newline (line 5) -> kept as 5:1-5:1.
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 5, Col: 1}, End: engine.Cursor{Line: 5, Col: 1}},
				Replacement: "// end\n",
			},
		}
		if err := sr.EmitFinding(t.Context(), "tidy", engine.Error, "move", root, "foo.cc", engine.Span{Start: engine.Cursor{Line: 3}}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}
		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		wantFixes := []*sarif.Fix{
			{
				ArtifactChanges: []*sarif.ArtifactChange{
					{
						ArtifactLocation: &sarif.ArtifactLocation{Uri: "foo.cc"},
						Replacements: []*sarif.Replacement{
							{
								DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1},
								InsertedContent: &sarif.ArtifactContent{Text: "#include <utility>\n#include <string>\n"},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 3, EndLine: 3, StartColumn: 1, EndColumn: 2},
								InsertedContent: &sarif.ArtifactContent{Text: "   "},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 3, EndLine: 3, StartColumn: 7, EndColumn: 8},
								InsertedContent: &sarif.ArtifactContent{Text: "std::move(s)"},
							},
							{
								DeletedRegion:   &sarif.Region{StartLine: 5, EndLine: 5, StartColumn: 1, EndColumn: 1},
								InsertedContent: &sarif.ArtifactContent{Text: "// end\n"},
							},
						},
					},
				},
			},
		}
		if d := cmp.Diff(wantFixes, doc.Runs[0].Results[0].Fixes, protocmp.Transform()); d != "" {
			t.Errorf("fixes diff (-want +got):\n%s", d)
		}
	})

	t.Run("col=1 insertion with multiline edit, no trailing newline, or missing file", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("one\ntwo"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		// Multiline edit ends at 2:1, before the first byte of line 2, so the
		// col=1 insertion on line 2 can still expand to the whole line.
		mlEdits := []engine.Edit{
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 2, Col: 1}},
				Replacement: "ONE\n",
			},
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 2, Col: 1}, End: engine.Cursor{Line: 2, Col: 1}},
				Replacement: "pre:",
			},
		}
		if err := sr.EmitFinding(t.Context(), "c1", engine.Warning, "m", root, "a.txt", engine.Span{}, nil, mlEdits, nil); err != nil {
			t.Fatal(err)
		}
		// Standalone col=1 insertion on last line without trailing newline expands cleanly.
		noNLEdits := []engine.Edit{
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 2, Col: 1}, End: engine.Cursor{Line: 2, Col: 1}},
				Replacement: "mid\n",
			},
		}
		if err := sr.EmitFinding(t.Context(), "c2", engine.Warning, "m", root, "a.txt", engine.Span{}, nil, noNLEdits, nil); err != nil {
			t.Fatal(err)
		}
		// Missing file leaves col=1 insertion unexpanded.
		missingEdits := []engine.Edit{
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}},
				Replacement: "hdr\n",
			},
		}
		if err := sr.EmitFinding(t.Context(), "c3", engine.Warning, "m", root, "missing.txt", engine.Span{}, nil, missingEdits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}
		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		gotC1 := doc.Runs[0].Results[0].Fixes[0].ArtifactChanges[0].Replacements[1]
		wantC1 := &sarif.Replacement{
			DeletedRegion:   &sarif.Region{StartLine: 2, EndLine: 2},
			InsertedContent: &sarif.ArtifactContent{Text: "pre:two"},
		}
		if d := cmp.Diff(wantC1, gotC1, protocmp.Transform()); d != "" {
			t.Errorf("c1 diff (-want +got):\n%s", d)
		}
		gotC2 := doc.Runs[1].Results[0].Fixes[0].ArtifactChanges[0].Replacements[0]
		wantC2 := &sarif.Replacement{
			DeletedRegion:   &sarif.Region{StartLine: 2, EndLine: 2},
			InsertedContent: &sarif.ArtifactContent{Text: "mid\ntwo"},
		}
		if d := cmp.Diff(wantC2, gotC2, protocmp.Transform()); d != "" {
			t.Errorf("c2 diff (-want +got):\n%s", d)
		}
		gotC3 := doc.Runs[2].Results[0].Fixes[0].ArtifactChanges[0].Replacements[0]
		wantC3 := &sarif.Replacement{
			DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 1, EndColumn: 1},
			InsertedContent: &sarif.ArtifactContent{Text: "hdr\n"},
		}
		if d := cmp.Diff(wantC3, gotC3, protocmp.Transform()); d != "" {
			t.Errorf("c3 diff (-want +got):\n%s", d)
		}
	})

	t.Run("col=1 insertion not expanded when target line has invalid UTF-8", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "binary.txt"), []byte("\xff\xfe\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		edits := []engine.Edit{
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}},
				Replacement: "hdr\n",
			},
		}
		if err := sr.EmitFinding(t.Context(), "c", engine.Warning, "m", root, "binary.txt", engine.Span{}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatalf("Close() failed on invalid UTF-8 target line: %v", err)
		}
		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		got := doc.Runs[0].Results[0].Fixes[0].ArtifactChanges[0].Replacements[0]
		want := &sarif.Replacement{
			DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 1, EndColumn: 1},
			InsertedContent: &sarif.ArtifactContent{Text: "hdr\n"},
		}
		if d := cmp.Diff(want, got, protocmp.Transform()); d != "" {
			t.Errorf("replacement diff (-want +got):\n%s", d)
		}
	})

	t.Run("mid-line and adjacent zero-length insertions", func(t *testing.T) {
		t.Parallel()
		// Lines 8 and 10 are empty.
		const content = "      int x);\nab\r\nabcd\nab\nabc\nabc\n🚨\n\nx\n\n"
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "foo.cc"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		tests := []struct {
			name  string
			edits []engine.Edit
			want  []*sarif.Replacement
		}{
			{
				name: "mid-line expands left",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 1, Col: 13}, End: engine.Cursor{Line: 1, Col: 13}},
						Replacement: " override",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 12, EndColumn: 13},
						InsertedContent: &sarif.ArtifactContent{Text: ") override"},
					},
				},
			},
			{
				name: "before CRLF expands left",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 2, Col: 3}, End: engine.Cursor{Line: 2, Col: 3}},
						Replacement: "!",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 2, EndLine: 2, StartColumn: 2, EndColumn: 3},
						InsertedContent: &sarif.ArtifactContent{Text: "b!"},
					},
				},
			},
			{
				name: "left blocked falls back to right",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 3, Col: 1}, End: engine.Cursor{Line: 3, Col: 3}},
						Replacement: "X",
					},
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 3, Col: 3}, End: engine.Cursor{Line: 3, Col: 3}},
						Replacement: "Y",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 3, EndLine: 3, StartColumn: 1, EndColumn: 3},
						InsertedContent: &sarif.ArtifactContent{Text: "X"},
					},
					{
						DeletedRegion:   &sarif.Region{StartLine: 3, EndLine: 3, StartColumn: 3, EndColumn: 4},
						InsertedContent: &sarif.ArtifactContent{Text: "Yc"},
					},
				},
			},
			{
				name: "unsorted adjacent insertions stay disjoint",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 4, Col: 2}, End: engine.Cursor{Line: 4, Col: 2}},
						Replacement: "Y",
					},
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 4, Col: 1}, End: engine.Cursor{Line: 4, Col: 1}},
						Replacement: "X",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 4, EndLine: 4, StartColumn: 2, EndColumn: 3},
						InsertedContent: &sarif.ArtifactContent{Text: "Yb"},
					},
					{
						DeletedRegion:   &sarif.Region{StartLine: 4, EndLine: 4, StartColumn: 1, EndColumn: 2},
						InsertedContent: &sarif.ArtifactContent{Text: "Xa"},
					},
				},
			},
			{
				name: "blocked on both sides stays unexpanded",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 5, Col: 1}, End: engine.Cursor{Line: 5, Col: 2}},
						Replacement: "A",
					},
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 5, Col: 2}, End: engine.Cursor{Line: 5, Col: 2}},
						Replacement: "B",
					},
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 5, Col: 2}, End: engine.Cursor{Line: 5, Col: 3}},
						Replacement: "C",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 5, EndLine: 5, StartColumn: 1, EndColumn: 2},
						InsertedContent: &sarif.ArtifactContent{Text: "A"},
					},
					{
						DeletedRegion:   &sarif.Region{StartLine: 5, EndLine: 5, StartColumn: 2, EndColumn: 2},
						InsertedContent: &sarif.ArtifactContent{Text: "B"},
					},
					{
						DeletedRegion:   &sarif.Region{StartLine: 5, EndLine: 5, StartColumn: 2, EndColumn: 3},
						InsertedContent: &sarif.ArtifactContent{Text: "C"},
					},
				},
			},
			{
				name: "col=1 blocked on right stays unexpanded",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 6, Col: 1}, End: engine.Cursor{Line: 6, Col: 1}},
						Replacement: "A",
					},
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 6, Col: 1}, End: engine.Cursor{Line: 6, Col: 3}},
						Replacement: "B",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 6, EndLine: 6, StartColumn: 1, EndColumn: 1},
						InsertedContent: &sarif.ArtifactContent{Text: "A"},
					},
					{
						DeletedRegion:   &sarif.Region{StartLine: 6, EndLine: 6, StartColumn: 1, EndColumn: 3},
						InsertedContent: &sarif.ArtifactContent{Text: "B"},
					},
				},
			},
			{
				name: "mid-rune byte offset stays unexpanded",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 7, Col: 2}, End: engine.Cursor{Line: 7, Col: 2}},
						Replacement: "!",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 7, EndLine: 7, StartColumn: 2, EndColumn: 2},
						InsertedContent: &sarif.ArtifactContent{Text: "!"},
					},
				},
			},
			{
				name: "standalone on empty line expands to whole line",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 8, Col: 1}, End: engine.Cursor{Line: 8, Col: 1}},
						Replacement: "new",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 8, EndLine: 8},
						InsertedContent: &sarif.ArtifactContent{Text: "new\n"},
					},
				},
			},
			{
				name: "empty line after multiline edit expands to whole line",
				edits: []engine.Edit{
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 9, Col: 1}, End: engine.Cursor{Line: 10, Col: 1}},
						Replacement: "X\n",
					},
					{
						Span:        engine.Span{Start: engine.Cursor{Line: 10, Col: 1}, End: engine.Cursor{Line: 10, Col: 1}},
						Replacement: "new",
					},
				},
				want: []*sarif.Replacement{
					{
						DeletedRegion:   &sarif.Region{StartLine: 9, EndLine: 10, StartColumn: 1, EndColumn: 1},
						InsertedContent: &sarif.ArtifactContent{Text: "X\n"},
					},
					{
						DeletedRegion:   &sarif.Region{StartLine: 10, EndLine: 10},
						InsertedContent: &sarif.ArtifactContent{Text: "new\n"},
					},
				},
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var buf bytes.Buffer
				sr := &SarifReport{Out: &buf}
				if err := sr.EmitFinding(t.Context(), "my-check", engine.Error, "msg", root, "foo.cc", engine.Span{Start: tc.edits[0].Span.Start}, nil, tc.edits, nil); err != nil {
					t.Fatal(err)
				}
				if err := sr.Close(); err != nil {
					t.Fatal(err)
				}
				var doc sarif.Document
				if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				got := doc.Runs[0].Results[0].Fixes[0].ArtifactChanges[0].Replacements
				if d := cmp.Diff(tc.want, got, protocmp.Transform()); d != "" {
					t.Errorf("replacements diff (-want +got):\n%s", d)
				}
			})
		}
	})

	t.Run("zero-length insertion in replacements preserves finding location", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "foo.md"), []byte("hi 🚨\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		sr := &SarifReport{Out: &buf}
		span := engine.Span{
			Start: engine.Cursor{Line: 1, Col: 8},
			End:   engine.Cursor{Line: 1, Col: 8},
		}
		if err := sr.EmitFinding(t.Context(), "my-check", engine.Warning, "msg", root, "foo.md", span, []string{"!", "?"}, nil, nil); err != nil {
			t.Fatal(err)
		}
		col1Span := engine.Span{
			Start: engine.Cursor{Line: 1, Col: 1},
			End:   engine.Cursor{Line: 1, Col: 1},
		}
		if err := sr.EmitFinding(t.Context(), "my-check2", engine.Warning, "msg", root, "foo.md", col1Span, []string{"# "}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := sr.Close(); err != nil {
			t.Fatal(err)
		}
		var doc sarif.Document
		if err := protojson.Unmarshal(buf.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		res := doc.Runs[0].Results[0]
		wantLoc := &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 6, EndColumn: 6}
		if d := cmp.Diff(wantLoc, res.Locations[0].PhysicalLocation.Region, protocmp.Transform()); d != "" {
			t.Errorf("location diff (-want +got):\n%s", d)
		}
		wantFixes := []*sarif.Fix{
			{
				ArtifactChanges: []*sarif.ArtifactChange{
					{
						ArtifactLocation: &sarif.ArtifactLocation{Uri: "foo.md"},
						Replacements: []*sarif.Replacement{
							{
								DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 4, EndColumn: 6},
								InsertedContent: &sarif.ArtifactContent{Text: "🚨!"},
							},
						},
					},
				},
			},
			{
				ArtifactChanges: []*sarif.ArtifactChange{
					{
						ArtifactLocation: &sarif.ArtifactLocation{Uri: "foo.md"},
						Replacements: []*sarif.Replacement{
							{
								DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 4, EndColumn: 6},
								InsertedContent: &sarif.ArtifactContent{Text: "🚨?"},
							},
						},
					},
				},
			},
		}
		if d := cmp.Diff(wantFixes, res.Fixes, protocmp.Transform()); d != "" {
			t.Errorf("fixes diff (-want +got):\n%s", d)
		}

		col1Res := doc.Runs[1].Results[0]
		wantCol1Loc := &sarif.Region{StartLine: 1, EndLine: 1, StartColumn: 1, EndColumn: 1}
		if d := cmp.Diff(wantCol1Loc, col1Res.Locations[0].PhysicalLocation.Region, protocmp.Transform()); d != "" {
			t.Errorf("col=1 location diff (-want +got):\n%s", d)
		}
		wantCol1Repl := &sarif.Replacement{
			DeletedRegion:   &sarif.Region{StartLine: 1, EndLine: 1},
			InsertedContent: &sarif.ArtifactContent{Text: "# hi 🚨\n"},
		}
		if d := cmp.Diff(wantCol1Repl, col1Res.Fixes[0].ArtifactChanges[0].Replacements[0], protocmp.Transform()); d != "" {
			t.Errorf("col=1 replacement diff (-want +got):\n%s", d)
		}
	})

	t.Run("unexpected read error fails the finding", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		// Reading a directory fails with something other than fs.ErrNotExist.
		if err := os.Mkdir(filepath.Join(root, "dir"), 0o700); err != nil {
			t.Fatal(err)
		}
		sr := &SarifReport{}
		edits := []engine.Edit{
			{
				Span:        engine.Span{Start: engine.Cursor{Line: 1, Col: 2}, End: engine.Cursor{Line: 1, Col: 2}},
				Replacement: "!",
			},
		}
		if err := sr.EmitFinding(t.Context(), "my-check", engine.Warning, "msg", root, "dir", engine.Span{}, nil, edits, nil); err == nil {
			t.Error("EmitFinding() on an unreadable file succeeded, want error")
		}
	})
}
