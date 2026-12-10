// Copyright 2022 ko Build Authors All Rights Reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//    http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package sbom

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"
	"unicode"
)

var spdxIDChars = regexp.MustCompile(`^[a-zA-Z0-9.-]+$`)

func modulePackageName(mod *debug.Module) string {
	id := strings.ReplaceAll(mod.Path, "/", ".") + "-" + mod.Version
	// Replacing "/" with "." is ambiguous when a path element after the
	// first contains a ".": example.com/foo.bar and example.com/foo/bar
	// would both become example.com.foo.bar. A "-" in the version is
	// likewise ambiguous with the "-" separating path and version.
	// Hash those, like IDs with characters SPDX does not allow.
	first, rest, _ := strings.Cut(mod.Path, "/")
	if spdxIDChars.MatchString(id) && strings.Contains(first, ".") && !strings.Contains(rest, ".") && !strings.Contains(mod.Version, "-") {
		return "SPDXRef-Package-" + id
	}

	// Hash the original fields under a separate prefix to avoid colliding
	// with IDs formed from valid module names or OCI digests.
	digest := sha256.Sum256([]byte(mod.Path + "\x00" + mod.Version))
	return fmt.Sprintf("SPDXRef-GoModule-%x", digest)
}

func goRef(mod *debug.Module) string {
	path := mod.Path
	// Try to lowercase the first 2 path elements to comply with spec
	// https://github.com/package-url/purl-spec/blob/master/PURL-TYPES.rst#golang
	p := strings.Split(path, "/")
	if len(p) > 2 {
		path = strings.Join(
			append(
				[]string{strings.ToLower(p[0]), strings.ToLower(p[1])},
				p[2:]...,
			), "/",
		)
	}
	return fmt.Sprintf("pkg:golang/%s@%s?type=module", path, mod.Version)
}

// massageGoVersionM massages the output of `go version -m` into a form that
// can be consumed by ParseBuildInfo.
//
// `go version -m` adds a line at the beginning of its output, and tabs at the
// beginning of every line, that ParseBuildInfo doesn't like.
func massageGoVersionM(b []byte) ([]byte, error) {
	var out bytes.Buffer
	scanner := bufio.NewScanner(bytes.NewReader(b))
	if !scanner.Scan() {
		// Input was malformed, and doesn't contain any newlines (it
		// may even be empty). This seems to happen on Windows
		// (https://github.com/ko-build/ko/issues/535) and in unit tests.
		// Just proceed with an empty output for now, and SBOMs will be empty.
		// TODO: This should be an error.
		return nil, nil
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("malformed input: %w", err)
	}
	for scanner.Scan() {
		// NOTE: debug.ParseBuildInfo relies on trailing tabs.
		line := strings.TrimLeftFunc(scanner.Text(), unicode.IsSpace)
		fmt.Fprintln(&out, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
