// Copyright 2026 The Shac Authors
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
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// shacEdit implements native function shac.edit().
//
// Signature: shac.edit(replacement, *, line=None, col=None, end_line=None, end_col=None).
//
// Make sure to update //doc/stdlib.star whenever this function is modified.
func shacEdit(ctx context.Context, s *shacState, name string, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("got %d positional arguments, want at most 1", len(args))
	}
	var argreplacement starlark.String
	var argline positiveInt
	var argcol positiveInt
	var argendLine positiveInt
	var argendCol positiveInt
	if err := starlark.UnpackArgs(name, args, kwargs,
		"replacement", &argreplacement,
		"line??", &argline,
		"col??", &argcol,
		"end_line??", &argendLine,
		"end_col??", &argendCol,
	); err != nil {
		return nil, err
	}
	span, err := validateSpan(Span{
		Start: Cursor{
			Line: int(argline),
			Col:  int(argcol),
		},
		End: Cursor{
			Line: int(argendLine),
			Col:  int(argendCol),
		},
	})
	if err != nil {
		return nil, err
	}
	// Normalize end_line = line for any line-scoped edit so
	// shac.edit("foo", line = 1) and shac.edit("foo", line = 1, end_line = 1)
	// have identical attributes, hashes, and value equality.
	if span.Start.Line > 0 && span.End.Line == 0 {
		span.End.Line = span.Start.Line
	}
	return &edit{
		e: Edit{
			Span:        span,
			Replacement: string(argreplacement),
		},
	}, nil
}

// positiveInt unpacks a strictly positive (>= 1) Starlark int that fits in a Go
// int. Paired with "??" in starlark.UnpackArgs, omitted and None arguments
// leave the value as 0 while explicit 0, negative integers, non-int types
// (including bool and float), and overflowing integers are rejected.
type positiveInt int

var _ starlark.Unpacker = (*positiveInt)(nil)

func (p *positiveInt) Unpack(v starlark.Value) error {
	i, ok := v.(starlark.Int)
	if !ok {
		return fmt.Errorf("got %s, want int", v.Type())
	}
	if i.Sign() <= 0 {
		return fmt.Errorf("got %s, lines and columns are 1-based", i)
	}
	i64, ok := i.Int64()
	const maxInt = int64(int(^uint(0) >> 1))
	if !ok || i64 > maxInt {
		return fmt.Errorf("got %s, integer overflow", i)
	}
	*p = positiveInt(i64)
	return nil
}

// edit represents an immutable file edit as returned by shac.edit().
type edit struct {
	e Edit
}

var (
	_ starlark.Value      = (*edit)(nil)
	_ starlark.Comparable = (*edit)(nil)
	_ starlark.HasAttrs   = (*edit)(nil)
)

func (e *edit) String() string {
	var parts []string
	if e.e.Span.Start.Line > 0 {
		parts = append(parts, fmt.Sprintf("line = %d", e.e.Span.Start.Line))
	}
	if e.e.Span.Start.Col > 0 {
		parts = append(parts, fmt.Sprintf("col = %d", e.e.Span.Start.Col))
	}
	if e.e.Span.End.Line > 0 {
		parts = append(parts, fmt.Sprintf("end_line = %d", e.e.Span.End.Line))
	}
	if e.e.Span.End.Col > 0 {
		parts = append(parts, fmt.Sprintf("end_col = %d", e.e.Span.End.Col))
	}
	parts = append(parts, fmt.Sprintf("replacement = %s", starlark.String(e.e.Replacement).String()))
	return "shac.edit(" + strings.Join(parts, ", ") + ")"
}

func (e *edit) Type() string {
	return "shac.edit"
}

func (e *edit) Truth() starlark.Bool {
	return true
}

func (e *edit) Freeze() {}

func (e *edit) Hash() (uint32, error) {
	return starlark.Tuple{
		starlark.MakeInt(e.e.Span.Start.Line),
		starlark.MakeInt(e.e.Span.Start.Col),
		starlark.MakeInt(e.e.Span.End.Line),
		starlark.MakeInt(e.e.Span.End.Col),
		starlark.String(e.e.Replacement),
	}.Hash()
}

func (e *edit) CompareSameType(op syntax.Token, y starlark.Value, depth int) (bool, error) {
	other := y.(*edit)
	switch op {
	case syntax.EQL:
		return e.e == other.e, nil
	case syntax.NEQ:
		return e.e != other.e, nil
	default:
		return false, fmt.Errorf("%s %s %s not implemented", e.Type(), op, other.Type())
	}
}

