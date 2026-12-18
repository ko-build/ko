// Copyright 2026 ko Build Authors All Rights Reserved.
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

package options_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/ko/pkg/commands/options"
)

func TestEnumerateFiles(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a.yaml", "b.yml", "c.json", "d.txt", "sub/e.yml"} {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct {
		name      string
		filenames []string
		recursive bool
		want      []string
	}{{
		name:      "directory",
		filenames: []string{dir},
		want:      []string{"a.yaml", "b.yml", "c.json"},
	}, {
		name:      "recursive directory",
		filenames: []string{dir},
		recursive: true,
		want:      []string{"a.yaml", "b.yml", "c.json", "sub/e.yml"},
	}, {
		name:      "explicit file with any extension",
		filenames: []string{filepath.Join(dir, "d.txt")},
		want:      []string{"d.txt"},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for f := range options.EnumerateFiles(&options.FilenameOptions{Filenames: tc.filenames, Recursive: tc.recursive}) {
				rel, err := filepath.Rel(dir, f)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, filepath.ToSlash(rel))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("EnumerateFiles() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEnumerateFilesSymlinks(t *testing.T) {
	dir := t.TempDir()
	write := func(f string) {
		t.Helper()
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(filepath.Join(dir, target), filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks not supported: %v", err)
		}
	}

	write("root/a.yaml")
	write("outside/b.yaml")
	write("outside/nested/c.yml")
	link("outside", "root/linked")
	// Loops: a link back to an ancestor, and two directories linking to each other.
	link("root", "root/loop")
	link("outside", "outside/self")

	for _, tc := range []struct {
		name      string
		recursive bool
		want      []string
	}{{
		name: "non-recursive ignores symlinked directories",
		want: []string{"root/a.yaml"},
	}, {
		name:      "recursive follows symlinked directories and breaks loops",
		recursive: true,
		want: []string{
			"root/a.yaml",
			"root/linked/b.yaml",
			"root/linked/nested/c.yml",
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for f := range options.EnumerateFiles(&options.FilenameOptions{Filenames: []string{filepath.Join(dir, "root")}, Recursive: tc.recursive}) {
				rel, err := filepath.Rel(dir, f)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, filepath.ToSlash(rel))
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("EnumerateFiles() = %v, want %v", got, tc.want)
			}
		})
	}
}
