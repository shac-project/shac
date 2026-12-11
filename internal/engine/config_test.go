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
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/encoding/prototext"
)

func TestDocument_Validate(t *testing.T) {
	t.Parallel()
	const validSHA = "0123456789abcdef0123456789abcdef01234567"
	const shaErr = "version must be a 40-character lowercase hex commit SHA"
	data := []struct {
		in  string
		err string
	}{
		{
			"allowed_findings_properties {\n" +
				"  properties { name: \"alice\" }\n" +
				"  properties { name: \"alice\" }\n" +
				"}\n",
			"cannot contain duplicate property name in allowed_findings_properties: alice",
		},
		// Dependency.validate().
		{
			"requirements {\n" +
				"  direct {\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: url must be set",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: url is invalid: a path is required",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: version must be set",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    alias: \"example.com/bar\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: alias is invalid",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"v1.0.0\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"pull/12/head\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"refs/changes/45/12345/12\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"0123456789ABCDEF0123456789abcdef01234567\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"0123456\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"--all\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"vendor_path: \"vendor\"\n" +
				"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"  }\n" +
				"}\n",
			"",
		},
		{
			"vendor_path: \"vendor\"\n" +
				"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"v1.0.0\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    alias: \"bar\"\n" +
				"    local_path: \"third_party/bar/src\"\n" +
				"  }\n" +
				"}\n",
			"",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"../../third_party/bar/src\"\n" +
				"  }\n" +
				"}\n",
			"",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"third_party/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"third_party/bar\"\n" +
				"    version: \"v1.0.0\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: " + shaErr,
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"/abs/path\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: local_path /abs/path must be a relative slash-separated path",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"C:/abs/path\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: local_path C:/abs/path must be a relative slash-separated path",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"third_party\\\\bar\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: local_path third_party\\bar must be a relative slash-separated path",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"third_party/bar/\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: local_path third_party/bar/ is not clean",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    local_path: \"a/../b\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #1: local_path a/../b is not clean",
		},

		// Document.Validate()
		{
			"",
			"",
		},
		{
			"vendor_path: \"\"\n",
			"",
		},
		{
			"vendor_path: \"foo\"\n",
			"",
		},
		{
			"vars: [\n" +
				"{\n" +
				"name: \"\"\n" +
				"default: \"foo\"\n" +
				"}\n" +
				"]\n",
			"vars cannot have empty names",
		},
		{
			"min_shac_version: \"1000\"\n",
			func() string {
				return fmt.Sprintf(
					"min_shac_version specifies unsupported version \"1000\", running %s",
					Version,
				)
			}(),
		},
		{
			"min_shac_version: \"1.2.c\"\n",
			"min_shac_version is invalid",
		},
		{
			"min_shac_version: \"1.2.3.4\"\n",
			"min_shac_version is invalid",
		},
		{
			"vendor_path: \"foo/../bar\"\n",
			"vendor_path foo/../bar is not clean",
		},
		{
			"requirements {\n" +
				"  indirect {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"cannot have indirect dependency without direct one",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #2: example.com/bar was already listed",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"  indirect {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"indirect require block #1: example.com/bar was already listed",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"  indirect {\n" +
				"  }\n" +
				"}\n",
			"indirect require block #1: url must be set",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    alias: \"hi\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"  direct {\n" +
				"    url: \"example.com/foo\"\n" +
				"    alias: \"hi\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"direct require block #2: alias hi was already listed",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    alias: \"hi\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"  indirect {\n" +
				"    url: \"example.com/foo\"\n" +
				"    alias: \"hi\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"indirect require block #1: alias hi was already listed",
		},
		{
			"requirements {\n" +
				"  direct {\n" +
				"    url: \"example.com/bar\"\n" +
				"    version: \"" + validSHA + "\"\n" +
				"  }\n" +
				"}\n",
			"",
		},
	}
	for i, l := range data {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			t.Log(l.in)
			doc := Document{}
			if err := prototext.Unmarshal([]byte(l.in), &doc); err != nil {
				t.Fatal(err)
			}
			if err := doc.Validate(); err != nil {
				if diff := cmp.Diff(l.err, err.Error()); diff != "" {
					t.Fatalf("mismatch (-want +got):\n%s", diff)
				}
			} else if l.err != "" {
				t.Fatal("expected error")
			}
		})
	}
}

func TestCleanURL(t *testing.T) {
	t.Parallel()
	data := []struct {
		in   string
		want string
		err  error
	}{
		{
			"example.com/foo",
			"https://example.com/foo",
			nil,
		},
		{
			".foo:",
			"",
			errors.New("parse \".foo:\": first path segment in URL cannot contain colon"),
		},
		{
			"example.com",
			"",
			errors.New("a path is required"),
		},
		{
			"https://foo",
			"",
			errors.New("unexpected scheme for https://foo"),
		},
		{
			"foo?bar",
			"",
			errors.New("unexpected query for foo?bar"),
		},
		{
			"example.com/foo?",
			"",
			errors.New("unexpected query for example.com/foo?"),
		},
		{
			"foo#",
			"",
			errors.New("unclean url foo#"),
		},
		{
			"foo#bar",
			"",
			errors.New("unexpected fragment for foo#bar"),
		},
		{
			"example.com/../../etc",
			"",
			errors.New("unclean url example.com/../../etc"),
		},
		{
			"example.com/foo/./bar",
			"",
			errors.New("unclean url example.com/foo/./bar"),
		},
		{
			"example.com/foo\\bar",
			"",
			errors.New("unclean url example.com/foo\\bar"),
		},
		{
			"//../foo",
			"",
			errors.New("unclean url //../foo"),
		},
		{
			"//example.com/foo",
			"",
			errors.New("unclean url //example.com/foo"),
		},
		{
			"../foo",
			"",
			errors.New("unclean url ../foo"),
		},
		{
			"./foo",
			"",
			errors.New("unclean url ./foo"),
		},
		{
			"example.com/foo/",
			"",
			errors.New("unclean url example.com/foo/"),
		},
		{
			"example.com//foo",
			"",
			errors.New("unclean url example.com//foo"),
		},
		{
			"example.com/a//b",
			"",
			errors.New("unclean url example.com/a//b"),
		},
		{
			"user@example.com/foo",
			"",
			errors.New("unclean url user@example.com/foo"),
		},
		{
			"@example.com/foo",
			"",
			errors.New("unclean url @example.com/foo"),
		},
	}
	for i := range data {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			got, err := cleanURL(data[i].in)
			if !errEqual(data[i].err, err) {
				t.Errorf("mismatch:\nwant: %s\ngot:  %s", data[i].err, err)
			}
			if diff := cmp.Diff(data[i].want, got); diff != "" {
				t.Errorf("mismatch (-want +got):\n%s", diff)
			}
		})
	}
}
