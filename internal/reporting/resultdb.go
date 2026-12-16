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
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	resultpb "go.chromium.org/luci/resultdb/proto/v1"
	sinkpb "go.chromium.org/luci/resultdb/sink/proto/v1"
	"go.fuchsia.dev/shac-project/shac/internal/engine"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	resultSinkMaxBatchSize = 500
	// https://source.chromium.org/chromium/infra/infra/+/main:go/src/go.chromium.org/luci/resultdb/pbutil/test_result.go;l=40;drc=1eaf63ee80de3e7de3139800ebe7d0d5497a42e2
	resultDBMaxSummaryHTMLLength = 4 * 1024
	// https://source.chromium.org/chromium/infra/infra/+/main:go/src/go.chromium.org/luci/resultdb/pbutil/test_result.go;l=41;drc=1eaf63ee80de3e7de3139800ebe7d0d5497a42e2
	resultDBMaxFailureReasonLength = 1024
	// https://source.chromium.org/chromium/infra/infra_superproject/+/main:infra/go/src/go.chromium.org/luci/resultdb/pbutil/strpair.go;l=34;drc=498d2495ab53115e897fd1e6afca361adc7b46e2
	resultDBMaxTagLength = 16 * 1024
)

type tagPair struct {
	key, val string
}

type luci struct {
	doneChecks chan *sinkpb.TestResult
	// batchWaitDuration is the duration after having a test result enqueued
	// that the reporter should wait before uploading it to ResultDB, in case
	// more results are reported soon after that can be batched together.
	// Overrideable to allow better determinism during tests.
	batchWaitDuration time.Duration

	eg errgroup.Group

	// mu protects liveChecks across different checks
	// any calls for an individual check are guaranteed to be sequential and do not need to be guarded
	// by mu
	mu         sync.Mutex
	liveChecks map[string]*sinkpb.TestResult

	// failLevel is the minimum level of findings that causes a check to fail.
	failLevel engine.Level
}

func (l *luci) init(ctx context.Context) error {
	l.doneChecks = make(chan *sinkpb.TestResult, resultSinkMaxBatchSize)
	l.liveChecks = map[string]*sinkpb.TestResult{}
	r, err := resultSinkCtx()
	if err != nil {
		return err
	}
	// Do uploads in a persistent goroutine so HTTP requests don't block checks
	// from running.
	l.eg.Go(func() error {
		client := &http.Client{}
		requests := &sinkpb.ReportTestResultsRequest{}
		for {
			res, ok := <-l.doneChecks
			if res == nil || !ok {
				return nil
			}
			requests.TestResults = append(requests.TestResults, res)
			for loop := true; loop && len(requests.TestResults) < resultSinkMaxBatchSize; {
				select {
				case res, ok = <-l.doneChecks:
					if res == nil || !ok {
						loop = false
					} else {
						requests.TestResults = append(requests.TestResults, res)
					}
				// Wait a bit in case we get more results that we can upload in
				// the same batch.
				case <-time.After(l.batchWaitDuration):
					loop = false
				}
			}

			b, marshalErr := protojson.MarshalOptions{}.Marshal(requests)
			requests.TestResults = requests.TestResults[:0]
			l.eg.Go(func() error {
				if marshalErr != nil {
					// Return error from here instead of from the outer function
					// so that the outer function can continue doing uploads
					// even if one upload attempt fails.
					return marshalErr
				}
				return r.sendData(ctx, client, "ReportTestResults", b)
			})
		}
	})
	return nil
}

func (l *luci) Close() error {
	close(l.doneChecks)
	// Wait for the upload goroutine to complete before exiting.
	return l.eg.Wait()
}

func (l *luci) EmitFinding(ctx context.Context, check string, level engine.Level, message, root, file string, s engine.Span, replacements []string, edits []engine.Edit, props map[string]string) error {
	r := l.getTestResult(check)

	overview := overviewString(false, unknownAnsi, check, level, message, root, file, s, replacements, nil)

	r.SummaryHtml += html.EscapeString(overview) + "<br>"
	appendPropsTags(r, props)

	return nil
}