func optionalIntAttr(n int) starlark.Value {
	if n == 0 {
		return starlark.None
	}
	return starlark.MakeInt(n)
}

func (e *edit) Attr(name string) (starlark.Value, error) {
	switch name {
	case "col":
		return optionalIntAttr(e.e.Span.Start.Col), nil
	case "end_col":
		return optionalIntAttr(e.e.Span.End.Col), nil
	case "end_line":
		return optionalIntAttr(e.e.Span.End.Line), nil
	case "line":
		return optionalIntAttr(e.e.Span.Start.Line), nil
	case "replacement":
		return starlark.String(e.e.Replacement), nil
	default:
		return nil, nil
	}
}

func (e *edit) AttrNames() []string {
	return []string{"col", "end_col", "end_line", "line", "replacement"}
}

// parseEdits strictly unpacks a Starlark list or tuple of shac.edit values.
func parseEdits(v starlark.Value) ([]Edit, error) {
	var n int
	var index func(int) starlark.Value
	switch seq := v.(type) {
	case *starlark.List:
		n = seq.Len()
		index = seq.Index
	case starlark.Tuple:
		n = seq.Len()
		index = seq.Index
	default:
		return nil, fmt.Errorf("for parameter \"edits\": got %s, want list or tuple of shac.edit", v.Type())
	}
	out := make([]Edit, n)
	for i := range n {
		elem := index(i)
		ed, ok := elem.(*edit)
		if !ok {
			return nil, fmt.Errorf("for parameter \"edits\": element %d: got %s, want shac.edit", i, elem.Type())
		}
		out[i] = ed.e
	}
	return out, nil
}

// editPos represents a normalized boundary position for overlap detection.
// eol=true denotes end-of-line (+infinity column on that line).
type editPos struct {
	line int
	eol  bool
	col  int
}

func compareEditPos(a, b editPos) int {
	if c := cmp.Compare(a.line, b.line); c != 0 {
		return c
	}
	if a.eol != b.eol {
		if a.eol {
			return 1
		}
		return -1
	}
	return cmp.Compare(a.col, b.col)
}

// validateNonOverlappingEdits rejects any pair of overlapping edits (including
// a whole-file edit combined with any other edit, overlapping line/col ranges,
// and two zero-length insertions at the exact same position). Adjacent disjoint
// spans such as [1:1, 1:5) and [1:5, 1:10), or [1:1, 1:5) and [1:5, 1:5), are
// allowed.
func validateNonOverlappingEdits(edits []Edit) error {
	if len(edits) <= 1 {
		return nil
	}
	type normEdit struct {
		start editPos
		end   editPos
		span  Span
	}
	norm := make([]normEdit, len(edits))
	for i, e := range edits {
		s := e.Span
		if s.Start.Line == 0 {
			return errors.New("for parameter \"edits\": overlapping edits (whole-file edit cannot be combined with other edits)")
		}
		endLine := s.End.Line
		if endLine == 0 {
			endLine = s.Start.Line
		}
		norm[i] = normEdit{
			start: editPos{
				line: s.Start.Line,
				col:  max(s.Start.Col, 1),
			},
			end: editPos{
				line: endLine,
				eol:  s.End.Col == 0,
				col:  s.End.Col,
			},
			span: s,
		}
	}
	slices.SortFunc(norm, func(a, b normEdit) int {
		return cmp.Or(compareEditPos(a.start, b.start), compareEditPos(a.end, b.end))
	})
	for i := range len(norm) - 1 {
		a, b := norm[i], norm[i+1]
		if compareEditPos(a.end, b.start) > 0 || (a.start == a.end && b.start == b.end && a.start == b.start) {
			return fmt.Errorf("for parameter \"edits\": overlapping edits (%s and %s)", formatEditSpan(a.span), formatEditSpan(b.span))
		}
	}
	return nil
}

func formatEditSpan(s Span) string {
	if s.Start.Line == 0 {
		return "whole file"
	}
	if s.Start.Col == 0 {
		if s.End.Line > 0 && s.End.Line != s.Start.Line {
			return fmt.Sprintf("lines %d-%d", s.Start.Line, s.End.Line)
		}
		return fmt.Sprintf("line %d", s.Start.Line)
	}
	endLine := s.End.Line
	if endLine == 0 {
		endLine = s.Start.Line
	}
	if s.End.Col == 0 {
		return fmt.Sprintf("%d:%d-%d:eol", s.Start.Line, s.Start.Col, endLine)
	}
	return fmt.Sprintf("%d:%d-%d:%d", s.Start.Line, s.Start.Col, endLine, s.End.Col)
}
