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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	resultpb "go.chromium.org/luci/resultdb/proto/v1"
	sinkpb "go.chromium.org/luci/resultdb/sink/proto/v1"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestResultDBReporter(t *testing.T) {
	ctx := t.Context()

	var got []*sinkpb.ReportTestResultsRequest
	var mu sync.Mutex

	handler := http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(resp, err.Error(), http.StatusInternalServerError)
		}
		if err := req.Body.Close(); err != nil {
			http.Error(resp, err.Error(), http.StatusInternalServerError)
		}
		var res sinkpb.ReportTestResultsRequest
		if err := protojson.Unmarshal(b, &res); err != nil {
			http.Error(resp, err.Error(), http.StatusInternalServerError)
		}

		mu.Lock()
		got = append(got, &res)
		mu.Unlock()
	})
	server := httptest.NewServer(handler)
	defer server.Close()

	luciContextPath := filepath.Join(t.TempDir(), "luci_context.json")
	t.Setenv("LUCI_CONTEXT", luciContextPath)
	writeJSON(t, luciContextPath, luciContext{
		ResultDB: resultDB{
			CurrentInvocation: resultDBInvocation{Name: "foo"},
		},
		ResultSink: resultSinkContext{
			AuthToken:      "s3cr3t",
			ResultSinkAddr: strings.TrimPrefix(server.URL, "http://"),
		},
	})

	r := luci{
		// Use a very high batch wait duration to ensure we *always* batch small
		// numbers of requests together.
		batchWaitDuration: 24 * time.Hour,
	}
	r.init(ctx)

	startTime := time.Now().Add(-time.Minute)
	r.CheckCompleted(
		ctx, "passing-check", startTime, time.Second, engine.Notice, nil)

	r.EmitFinding(ctx, "props-check", engine.Error, "message with props", "", "bar.py", engine.Span{}, nil, nil, map[string]string{
		"a": "b",
		"c": "1",
	})
	r.CheckCompleted(
		ctx, "props-check", startTime.Add(20*time.Second), time.Second, engine.Error, nil)

	msg := "found an issue"
	for i := 0; i <= resultDBMaxSummaryHTMLLength; i += len(msg) {
		r.EmitFinding(ctx, "failing-check", engine.Error, msg, "", "foo.py", engine.Span{}, nil, nil, nil)
	}
	r.CheckCompleted(
		ctx, "failing-check", startTime.Add(5*time.Second), 2*time.Second, engine.Error, nil)
	r.CheckCompleted(
		ctx, "crashing-check", startTime.Add(10*time.Second), 3*time.Second, engine.Nothing, fmt.Errorf("some error"))
	r.CheckCompleted(
		ctx,
		"large-error-crashing-check",
		startTime.Add(15*time.Second),
		4*time.Second,
		engine.Nothing,
		errors.New(strings.Repeat("a", resultDBMaxFailureReasonLength+1)))

	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	expected := []*sinkpb.ReportTestResultsRequest{
		{
			TestResults: []*sinkpb.TestResult{
				{
					TestId:    "shac/passing-check",
					Status:    resultpb.TestStatus_PASS,
					Expected:  true,
					StartTime: timestamppb.New(startTime),
					Duration:  durationpb.New(time.Second),
				},
				{
					TestId:      "shac/props-check",
					Status:      resultpb.TestStatus_FAIL,
					StartTime:   timestamppb.New(startTime.Add(20 * time.Second)),
					Duration:    durationpb.New(time.Second),
					SummaryHtml: "[props-check/error] bar.py: message with props<br>",
					Tags: []*resultpb.StringPair{
						{Key: "a", Value: "b"},
						{Key: "c", Value: "1"},
					},
				},
				{
					TestId:    "shac/failing-check",
					Status:    resultpb.TestStatus_FAIL,
					StartTime: timestamppb.New(startTime.Add(5 * time.Second)),
					Duration:  durationpb.New(2 * time.Second),
					SummaryHtml: strings.Repeat(
						fmt.Sprintf("[failing-check/error] foo.py: %s<br>", msg),
						86,
					)[:resultDBMaxSummaryHTMLLength-15] + "... (truncated)",
				},
				{
					TestId:        "shac/crashing-check",
					Status:        resultpb.TestStatus_CRASH,
					StartTime:     timestamppb.New(startTime.Add(10 * time.Second)),
					Duration:      durationpb.New(3 * time.Second),
					FailureReason: &resultpb.FailureReason{PrimaryErrorMessage: "some error"},
				},
				{
					TestId:    "shac/large-error-crashing-check",
					Status:    resultpb.TestStatus_CRASH,
					StartTime: timestamppb.New(startTime.Add(15 * time.Second)),
					Duration:  durationpb.New(4 * time.Second),
					FailureReason: &resultpb.FailureReason{
						PrimaryErrorMessage: strings.Repeat("a", resultDBMaxFailureReasonLength-15) + "... (truncated)",
					},
				},
			},
		},
	}
	if diff := cmp.Diff(expected, got, protocmp.Transform()); diff != "" {
		t.Errorf("Unexpected requests (-want +got):\n%s", diff)
	}
}