func (l *luci) EmitCommitMessageFinding(ctx context.Context, check string, level engine.Level, message string, commitHash string, commitMessage string, s engine.Span, props map[string]string) error {
	r := l.getTestResult(check)

	// Use "Commit <hash>" as the file name to reuse standard formatting.
	hashLen := min(len(commitHash), 8)
	overview := overviewString(false, unknownAnsi, check, level, message, "", "Commit "+commitHash[:hashLen], s, nil, nil)

	r.SummaryHtml += html.EscapeString(overview) + "<br>"

	r.Tags = append(r.Tags, &resultpb.StringPair{
		Key:   "commit",
		Value: commitHash,
	})
	appendPropsTags(r, props)

	return nil
}

func appendPropsTags(r *sinkpb.TestResult, props map[string]string) {
	if len(props) == 0 {
		return
	}
	keys := slices.Collect(maps.Keys(props))
	slices.Sort(keys)
	for _, k := range keys {
		r.Tags = append(r.Tags, &resultpb.StringPair{
			Key:   k,
			Value: props[k],
		})
	}
}

func (l *luci) EmitArtifact(ctx context.Context, check, root, file string, content []byte) error {
	r := l.getTestResult(check)
	if content != nil {
		r.Artifacts[file] = &sinkpb.Artifact{
			Body:        &sinkpb.Artifact_Contents{Contents: content},
			ContentType: "text/plain",
		}
	} else {
		r.Artifacts[file] = &sinkpb.Artifact{
			Body:        &sinkpb.Artifact_FilePath{FilePath: filepath.Join(root, file)},
			ContentType: "text/plain",
		}
	}
	return nil
}

func makeTagsUniqueAndValid(tags []*resultpb.StringPair) ([]*resultpb.StringPair, string) {
	var size int
	tagCheck := map[tagPair]bool{}
	uniqueTags := []*resultpb.StringPair{}
	for _, t := range tags {
		tp := tagPair{key: t.Key, val: t.Value}
		if _, exists := tagCheck[tp]; !exists {
			tagCheck[tp] = true
			tagSize := proto.Size(t)
			if size+tagSize > resultDBMaxTagLength {
				return uniqueTags, "<br>Tags truncated<br>"
			} else {
				size += tagSize
				uniqueTags = append(uniqueTags, t)
			}
		}
	}
	return uniqueTags, ""
}

func maybeTruncateMessage(msg string, tagMsg string, maxSize int, isHTML bool) string {
	truncationNotice := "... (truncated)"
	if len(msg)+len(tagMsg) <= maxSize {
		return msg + tagMsg
	}
	limit := max(maxSize-len(truncationNotice)-len(tagMsg), 0)
	// Avoid splitting a multi-byte UTF-8 rune.
	for limit > 0 && !utf8.RuneStart(msg[limit]) {
		limit--
	}
	truncated := msg[:limit]
	if isHTML {
		// Avoid truncating in the middle of an HTML tag (e.g. "<br>") or entity
		// (e.g. "&quot;").
		if open := strings.LastIndexByte(truncated, '<'); open > strings.LastIndexByte(truncated, '>') {
			truncated = truncated[:open]
		}
		if amp := strings.LastIndexByte(truncated, '&'); amp > strings.LastIndexByte(truncated, ';') {
			if !strings.ContainsAny(truncated[amp:], " \t\n<>") {
				truncated = truncated[:amp]
			}
		}
	}
	return truncated + truncationNotice + tagMsg
}

func (l *luci) CheckCompleted(ctx context.Context, check string, start time.Time, d time.Duration, level engine.Level, err error) {
	r := l.getTestResult(check)
	r.StartTime = timestamppb.New(start)
	r.Duration = durationpb.New(d)
	if err != nil {
		r.Status = resultpb.TestStatus_CRASH
		msg := maybeTruncateMessage(err.Error(), "", resultDBMaxFailureReasonLength, false)
		r.FailureReason = &resultpb.FailureReason{PrimaryErrorMessage: msg}
		if stackerr, ok := errors.AsType[engine.BacktraceableError](err); ok {
			backtrace := html.EscapeString(err.Error() + "\n\n" + stackerr.Backtrace())
			r.SummaryHtml += "<pre>" + backtrace + "</pre><br>"
		}
	} else if isFailure(level, l.failLevel) {
		r.Status = resultpb.TestStatus_FAIL
	} else {
		r.Status = resultpb.TestStatus_PASS
		r.Expected = true
	}
	// TODO(maruel): Tag r.Tags with "shac".
	tags, tagMsg := makeTagsUniqueAndValid(r.Tags)
	r.SummaryHtml = maybeTruncateMessage(r.SummaryHtml, tagMsg, resultDBMaxSummaryHTMLLength, true)
	r.Tags = tags
	l.mu.Lock()
	delete(l.liveChecks, check)
	l.mu.Unlock()
	l.doneChecks <- r
}

