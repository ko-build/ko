// Copyright 2018 ko Build Authors All Rights Reserved.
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

package options

import (
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/spf13/cobra"
)

// FilenameOptions is from pkg/kubectl.
type FilenameOptions struct {
	Filenames []string
	Recursive bool
}

func AddFileArg(cmd *cobra.Command, fo *FilenameOptions) {
	// From pkg/kubectl
	cmd.Flags().StringSliceVarP(&fo.Filenames, "filename", "f", fo.Filenames,
		"Filename, directory, or URL to files to use to create the resource")
	cmd.Flags().BoolVarP(&fo.Recursive, "recursive", "R", fo.Recursive,
		"Process the directory used in -f, --filename recursively. Useful when you want to manage related manifests organized within the same directory.")
}

// Based heavily on pkg/kubectl
func EnumerateFiles(fo *FilenameOptions) chan string {
	files := make(chan string)
	go func() {
		// When we're done enumerating files, close the channel
		defer close(files)
		for _, paths := range fo.Filenames {
			// Just pass through '-' as it is indicative of stdin.
			if paths == "-" {
				files <- paths
				continue
			}
			// For each of the "filenames" we are passed (file or directory) start a
			// "Walk" to enumerate all of the contained files recursively.
			err := walk(paths, paths, fo.Recursive, nil, func(path string) {
				files <- path
			})
			if err != nil {
				log.Fatalf("Error enumerating files: %v", err)
			}
		}
	}()
	return files
}

// walk enumerates the files at path, following symlinks (including symlinked
// directories). root is the path originally passed by the user, which is
// always emitted regardless of its extension. ancestors holds the resolved
// paths of the directories currently being walked, so that a symlink pointing
// back to one of them is skipped instead of looping forever.
func walk(root, path string, recursive bool, ancestors []string, emit func(string)) error {
	// os.Stat follows symlinks, unlike the os.Lstat used by filepath.Walk.
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}

	if !fi.IsDir() {
		// Don't check extension if the filepath was passed explicitly
		if path != root {
			switch filepath.Ext(path) {
			case ".json", ".yaml", ".yml":
				// Process these.
			default:
				return nil
			}
		}
		emit(path)
		return nil
	}

	// Skip directories other than the one we were asked to process, unless we
	// are in recursive mode.
	if path != root && !recursive {
		return nil
	}

	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if slices.Contains(ancestors, real) {
		// Symlink loop: this directory is already being walked.
		return nil
	}
	ancestors = append(ancestors, real)

	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		if err := walk(root, filepath.Join(path, name), recursive, ancestors, emit); err != nil {
			return err
		}
	}
	return nil
}