func TestResultDBReporter_TagDeduplication(t *testing.T) {
	ctx := t.Context()
	var got []*sinkpb.ReportTestResultsRequest
	var mu sync.Mutex
	handler := http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		_ = req.Body.Close()
		var res sinkpb.ReportTestResultsRequest
		_ = protojson.Unmarshal(b, &res)
		mu.Lock()
		got = append(got, &res)
		mu.Unlock()
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	luciContextPath := filepath.Join(t.TempDir(), "luci_context.json")
	t.Setenv("LUCI_CONTEXT", luciContextPath)
	writeJSON(t, luciContextPath, luciContext{
		ResultDB:   resultDB{CurrentInvocation: resultDBInvocation{Name: "foo"}},
		ResultSink: resultSinkContext{AuthToken: "s3cr3t", ResultSinkAddr: strings.TrimPrefix(server.URL, "http://")},
	})
	r := luci{batchWaitDuration: 24 * time.Hour}
	r.init(ctx)
	// Emit multiple findings with duplicate and unique properties
	for i := range 50 {
		_ = r.EmitFinding(ctx, "dedupe-check", engine.Warning, fmt.Sprintf("finding %d", i),
			"",
			"foo.rs",
			engine.Span{},
			nil,
			nil,
			map[string]string{
				"other_finding": "finding",
				"finding_id":    fmt.Sprintf("id-%d", i%2), // Only 2 unique IDs
			},
		)
	}
	r.CheckCompleted(ctx, "dedupe-check", time.Now(), time.Second, engine.Warning, nil)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].TestResults) != 1 {
		t.Fatalf("Expected 1 TestResult, got %d requests", len(got))
	}
	res := got[0].TestResults[0]
	// Sort tags alphabetically by Key then Value for deterministic comparison
	slices.SortFunc(res.Tags, func(a, b *resultpb.StringPair) int {
		if c := strings.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		return strings.Compare(a.Value, b.Value)
	})
	expectedTags := []*resultpb.StringPair{
		{Key: "finding_id", Value: "id-0"},
		{Key: "finding_id", Value: "id-1"},
		{Key: "other_finding", Value: "finding"},
	}
	if diff := cmp.Diff(expectedTags, res.Tags, protocmp.Transform()); diff != "" {
		t.Errorf("Unexpected Tags (-want +got):\n%s", diff)
	}
}