func (l *luci) Print(ctx context.Context, check, file string, line int, message string) {
}

func (l *luci) getTestResult(check string) *sinkpb.TestResult {
	l.mu.Lock()
	r := l.liveChecks[check]
	if r == nil {
		r = &sinkpb.TestResult{
			TestId:    "shac/" + check,
			Artifacts: map[string]*sinkpb.Artifact{},
		}
		l.liveChecks[check] = r
	}
	l.mu.Unlock()
	return r
}

// Support code.

// luciContext corresponds to the schema of the file identified by the
// LUCI_CONTEXT env var. See
// https://crsrc.org/i/go/src/go.chromium.org/luci/lucictx/sections.proto for
// the whole structure.
type luciContext struct {
	ResultDB   resultDB          `json:"resultdb"`
	ResultSink resultSinkContext `json:"result_sink"`
}

// resultSinkContext holds the result_sink information parsed from LUCI_CONTEXT.
type resultSinkContext struct {
	AuthToken      string `json:"auth_token"`
	ResultSinkAddr string `json:"address"`
	retryBaseDelay time.Duration
}

type resultDB struct {
	CurrentInvocation resultDBInvocation `json:"current_invocation"`
}

type resultDBInvocation struct {
	Name string `json:"name"`
}

func (r *resultSinkContext) sendData(ctx context.Context, client *http.Client, endpoint string, data []byte) error {
	const maxAttempts = 4
	baseDelay := r.retryBaseDelay
	if baseDelay == 0 {
		baseDelay = 100 * time.Millisecond
	}
	url := fmt.Sprintf("http://%s/prpc/luci.resultsink.v1.Sink/%s", r.ResultSinkAddr, endpoint)
	var lastErr error
	for attempt := range maxAttempts {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(baseDelay << (attempt - 1)):
			}
		}
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(data))
		if err != nil {
			return err
		}
		// ResultSink HTTP authorization scheme is documented at
		// https://crsrc.org/i/go/src/go.chromium.org/luci/resultdb/sink/proto/v1/sink.proto;l=30
		req.Header.Add("Authorization", "ResultSink "+r.AuthToken)
		req.Header.Add("Accept", "application/json")
		req.Header.Add("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			lastErr = err
			continue
		}
		_, err = io.Copy(io.Discard, resp.Body)
		if err2 := resp.Body.Close(); err == nil {
			err = err2
		}
		if resp.StatusCode == http.StatusOK {
			return err
		}
		lastErr = fmt.Errorf("ResultDB HTTP Request error: %s (%d)", http.StatusText(resp.StatusCode), resp.StatusCode)
		if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode < http.StatusInternalServerError {
			return lastErr
		}
	}
	return lastErr
}

// resultSinkCtx returns the rdb stream port if available.
func resultSinkCtx() (*resultSinkContext, error) {
	path := os.Getenv("LUCI_CONTEXT")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to load LUCI_CONTEXT=%q: %w", path, err)
	}
	var ctx luciContext
	if err = json.Unmarshal(b, &ctx); err != nil {
		return nil, fmt.Errorf("failed to load LUCI_CONTEXT=%q: %w", path, err)
	}
	// We are clearly running inside a LUCI_CONTEXT luciexe environment but rdb
	// stream was not started. Hard fail since it means we need to fix the recipe.
	if ctx.ResultDB.CurrentInvocation.Name == "" || ctx.ResultSink.AuthToken == "" || ctx.ResultSink.ResultSinkAddr == "" {
		return nil, fmt.Errorf("resultdb is enabled but not resultsink for invocation %s. Make sure shac is run under \"rdb stream\"", ctx.ResultDB.CurrentInvocation.Name)
	}
	return &ctx.ResultSink, nil
}
