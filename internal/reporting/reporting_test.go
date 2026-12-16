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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/mattn/go-colorable"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
	"go.fuchsia.dev/shac-project/shac/internal/sarif"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestGet(t *testing.T) {
	for _, quiet := range []bool{false, true} {
		r, err := Get(t.Context(), quiet, engine.Error)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBasic(t *testing.T) {
	buf := bytes.Buffer{}
	r := basic{out: &buf}
	ctx := t.Context()
	// No context.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message1", "", "", engine.Span{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Only a file.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message2", "", "testdata/file.txt", engine.Span{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// File and line number. More than this is ignored.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message3", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	p := map[string]string{
		"str1": "foo",
		"str2": "bar",
	}
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message4", "", "", engine.Span{}, nil, nil, p); err != nil {
		t.Fatal(err)
	}
	if err := r.EmitArtifact(ctx, "mycheck", "", "testdata/file.txt", []byte("content")); err == nil {
		t.Fatal("expected failure")
	}
	start := time.Now()
	r.CheckCompleted(ctx, "mycheck", start, time.Millisecond, engine.Notice, nil)
	r.CheckCompleted(ctx, "badcheck", start, time.Millisecond, engine.Notice, errors.New("bad"))
	r.Print(ctx, "", "src.star", 12, "debugmsg")
	r.Print(ctx, "mycheck", "src.star", 12, "debugmsg")
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "[mycheck/notice] message1\n" +
		"[mycheck/notice] testdata/file.txt: message2\n" +
		"[mycheck/notice] testdata/file.txt(10): message3\n" +
		`[mycheck/notice] message4 properties: {"str1":foo, "str2":bar}` + "\n" +
		"- mycheck (success in 1ms)\n" +
		"- badcheck (error in 1ms): bad\n" +
		"[src.star:12] debugmsg\n" +
		"- mycheck [src.star:12] debugmsg\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestBasic_FailLevel(t *testing.T) {
	buf := bytes.Buffer{}
	r := basic{out: &buf, quiet: true, failLevel: engine.Notice}
	ctx := t.Context()
	start := time.Now()
	// With a notice fail level, checks that emitted notices failed, so they
	// are reported even in quiet mode.
	r.CheckCompleted(ctx, "noticecheck", start, time.Millisecond, engine.Notice, nil)
	r.CheckCompleted(ctx, "othercheck", start, time.Millisecond, engine.Nothing, nil)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "- noticecheck (notice in 1ms)\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestBasic_Quiet(t *testing.T) {
	buf := bytes.Buffer{}
	r := basic{out: &buf, quiet: true}
	ctx := t.Context()
	// Findings are always reported, whatever their level.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message1", "", "testdata/file.txt", engine.Span{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.EmitFinding(ctx, "badcheck", engine.Error, "message2", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	// Checks that passed, with or without notices, are not reported.
	r.CheckCompleted(ctx, "mycheck", start, time.Millisecond, engine.Notice, nil)
	r.CheckCompleted(ctx, "othercheck", start, time.Millisecond, engine.Nothing, nil)
	// Checks that emitted warnings or errors, or that failed to run, are.
	r.CheckCompleted(ctx, "warncheck", start, time.Millisecond, engine.Warning, nil)
	r.CheckCompleted(ctx, "badcheck", start, time.Millisecond, engine.Error, nil)
	r.CheckCompleted(ctx, "brokencheck", start, time.Millisecond, engine.Notice, errors.New("bad"))
	r.Print(ctx, "mycheck", "src.star", 12, "debugmsg")
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "[mycheck/notice] testdata/file.txt: message1\n" +
		"[badcheck/error] testdata/file.txt(10): message2\n" +
		"- warncheck (warning in 1ms)\n" +
		"- badcheck (error in 1ms)\n" +
		"- brokencheck (error in 1ms): bad\n" +
		"- mycheck [src.star:12] debugmsg\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestGitHub(t *testing.T) {
	buf := bytes.Buffer{}
	r := github{out: &buf}
	ctx := t.Context()
	// No context.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message1", "", "", engine.Span{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Only a file.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message2", "", "testdata/file.txt", engine.Span{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// File and line number.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message3", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// File, line number and column.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message4", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10, Col: 1}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// File, two line numbers.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message5", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10}, End: engine.Cursor{Line: 12}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// file, start and end span on separate lines.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message6", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10, Col: 1}, End: engine.Cursor{Line: 12, Col: 2}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// handle edge cases around end column being unset despite a start column being provided
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message7", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10, Col: 1}, End: engine.Cursor{Line: 12}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// handle edge cases around start  column being 0 and providing an end column
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message8", "", "testdata/file.txt", engine.Span{Start: engine.Cursor{Line: 10}, End: engine.Cursor{Line: 12, Col: 2}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// properties
	p := map[string]string{"foo": "bar"}
	if err := r.EmitFinding(ctx, "mycheck", engine.Warning, "message9", "", "", engine.Span{}, nil, nil, p); err != nil {
		t.Fatal(err)
	}
	if err := r.EmitArtifact(ctx, "mycheck", "", "testdata/file.txt", []byte("content")); err == nil {
		t.Fatal("expected failure")
	}
	start := time.Now()
	r.CheckCompleted(ctx, "mycheck", start, time.Millisecond, engine.Notice, nil)
	r.CheckCompleted(ctx, "badcheck", start, time.Millisecond, engine.Notice, errors.New("bad"))
	r.Print(ctx, "", "src.star", 12, "debugmsg")
	r.Print(ctx, "mycheck", "src.star", 12, "debugmsg")
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "::notice ::title=mycheck::message1\n" +
		"::notice ::file=testdata/file.txt,title=mycheck::message2\n" +
		"::notice ::file=testdata/file.txt,line=10,title=mycheck::message3\n" +
		"::notice ::file=testdata/file.txt,line=10,col=1,title=mycheck::message4\n" +
		"::notice ::file=testdata/file.txt,line=10,endLine=12,title=mycheck::message5\n" +
		"::notice ::file=testdata/file.txt,line=10,col=1,endLine=12,endCol=2,title=mycheck::message6\n" +
		"::notice ::file=testdata/file.txt,line=10,col=1,endLine=12,title=mycheck::message7\n" +
		"::notice ::file=testdata/file.txt,line=10,endLine=12,endCol=2,title=mycheck::message8\n" +
		"::warning ::title=mycheck::message9\n" +
		"::debug::[src.star:12] debugmsg\n" +
		"::debug::mycheck [src.star:12] debugmsg\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestInteractive_Finding(t *testing.T) {
	t.Parallel()
	data := []struct {
		name     string
		l        engine.Level
		filepath string
		span     engine.Span
		want     string
	}{
		{
			"no context/notice",
			engine.Notice,
			"",
			engine.Span{},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] message1\n",
		},
		{
			"no context/warning",
			engine.Warning,
			"",
			engine.Span{},
			"<R>[<Hc>mycheck<R>/<Y>warning<R>] message1\n",
		},
		{
			"no context/error",
			engine.Error,
			"",
			engine.Span{},
			"<R>[<Hc>mycheck<R>/<Re>error<R>] message1\n",
		},
		{
			"file only",
			engine.Notice,
			"file.txt",
			engine.Span{},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt: message1\n",
		},
		{
			"start line first",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 1}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(1): message1\n" +
				"\n" +
				"  <G>This<R>\n" +
				"  File\n" +
				"\n",
		},
		{
			"start line middle",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 3}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(3): message1\n" +
				"\n" +
				"  File\n" +
				"  <G>Has<R>\n" +
				"  A\n" +
				"\n",
		},
		{
			"start line last",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 9}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(9): message1\n" +
				"\n" +
				"  Some\n" +
				"  <G>Content<R>\n" +
				"  \n" +
				"\n",
		},
		{
			"start line past end",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 10}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(10): message1\n",
		},
		{
			"end line same",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 3}, End: engine.Cursor{Line: 3}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(3): message1\n" +
				"\n" +
				"  File\n" +
				"  <G>Has<R>\n" +
				"  A\n" +
				"\n",
		},
		{
			"end line next",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 3}, End: engine.Cursor{Line: 4}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(3): message1\n" +
				"\n" +
				"  File\n" +
				"  <G>Has<R>\n" +
				"  <G>A<R>\n" +
				"  Little\n" +
				"\n",
		},
		{
			"end line 3",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 3}, End: engine.Cursor{Line: 5}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(3): message1\n" +
				"\n" +
				"  File\n" +
				"  <G>Has<R>\n" +
				"  <G>A<R>\n" +
				"  <G>Little<R>\n" +
				"  Bit\n" +
				"\n",
		},
		{
			"span 2 lines",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 1, Col: 2}, End: engine.Cursor{Line: 2, Col: 3}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(1): message1\n" +
				"\n" +
				"  T<G>his<R>\n" +
				"  <G>Fi<R>le\n" +
				"  Has\n" +
				"\n",
		},
		{
			"span end col overflow",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 4, Col: 1}, End: engine.Cursor{Line: 5, Col: 11}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(4): message1\n" +
				"\n" +
				"  Has\n" +
				"  <G>A<R>\n" +
				"  <G>Little<R>\n" +
				"  Bit\n" +
				"\n",
		},
		{
			"span intra-line 1 char",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 5, Col: 2}, End: engine.Cursor{Line: 5, Col: 3}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(5): message1\n" +
				"\n" +
				"  A\n" +
				"  L<G>i<R>ttle\n" +
				"  Bit\n" +
				"\n",
		},
		{
			"span intra-line 2 chars",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 5, Col: 2}, End: engine.Cursor{Line: 5, Col: 4}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(5): message1\n" +
				"\n" +
				"  A\n" +
				"  L<G>it<R>tle\n" +
				"  Bit\n" +
				"\n",
		},
		{
			"span intra-line EOL",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 5, Col: 1}, End: engine.Cursor{Line: 5, Col: 7}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(5): message1\n" +
				"\n" +
				"  A\n" +
				"  <G>Little<R>\n" +
				"  Bit\n" +
				"\n",
		},
		{
			"span intra-line EOL overflow",
			engine.Notice,
			"file.txt",
			engine.Span{Start: engine.Cursor{Line: 5, Col: 1}, End: engine.Cursor{Line: 5, Col: 11}},
			"<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(5): message1\n" +
				"\n" +
				"  A\n" +
				"  <G>Little<R>\n" +
				"  Bit\n" +
				"\n",
		},
	}
	for i, l := range data {
		t.Run(fmt.Sprintf("%d-%s", i, l.name), func(t *testing.T) {
			t.Parallel()
			buf := bytes.Buffer{}
			// Strip the ANSI codes for now, otherwise it makes the test fairly messy.
			// Note that many of the ANSI code are hacked out in ansi_test.go.
			r := interactive{out: colorable.NewNonColorable(&buf)}
			ctx := t.Context()
			if err := r.EmitFinding(ctx, "mycheck", l.l, "message1", "testdata", l.filepath, l.span, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := r.Close(); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(l.want, buf.String()); diff != "" {
				t.Fatalf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInteractive(t *testing.T) {
	t.Parallel()
	buf := bytes.Buffer{}
	// Strip the ANSI codes for now, otherwise it makes the test fairly messy.
	// Note that many of the ANSI code are hacked out in ansi_test.go.
	r := interactive{out: colorable.NewNonColorable(&buf)}
	ctx := t.Context()
	if err := r.EmitArtifact(ctx, "mycheck", "", "testdata/file.txt", []byte("content")); err == nil {
		t.Fatal("expected failure")
	}
	start := time.Now()
	r.CheckCompleted(ctx, "mycheck", start, time.Millisecond, engine.Notice, nil)
	r.CheckCompleted(ctx, "badcheck", start, time.Millisecond, engine.Notice, errors.New("bad"))
	r.Print(ctx, "", "src.star", 12, "debugmsg")
	r.Print(ctx, "mycheck", "src.star", 12, "debugmsg")
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "<R>- <G>mycheck<R> (success in 1ms)\n" +
		"<R>- <Re>badcheck<R> (error in 1ms): bad\n" +
		"<R>[src.star:12<R>] <B>debugmsg<R>\n" +
		"<R>- <Y>mycheck <R>[src.star:12<R>] <B>debugmsg<R>\n"

	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestInteractive_Quiet(t *testing.T) {
	t.Parallel()
	buf := bytes.Buffer{}
	r := interactive{out: colorable.NewNonColorable(&buf), quiet: true}
	ctx := t.Context()
	// Findings are always reported, whatever their level.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "message1", "", "", engine.Span{}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	// Checks that passed, with or without notices, are not reported.
	r.CheckCompleted(ctx, "mycheck", start, time.Millisecond, engine.Notice, nil)
	r.CheckCompleted(ctx, "othercheck", start, time.Millisecond, engine.Nothing, nil)
	// Checks that emitted warnings or errors, or that failed to run, are.
	r.CheckCompleted(ctx, "warncheck", start, time.Millisecond, engine.Warning, nil)
	r.CheckCompleted(ctx, "badcheck", start, time.Millisecond, engine.Error, nil)
	r.CheckCompleted(ctx, "brokencheck", start, time.Millisecond, engine.Notice, errors.New("bad"))
	r.Print(ctx, "mycheck", "src.star", 12, "debugmsg")
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	want := "<R>[<Hc>mycheck<R>/<G>notice<R>] message1\n" +
		"<R>- <Y>warncheck<R> (warning in 1ms)\n" +
		"<R>- <Re>badcheck<R> (error in 1ms)\n" +
		"<R>- <Re>brokencheck<R> (error in 1ms): bad\n" +
		"<R>- <Y>mycheck <R>[src.star:12<R>] <B>debugmsg<R>\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestSARIF(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	r := SarifReport{Out: &buf}
	ctx := t.Context()
	root := t.TempDir()

	if err := r.EmitFinding(
		ctx,
		"check1",
		engine.Error,
		"Found an issue",
		root,
		"foo/bar.c",
		engine.Span{},
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	props := map[string]string{"foo": "bar"}
	propsForProto := map[string]any{"foo": "bar"}
	if err := r.EmitFinding(
		ctx,
		"check1",
		engine.Warning,
		"Found another issue",
		root,
		"foo/baz.c",
		engine.Span{
			Start: engine.Cursor{Line: 5, Col: 4},
			End:   engine.Cursor{Line: 6, Col: 2},
		},
		[]string{"blah", "meh"},
		nil,
		props,
	); err != nil {
		t.Fatal(err)
	}

	if err := r.EmitFinding(
		ctx,
		"check2",
		engine.Notice,
		"Notice from check2",
		root,
		"path/to/another_file.rs",
		engine.Span{
			Start: engine.Cursor{Line: 2, Col: 3},
		},
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatal(err)
	}

	if err := r.EmitCommitMessageFinding(
		ctx,
		"check2",
		engine.Warning,
		"Commit message issue",
		"deadbeef",
		"commit msg",
		engine.Span{
			Start: engine.Cursor{Line: 4, Col: 1},
			End:   engine.Cursor{Line: 4, Col: 10},
		},
		props,
	); err != nil {
		t.Fatal(err)
	}

	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	var got sarif.Document
	if err := protojson.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}

	wantProperties, err := structpb.NewStruct(propsForProto)
	if err != nil {
		t.Fatalf("invalid test configuration for wantProperties: %s", err)
	}
	wantCommitLocProperties, err := structpb.NewStruct(map[string]any{"commit": "deadbeef"})
	if err != nil {
		t.Fatalf("invalid test configuration for wantCommitLocProperties: %s", err)
	}

	want := sarif.Document{
		Version: sarif.Version,
		Runs: []*sarif.Run{
			{
				Tool: &sarif.Tool{Driver: &sarif.ToolComponent{Name: "check1"}},
				Results: []*sarif.Result{
					{
						Level: sarif.Error,
						Message: &sarif.Message{
							Text: "Found an issue",
						},
						Locations: []*sarif.Location{
							{
								PhysicalLocation: &sarif.PhysicalLocation{
									ArtifactLocation: &sarif.ArtifactLocation{
										Uri: "foo/bar.c",
									},
									Region: &sarif.Region{},
								},
							},
						},
					},
					{
						Level: sarif.Warning,
						Message: &sarif.Message{
							Text: "Found another issue",
						},
						Locations: []*sarif.Location{
							{
								PhysicalLocation: &sarif.PhysicalLocation{
									ArtifactLocation: &sarif.ArtifactLocation{
										Uri: "foo/baz.c",
									},
									Region: &sarif.Region{
										StartLine:   5,
										StartColumn: 4,
										EndLine:     6,
										EndColumn:   2,
									},
								},
							},
						},
						Fixes: []*sarif.Fix{
							{
								ArtifactChanges: []*sarif.ArtifactChange{
									{
										ArtifactLocation: &sarif.ArtifactLocation{
											Uri: "foo/baz.c",
										},
										Replacements: []*sarif.Replacement{
											{
												DeletedRegion: &sarif.Region{
													StartLine:   5,
													StartColumn: 4,
													EndLine:     6,
													EndColumn:   2,
												},
												InsertedContent: &sarif.ArtifactContent{
													Text: "blah",
												},
											},
										},
									},
								},
							},
							{
								ArtifactChanges: []*sarif.ArtifactChange{
									{
										ArtifactLocation: &sarif.ArtifactLocation{
											Uri: "foo/baz.c",
										},
										Replacements: []*sarif.Replacement{
											{
												DeletedRegion: &sarif.Region{
													StartLine:   5,
													StartColumn: 4,
													EndLine:     6,
													EndColumn:   2,
												},
												InsertedContent: &sarif.ArtifactContent{
													Text: "meh",
												},
											},
										},
									},
								},
							},
						},
						Properties: wantProperties,
					},
				},
			},
			{
				Tool: &sarif.Tool{Driver: &sarif.ToolComponent{Name: "check2"}},
				Results: []*sarif.Result{
					{Level: sarif.Note,
						Message: &sarif.Message{Text: "Notice from check2"},
						Locations: []*sarif.Location{
							{
								PhysicalLocation: &sarif.PhysicalLocation{
									ArtifactLocation: &sarif.ArtifactLocation{
										Uri: "path/to/another_file.rs",
									},
									Region: &sarif.Region{
										StartLine:   2,
										StartColumn: 3,
									},
								},
							},
						},
					},
					{
						Level:   sarif.Warning,
						Message: &sarif.Message{Text: "Commit message issue"},
						Locations: []*sarif.Location{
							{
								PhysicalLocation: &sarif.PhysicalLocation{
									ArtifactLocation: &sarif.ArtifactLocation{
										Uri:        "/COMMIT_MSG",
										Properties: wantCommitLocProperties,
									},
									Region: &sarif.Region{
										StartLine:   4,
										StartColumn: 1,
										EndLine:     4,
										EndColumn:   10,
									},
								},
							},
						},
						Properties: wantProperties,
					},
				},
			},
		},
	}

	if diff := cmp.Diff(&want, &got, protocmp.Transform()); diff != "" {
		t.Errorf("SARIF diff (-want +got):\n%s", diff)
	}
}

func TestBasic_Edits(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	r := basic{out: &buf}
	ctx := t.Context()

	// Single whole-file edit without primary span.
	if err := r.EmitFinding(ctx, "guards", engine.Warning, "bad guard", "", "a.h", engine.Span{}, nil, []engine.Edit{
		{Replacement: "fixed\n"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Multiple edits with primary span and properties.
	if err := r.EmitFinding(ctx, "tidy", engine.Error, "use std::move", "", "foo.cc", engine.Span{Start: engine.Cursor{Line: 12}}, nil, []engine.Edit{
		{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}}, Replacement: "#include <utility>\n"},
		{Span: engine.Span{Start: engine.Cursor{Line: 12, Col: 18}, End: engine.Cursor{Line: 12, Col: 19}}, Replacement: "std::move(s)"},
	}, map[string]string{"k": "v"}); err != nil {
		t.Fatal(err)
	}
	// Findings with many edits still omit edit summaries in basic output.
	many := make([]engine.Edit, 7)
	for i := range many {
		many[i] = engine.Edit{Span: engine.Span{Start: engine.Cursor{Line: i + 1}}, Replacement: "x\n"}
	}
	if err := r.EmitFinding(ctx, "fmt", engine.Notice, "reformat", "", "b.py", engine.Span{}, nil, many, nil); err != nil {
		t.Fatal(err)
	}

	want := "[guards/warning] a.h: bad guard\n" +
		"[tidy/error] foo.cc(12): use std::move properties: {\"k\":v}\n" +
		"[fmt/notice] b.py: reformat\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestGitHub_Edits(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	r := github{out: &buf}
	ctx := t.Context()

	// Normal finding without edits still escapes %, \r, \n unconditionally.
	if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "50% ok\nnext", "", "a.py", engine.Span{Start: engine.Cursor{Line: 1}}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	// Primary span unset, message contains %, \r, \n.
	if err := r.EmitFinding(ctx, "mycheck", engine.Error, "100% bad\r\nline2", "", "a.py", engine.Span{}, nil, []engine.Edit{
		{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}}, Replacement: "import x\n"},
		{Span: engine.Span{Start: engine.Cursor{Line: 5, Col: 2}, End: engine.Cursor{Line: 5, Col: 6}}, Replacement: "x.y()"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// Primary span set.
	if err := r.EmitFinding(ctx, "mycheck", engine.Warning, "fix lines", "", "a.py", engine.Span{Start: engine.Cursor{Line: 3}}, nil, []engine.Edit{
		{Span: engine.Span{Start: engine.Cursor{Line: 2}, End: engine.Cursor{Line: 4}}, Replacement: "new\n"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	// More than 5 edits truncates summary list.
	many := make([]engine.Edit, 7)
	for i := range many {
		many[i] = engine.Edit{Span: engine.Span{Start: engine.Cursor{Line: i + 1}}, Replacement: "x\n"}
	}
	if err := r.EmitFinding(ctx, "fmt", engine.Notice, "reformat", "", "b.py", engine.Span{}, nil, many, nil); err != nil {
		t.Fatal(err)
	}

	want := "::notice ::file=a.py,line=1,title=mycheck::50%25 ok%0Anext\n" +
		"::error ::file=a.py,title=mycheck::100%25 bad%0D%0Aline2 (2 edits: 1:1-1:1, 5:2-5:6)\n" +
		"::warning ::file=a.py,line=3,title=mycheck::fix lines (1 edit: lines 2-4)\n" +
		"::notice ::file=b.py,title=fmt::reformat (7 edits: line 1, line 2, line 3, line 4, line 5, +2 more)\n"
	if diff := cmp.Diff(want, buf.String()); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}

func TestInteractive_Edits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("primary span with distant edits, insertion, deletion, multiline, trailing newline", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		edits := []engine.Edit{
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}}, Replacement: "Header\n"},
			{Span: engine.Span{Start: engine.Cursor{Line: 5, Col: 1}, End: engine.Cursor{Line: 5, Col: 4}}, Replacement: "Big"},
			{Span: engine.Span{Start: engine.Cursor{Line: 5, Col: 4}, End: engine.Cursor{Line: 5, Col: 7}}, Replacement: ""},
			{Span: engine.Span{Start: engine.Cursor{Line: 7, Col: 1}, End: engine.Cursor{Line: 8, Col: 5}}, Replacement: "All"},
			{Span: engine.Span{Start: engine.Cursor{Line: 9, Col: 4}}, Replacement: "fig\n"},
		}
		if err := r.EmitFinding(ctx, "mycheck", engine.Error, "multi", "testdata", "file.txt", engine.Span{Start: engine.Cursor{Line: 5}}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<Re>error<R>] file.txt(5): multi\n" +
			"\n" +
			"  A\n" +
			"  <Re>Little<R>\n" +
			"  Bit\n" +
			"\n" +
			"  edit (1:1-1:1): insert \"Header\\n\"\n" +
			"  edit (5:1-5:4): \"Lit\" -> \"Big\"\n" +
			"  edit (5:4-5:7): delete \"tle\"\n" +
			"  edit (7:1-8:5): \"Of\\nSome\" -> \"All\"\n" +
			"  edit (9:4-9:eol): \"tent\\n\" -> \"fig\\n\"\n"
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("single whole-file edit skips preview; multi-edit whole-file omits content", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		// Single whole-file edit without primary span prints only the overview line.
		if err := r.EmitFinding(ctx, "mycheck", engine.Warning, "rewrite", "testdata", "file.txt", engine.Span{}, nil, []engine.Edit{{Replacement: "// copyright\n"}}, nil); err != nil {
			t.Fatal(err)
		}
		// Whole-file edit in a multi-edit slice omits content preview; long edit truncates cleanly at 80 runes.
		long := strings.Repeat("é", 90)
		edits := []engine.Edit{
			{Replacement: "// copyright\n"},
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}}, Replacement: long},
		}
		if err := r.EmitFinding(ctx, "mycheck", engine.Warning, "mixed", "testdata", "file.txt", engine.Span{}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<Y>warning<R>] file.txt: rewrite\n" +
			"<R>[<Hc>mycheck<R>/<Y>warning<R>] file.txt: mixed\n" +
			"  edit (whole file)\n" +
			fmt.Sprintf("  edit (1:1-1:1): insert %q...\n", strings.Repeat("é", 80))
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("line-level trailing newline matches file", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "nonl.txt"), []byte("first\nlast"), 0o600); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		edits := []engine.Edit{
			{Span: engine.Span{Start: engine.Cursor{Line: 1}, End: engine.Cursor{Line: 1}}, Replacement: "FIRST\n"},
			{Span: engine.Span{Start: engine.Cursor{Line: 2}, End: engine.Cursor{Line: 2}}, Replacement: "LAST"},
		}
		if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "lines", root, "nonl.txt", engine.Span{}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<G>notice<R>] nonl.txt: lines\n" +
			"  edit (line 1): \"first\\n\" -> \"FIRST\\n\"\n" +
			"  edit (line 2): \"last\" -> \"LAST\"\n"
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("out-of-bounds spans do not panic", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		// Keep all 5 OOB cases within maxShown (5) so extractSpanText runs on each.
		edits := []engine.Edit{
			{Span: engine.Span{Start: engine.Cursor{Line: 99}}, Replacement: "eof\n"},
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 99}, End: engine.Cursor{Line: 1, Col: 105}}, Replacement: "oob"},
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 2}, End: engine.Cursor{Line: 1, Col: 99}}, Replacement: "oob-end"},
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 3}, End: engine.Cursor{Line: 1, Col: 2}}, Replacement: "inverted"},
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 2, Col: 99}}, Replacement: "ml-oob"},
		}
		// Primary span Start.Col exceeds line 1 length ("This", len 4).
		primary := engine.Span{Start: engine.Cursor{Line: 1, Col: 50}, End: engine.Cursor{Line: 1, Col: 60}}
		if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "oob", "testdata", "file.txt", primary, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(1): oob\n" +
			"\n" +
			"  This<G><R>\n" +
			"  File\n" +
			"\n" +
			"  edit (line 99): \"eof\\n\"\n" +
			"  edit (1:99-1:105): \"oob\"\n" +
			"  edit (1:2-1:99): \"oob-end\"\n" +
			"  edit (1:3-1:2): \"inverted\"\n" +
			"  edit (1:1-2:99): \"ml-oob\"\n"
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("output is capped at 5 edits", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		edits := make([]engine.Edit, 7)
		for i := range edits {
			edits[i] = engine.Edit{
				Span:        engine.Span{Start: engine.Cursor{Line: i + 1}},
				Replacement: fmt.Sprintf("L%d\n", i+1),
			}
		}
		if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "many", "testdata", "file.txt", engine.Span{}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt: many\n" +
			"  edit (line 1): \"This\\n\" -> \"L1\\n\"\n" +
			"  edit (line 2): \"File\\n\" -> \"L2\\n\"\n" +
			"  edit (line 3): \"Has\\n\" -> \"L3\\n\"\n" +
			"  edit (line 4): \"A\\n\" -> \"L4\\n\"\n" +
			"  edit (line 5): \"Little\\n\" -> \"L5\\n\"\n" +
			"  ... (+2 more)\n"
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("missing file falls back cleanly while non-ENOENT error propagates", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		edits := []engine.Edit{
			{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 3}}, Replacement: "xy"},
		}
		if err := r.EmitFinding(ctx, "mycheck", engine.Error, "gone", "testdata", "does_not_exist.txt", engine.Span{Start: engine.Cursor{Line: 1}}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		if err := r.EmitFinding(ctx, "mycheck", engine.Error, "nofile", "", "", engine.Span{}, nil, edits, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<Re>error<R>] does_not_exist.txt(1): gone\n" +
			"  edit (1:1-1:3): \"xy\"\n" +
			"<R>[<Hc>mycheck<R>/<Re>error<R>] nofile\n" +
			"  edit (1:1-1:3): \"xy\"\n"
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
		// Reading a directory returns a non-ErrNotExist I/O error that must propagate.
		if err := r.EmitFinding(ctx, "mycheck", engine.Error, "dir", "testdata", ".", engine.Span{Start: engine.Cursor{Line: 1}}, nil, edits, nil); err == nil {
			t.Fatal("expected error when reading a directory, got nil")
		}
	})

	t.Run("single-edit OOB start col without end col", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		r := interactive{out: colorable.NewNonColorable(&buf)}
		primary := engine.Span{Start: engine.Cursor{Line: 1, Col: 99}}
		if err := r.EmitFinding(ctx, "mycheck", engine.Notice, "oob", "testdata", "file.txt", primary, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		want := "<R>[<Hc>mycheck<R>/<G>notice<R>] file.txt(1): oob\n" +
			"\n" +
			"  This<G><R>\n" +
			"  File\n" +
			"\n"
		if diff := cmp.Diff(want, buf.String()); diff != "" {
			t.Fatalf("mismatch (-want +got):\n%s", diff)
		}
	})
}

func init() {
	// Mutate the running environment to make the test deterministic.
	os.Unsetenv("LUCI_CONTEXT")
	os.Unsetenv("GITHUB_RUN_ID")
	os.Unsetenv("VSCODE_GIT_IPC_HANDLE")
	os.Setenv("TERM", "dumb")
}