func writeJSON(t *testing.T, path string, obj any) {
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
func TestResultDBCheckCompletedException(t *testing.T) {
	ctx := t.Context()

	var got []*sinkpb.ReportTestResultsRequest
	var mu sync.Mutex

	handler := http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		_ = req.Body.Close()
		var res sinkpb.ReportTestResultsRequest
		_ = protojson.Unmarshal(b, &res)
		mu.Lock()
		got = append(got, &res)
		mu.Unlock()
		fmt.Fprint(resp, "")
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	luciContextPath := filepath.Join(t.TempDir(), "luci_context.json")
	t.Setenv("LUCI_CONTEXT", luciContextPath)
	writeJSON(t, luciContextPath, luciContext{
		ResultDB: resultDB{
			CurrentInvocation: resultDBInvocation{Name: "foo"},
		},
		ResultSink: resultSinkContext{
			AuthToken:      "s3cr3t",
			ResultSinkAddr: strings.TrimPrefix(server.URL, "http://"),
		},
	})
	r := luci{
		batchWaitDuration: 24 * time.Hour,
	}
	r.init(ctx)

	mockErr := mockBacktraceableError{
		msg:   "fail: test",
		trace: "Traceback:\n  file:1\nfail: test",
	}

	r.CheckCompleted(ctx, "my-check", time.Now(), time.Second, engine.Error, mockErr)
	r.Close()

	if len(got) == 0 {
		t.Fatal("expected results, got none")
	}

	var tr *sinkpb.TestResult
	for _, req := range got {
		for _, res := range req.TestResults {
			if res.TestId == "shac/my-check" {
				tr = res
			}
		}
	}
	if tr == nil {
		t.Fatal("did not find test result")
	}

	if tr.FailureReason.PrimaryErrorMessage != "fail: test" {
		t.Errorf("expected failure reason %q, got %q", "fail: test", tr.FailureReason.PrimaryErrorMessage)
	}
	if !strings.Contains(tr.SummaryHtml, "<pre>fail: test\n\nTraceback:\n  file:1\nfail: test</pre>") {
		t.Errorf("expected backtrace in SummaryHtml, got %s", tr.SummaryHtml)
	}
}

func TestSendData_Retries(t *testing.T) {
	t.Parallel()

	t.Run("retries transient 503 and succeeds", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		var gotBody string
		server := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
			b, _ := io.ReadAll(req.Body)
			_ = req.Body.Close()
			attempts++
			if attempts < 3 {
				resp.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			gotBody = string(b)
			resp.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		sink := &resultSinkContext{
			AuthToken:      "s3cr3t",
			ResultSinkAddr: strings.TrimPrefix(server.URL, "http://"),
			retryBaseDelay: time.Nanosecond,
		}
		if err := sink.sendData(t.Context(), server.Client(), "ReportTestResults", []byte(`{"testResults":[]}`)); err != nil {
			t.Fatalf("sendData() unexpected error: %v", err)
		}
		if attempts != 3 {
			t.Errorf("attempts = %d, want 3", attempts)
		}
		if gotBody != `{"testResults":[]}` {
			t.Errorf("gotBody = %q, want %q", gotBody, `{"testResults":[]}`)
		}
	})

	t.Run("does not retry 400 client error", func(t *testing.T) {
		t.Parallel()
		attempts := 0
		server := httptest.NewServer(http.HandlerFunc(func(resp http.ResponseWriter, req *http.Request) {
			attempts++
			resp.WriteHeader(http.StatusBadRequest)
		}))
		defer server.Close()

		sink := &resultSinkContext{
			AuthToken:      "s3cr3t",
			ResultSinkAddr: strings.TrimPrefix(server.URL, "http://"),
			retryBaseDelay: time.Nanosecond,
		}
		err := sink.sendData(t.Context(), server.Client(), "ReportTestResults", []byte(`{}`))
		if err == nil || !strings.Contains(err.Error(), "Bad Request (400)") {
			t.Fatalf("sendData() error = %v, want Bad Request (400)", err)
		}
		if attempts != 1 {
			t.Errorf("attempts = %d, want 1", attempts)
		}
	})
}

func TestLuciCheckCompleted_FailLevel(t *testing.T) {
	t.Parallel()
	data := []struct {
		failLevel engine.Level
		level     engine.Level
		want      resultpb.TestStatus
	}{
		{engine.Nothing, engine.Warning, resultpb.TestStatus_PASS},
		{engine.Nothing, engine.Error, resultpb.TestStatus_FAIL},
		{engine.Warning, engine.Notice, resultpb.TestStatus_PASS},
		{engine.Warning, engine.Warning, resultpb.TestStatus_FAIL},
		{engine.Notice, engine.Notice, resultpb.TestStatus_FAIL},
		{engine.Notice, engine.Nothing, resultpb.TestStatus_PASS},
	}
	for _, d := range data {
		r := luci{
			failLevel:  d.failLevel,
			liveChecks: map[string]*sinkpb.TestResult{},
			doneChecks: make(chan *sinkpb.TestResult, 1),
		}
		r.CheckCompleted(t.Context(), "check", time.Now(), time.Second, d.level, nil)
		if got := (<-r.doneChecks).Status; got != d.want {
			t.Errorf("failLevel %q, level %q: got status %s, want %s", d.failLevel, d.level, got, d.want)
		}
	}
}

func TestMaybeTruncateMessage(t *testing.T) {
	t.Parallel()
	const notice = "... (truncated)"
	suffix := strings.Repeat("x", 30)
	tests := []struct {
		name    string
		msg     string
		tagMsg  string
		maxSize int
		isHTML  bool
		want    string
	}{
		{
			name:    "no truncation needed",
			msg:     "hello<br>",
			maxSize: 50,
			isHTML:  true,
			want:    "hello<br>",
		},
		{
			name:    "avoid splitting HTML tag",
			msg:     "hello<br>" + suffix,
			maxSize: len("hello<b") + len(notice),
			isHTML:  true,
			want:    "hello" + notice,
		},
		{
			name:    "complete HTML tag preserved",
			msg:     "hello<br>" + suffix,
			maxSize: len("hello<br>") + len(notice),
			isHTML:  true,
			want:    "hello<br>" + notice,
		},
		{
			name:    "avoid splitting HTML entity",
			msg:     "a &quot;b&quot;" + suffix,
			maxSize: len("a &quo") + len(notice),
			isHTML:  true,
			want:    "a " + notice,
		},
		{
			name:    "plain text preserves lone angle bracket and ampersand",
			msg:     "fail: want len(x) < 5, got &foo" + suffix,
			maxSize: len("fail: want len(x) < 5, got &fo") + len(notice),
			isHTML:  false,
			want:    "fail: want len(x) < 5, got &fo" + notice,
		},
		{
			name:    "with tagMsg",
			msg:     "hello<br>" + suffix,
			tagMsg:  "\n<br>dropped tags",
			maxSize: len("hello<b") + len(notice) + len("\n<br>dropped tags"),
			isHTML:  true,
			want:    "hello" + notice + "\n<br>dropped tags",
		},
		{
			name:    "avoid splitting multi-byte UTF-8 rune",
			msg:     "hello 📈 " + suffix,
			maxSize: len("hello ") + 2 + len(notice),
			isHTML:  false,
			want:    "hello " + notice,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := maybeTruncateMessage(tc.msg, tc.tagMsg, tc.maxSize, tc.isHTML); got != tc.want {
				t.Errorf("maybeTruncateMessage(%q, %q, %d, %v) = %q, want %q", tc.msg, tc.tagMsg, tc.maxSize, tc.isHTML, got, tc.want)
			}
		})
	}
}

