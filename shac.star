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

"""Checks for shac itself

This file will evolve as new shac functionality is being added.
"""

load("@checks-go", "gofix", "gofmt", "govet")
load("@generic-checks//ifttt.star", "ifttt")
load("//checks/buildifier.star", "buildifier")
load("//checks/check_doc.star", "check_docs")
load("//checks/go.star", "gosec", "ineffassign", "no_fork_without_lock", "shadow", "staticcheck")
load("//checks/licenses.star", "check_license_headers")
load("//checks/misc.star", "check_commit_subject_length", "new_todos", "suggest_version_bump")

shac.register_check(buildifier)
shac.register_check(check_commit_subject_length)
shac.register_check(check_docs)
shac.register_check(check_license_headers)
shac.register_check(gofix.with_args(mod = "vendor"))
shac.register_check(gofmt)
shac.register_check(gosec)
shac.register_check(govet.with_args(
    # `go vet` has a lot of overlap with other linters, only include
    # analyzers that aren't enforced by the other linters.
    analyzers = [
        "copylocks",
        "unusedresult",
    ],
    mod = "vendor",
))
shac.register_check(ifttt)
shac.register_check(ineffassign)
shac.register_check(new_todos)
shac.register_check(no_fork_without_lock)
shac.register_check(shadow)
shac.register_check(staticcheck)
shac.register_check(suggest_version_bump)
