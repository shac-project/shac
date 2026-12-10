# Copyright 2026 The Shac Authors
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

def cb(ctx):
    for f in ctx.scm.affected_files():
        # Formatters often look for config files next to the file.
        if not ctx.io.stat(f.rsplit("/", 1)[0] + "/sibling.txt"):
            fail("sibling.txt is missing")

        # Read the file in a subprocess, like a formatter would.
        content = ctx.os.exec(
            ["go", "run", "print_file.go", f],
            env = {"CGO_ENABLED": "0", "GOPACKAGESDRIVER": "off"},
        ).wait().stdout
        if content != str(ctx.io.read_file(f)):
            fail("subprocess and ctx.io.read_file() saw different contents")
        if content != content.upper():
            ctx.emit.finding(
                level = "error",
                filepath = f,
                message = "not uppercase",
                replacements = [content.upper()],
            )

shac.register_check(shac.check(cb, formatter = True))