func TestLUCI_Edits(t *testing.T) {
	t.Parallel()
	l := &luci{liveChecks: map[string]*sinkpb.TestResult{}}
	edits := []engine.Edit{
		{Span: engine.Span{Start: engine.Cursor{Line: 1, Col: 1}, End: engine.Cursor{Line: 1, Col: 1}}, Replacement: "#include <utility>\n"},
		{Span: engine.Span{Start: engine.Cursor{Line: 10, Col: 5}, End: engine.Cursor{Line: 10, Col: 6}}, Replacement: "std::move(x)"},
	}
	if err := l.EmitFinding(t.Context(), "tidy", engine.Error, "use <utility>", "", "foo.cc", engine.Span{Start: engine.Cursor{Line: 10}}, nil, edits, nil); err != nil {
		t.Fatal(err)
	}
	if err := l.EmitFinding(t.Context(), "tidy", engine.Warning, "whole", "", "bar.cc", engine.Span{}, nil, []engine.Edit{{Replacement: "x"}}, nil); err != nil {
		t.Fatal(err)
	}
	got := l.getTestResult("tidy").SummaryHtml
	want := "[tidy/error] foo.cc(10): use &lt;utility&gt;<br>" +
		"[tidy/warning] bar.cc: whole<br>"
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("mismatch (-want +got):\n%s", diff)
	}
}
