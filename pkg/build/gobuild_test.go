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

package build

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/google/ko/pkg/internal/gittesting"
	specsv1 "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/sigstore/cosign/v3/pkg/oci"
	"github.com/stretchr/testify/require"
)

func repoRootDir() (string, error) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		return "", fmt.Errorf("could not get current filename")
	}
	basepath := filepath.Dir(filename)
	repoDir := filepath.Join(basepath, "..", "..")
	return filepath.Rel(basepath, repoDir)
}

func TestGoBuildQualifyImport(t *testing.T) {
	base, err := random.Image(1024, 1)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}

	repoDir, err := repoRootDir()
	if err != nil {
		t.Fatalf("could not get Git repository root directory")
	}

	tests := []struct {
		description         string
		rawImportpath       string
		dir                 string
		qualifiedImportpath string
		expectError         bool
	}{
		{
			description:         "strict qualified import path",
			rawImportpath:       "ko://github.com/google/ko",
			dir:                 "",
			qualifiedImportpath: "ko://github.com/google/ko",
			expectError:         false,
		},
		{
			description:         "strict qualified import path in subdirectory of go.mod",
			rawImportpath:       "ko://github.com/google/ko/test",
			dir:                 "",
			qualifiedImportpath: "ko://github.com/google/ko/test",
			expectError:         false,
		},
		{
			description:         "non-strict qualified import path",
			rawImportpath:       "github.com/google/ko",
			dir:                 "",
			qualifiedImportpath: "ko://github.com/google/ko",
			expectError:         false,
		},
		{
			description:         "non-strict local import path in repository root directory",
			rawImportpath:       "./test",
			dir:                 repoDir,
			qualifiedImportpath: "ko://github.com/google/ko/test",
			expectError:         false,
		},
		{
			description:         "non-strict local import path in subdirectory",
			rawImportpath:       ".",
			dir:                 filepath.Join(repoDir, "test"),
			qualifiedImportpath: "ko://github.com/google/ko/test",
			expectError:         false,
		},
		{
			description:         "non-existent non-strict local import path",
			rawImportpath:       "./does-not-exist",
			dir:                 "/",
			qualifiedImportpath: "should return error",
			expectError:         true,
		},
	}
	for _, test := range tests {
		t.Run(test.description, func(t *testing.T) {
			ng, err := NewGo(context.Background(), test.dir, WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return nil, base, nil }))
			if err != nil {
				t.Fatalf("NewGo() = %v", err)
			}
			gotImportpath, err := ng.QualifyImport(test.rawImportpath)
			if err != nil && test.expectError {
				return
			}
			if err != nil && !test.expectError {
				t.Errorf("QualifyImport(dir=%q)(%q) was error (%v), want nil error", test.dir, test.rawImportpath, err)
			}
			if err == nil && test.expectError {
				t.Errorf("QualifyImport(dir=%q)(%q) was nil error, want non-nil error", test.dir, test.rawImportpath)
			}
			if gotImportpath != test.qualifiedImportpath {
				t.Errorf("QualifyImport(dir=%q)(%q) = (%q, nil), want (%q, nil)", test.dir, test.rawImportpath, gotImportpath, test.qualifiedImportpath)
			}
		})
	}
}

var baseRef = name.MustParseReference("all.your/base")

func TestGoBuildIsSupportedRef(t *testing.T) {
	base, err := random.Image(1024, 3)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}

	ng, err := NewGo(context.Background(), "", WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return nil, base, nil }))
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	// Supported import paths.
	for _, importpath := range []string{
		"ko://github.com/google/ko", // ko can build itself.
	} {
		t.Run(importpath, func(t *testing.T) {
			if err := ng.IsSupportedReference(importpath); err != nil {
				t.Errorf("IsSupportedReference(%q) = (%v), want nil", importpath, err)
			}
		})
	}

	// Unsupported import paths.
	for _, importpath := range []string{
		"ko://github.com/google/ko/pkg/build",       // not a command.
		"ko://github.com/google/ko/pkg/nonexistent", // does not exist.
	} {
		t.Run(importpath, func(t *testing.T) {
			if err := ng.IsSupportedReference(importpath); err == nil {
				t.Errorf("IsSupportedReference(%v) = nil, want error", importpath)
			}
		})
	}
}

func TestGoBuildIsSupportedRefWithModules(t *testing.T) {
	base, err := random.Image(1024, 3)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}

	opts := []Option{
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
	}

	ng, err := NewGo(context.Background(), "", opts...)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	// Supported import paths.
	for _, importpath := range []string{
		"ko://github.com/google/ko/test",         // ko can build the test package.
		"ko://github.com/go-training/helloworld", // ko can build commands in dependent modules
	} {
		t.Run(importpath, func(t *testing.T) {
			if err := ng.IsSupportedReference(importpath); err != nil {
				t.Errorf("IsSupportedReference(%q) = (%v), want nil", err, importpath)
			}
		})
	}

	// Unsupported import paths.
	for _, importpath := range []string{
		"ko://github.com/google/ko/pkg/build",       // not a command.
		"ko://github.com/google/ko/pkg/nonexistent", // does not exist.
		"ko://github.com/google/go-github",          // not in this module.
	} {
		t.Run(importpath, func(t *testing.T) {
			if err := ng.IsSupportedReference(importpath); err == nil {
				t.Errorf("IsSupportedReference(%v) = nil, want error", importpath)
			}
		})
	}
}

// writeModule writes the files, keyed by slash-separated path, to a new module
// called example.com/app and returns its directory.
func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	files["go.mod"] = "module example.com/app\n\ngo 1.21\n"
	for name, content := range files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatalf("MkdirAll() = %v", err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatalf("WriteFile() = %v", err)
		}
	}
	return dir
}

func TestGoBuildIsSupportedRefBuildConstraints(t *testing.T) {
	base, err := random.Image(1024, 3)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}

	notHost := "//go:build !" + runtime.GOOS + "\n\n"
	dir := writeModule(t, map[string]string{
		"cmd/otheros/main.go":    notHost + "package main\n\nfunc main() {}\n",
		"cmd/tagged/main.go":     "//go:build sometag\n\npackage main\n\nfunc main() {}\n",
		"pkg/otheros/lib.go":     notHost + "package otheros\n",
		"pkg/gen/lib.go":         "package gen\n",
		"pkg/gen/gen.go":         "//go:build ignore\n\npackage main\n\nfunc main() {}\n",
		"pkg/onlytest/x_test.go": notHost + "package main\n",
	})

	ng, err := NewGo(context.Background(), dir, WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }))
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	for _, test := range []struct {
		importpath string
		wantErr    string // empty if the reference is supported
	}{
		{importpath: "ko://example.com/app/cmd/otheros"},
		{importpath: "ko://example.com/app/cmd/tagged"},
		{importpath: "ko://example.com/app/pkg/otheros", wantErr: "build constraints exclude all Go files"},
		{importpath: "ko://example.com/app/pkg/gen", wantErr: "importpath is not `package main`"},
		{importpath: "ko://example.com/app/pkg/onlytest", wantErr: "error loading package"},
		{importpath: "ko://example.com/app/cmd/nonexistent", wantErr: "example.com/app/cmd/nonexistent"},
	} {
		t.Run(test.importpath, func(t *testing.T) {
			err := ng.IsSupportedReference(test.importpath)
			if test.wantErr == "" {
				if err != nil {
					t.Errorf("IsSupportedReference(%q) = %v, want nil", test.importpath, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Errorf("IsSupportedReference(%q) = %v, want error containing %q", test.importpath, err, test.wantErr)
			}
		})
	}
}

func TestKodataPathBuildConstraints(t *testing.T) {
	dir := writeModule(t, map[string]string{
		"cmd/otheros/main.go":          "//go:build !" + runtime.GOOS + "\n\npackage main\n\nfunc main() {}\n",
		"cmd/otheros/kodata/hello.txt": "hello\n",
	})

	got, err := (&gobuild{dir: dir}).kodataPath(newRef("ko://example.com/app/cmd/otheros"))
	if err != nil {
		t.Fatalf("kodataPath() = %v", err)
	}
	if _, err := os.Stat(filepath.Join(got, "hello.txt")); err != nil {
		t.Errorf("kodataPath() = %q, want the package's kodata directory: %v", got, err)
	}
}

func TestBuildEnv(t *testing.T) {
	tests := []struct {
		description  string
		platform     v1.Platform
		osEnv        []string
		buildEnv     []string
		expectedEnvs map[string]string
	}{{
		description: "defaults",
		platform: v1.Platform{
			OS:           "linux",
			Architecture: "amd64",
		},
		expectedEnvs: map[string]string{
			"GOOS":        "linux",
			"GOARCH":      "amd64",
			"CGO_ENABLED": "0",
		},
	}, {
		description: "build override a system value",
		osEnv:       []string{"CGO_ENABLED=0"},
		buildEnv:    []string{"CGO_ENABLED=1"},
		expectedEnvs: map[string]string{
			"CGO_ENABLED": "1",
		},
	}, {
		description: "override an envvar and add an envvar",
		osEnv:       []string{"CGO_ENABLED=0"},
		buildEnv:    []string{"CGO_ENABLED=1", "GOPRIVATE=git.internal.example.com,source.developers.google.com"},
		expectedEnvs: map[string]string{
			"CGO_ENABLED": "1",
			"GOPRIVATE":   "git.internal.example.com,source.developers.google.com",
		},
	}, {
		description: "arm variant",
		platform: v1.Platform{
			Architecture: "arm",
			Variant:      "v7",
		},
		expectedEnvs: map[string]string{
			"GOARCH": "arm",
			"GOARM":  "7",
		},
	}, {
		// GOARM is ignored for arm64.
		description: "arm64 variant",
		platform: v1.Platform{
			Architecture: "arm64",
			Variant:      "v8",
		},
		expectedEnvs: map[string]string{
			"GOARCH": "arm64",
			"GOARM":  "",
		},
	}, {
		description: "amd64 variant",
		platform: v1.Platform{
			Architecture: "amd64",
			Variant:      "v3",
		},
		expectedEnvs: map[string]string{
			"GOARCH":  "amd64",
			"GOAMD64": "v3",
		},
	}}
	for _, test := range tests {
		t.Run(test.description, func(t *testing.T) {
			env, err := buildEnv(test.platform, test.osEnv, test.buildEnv)
			if err != nil {
				t.Fatalf("unexpected error running buildEnv(): %v", err)
			}
			envs := map[string]string{}
			for _, e := range env {
				split := strings.SplitN(e, "=", 2)
				envs[split[0]] = split[1]
			}
			for key, val := range test.expectedEnvs {
				if envs[key] != val {
					t.Errorf("buildEnv(): expected %s=%s, got %s=%s", key, val, key, envs[key])
				}
			}
		})
	}
}

func TestBuildEnvRejectsToolexecInGOFLAGS(t *testing.T) {
	tests := []struct {
		description string
		buildEnv    []string
		shouldErr   bool
	}{{
		description: "GOFLAGS with -toolexec should be rejected",
		buildEnv:    []string{"GOFLAGS=-toolexec=id"},
		shouldErr:   true,
	}, {
		description: "GOFLAGS with --toolexec should be rejected",
		buildEnv:    []string{"GOFLAGS=--toolexec=id"},
		shouldErr:   true,
	}, {
		description: "GOFLAGS with -toolexec and other flags should be rejected",
		buildEnv:    []string{"GOFLAGS=-v -toolexec=id"},
		shouldErr:   true,
	}, {
		description: "GOFLAGS without toolexec should be allowed",
		buildEnv:    []string{"GOFLAGS=-v -count=1"},
		shouldErr:   false,
	}, {
		description: "non-GOFLAGS env vars should be allowed",
		buildEnv:    []string{"CGO_ENABLED=1"},
		shouldErr:   false,
	}}
	for _, test := range tests {
		t.Run(test.description, func(t *testing.T) {
			platform := v1.Platform{OS: "linux", Architecture: "amd64"}
			_, err := buildEnv(platform, nil, test.buildEnv)
			if test.shouldErr && err == nil {
				t.Error("buildEnv(): expected error for GOFLAGS with toolexec, got nil")
			}
			if !test.shouldErr && err != nil {
				t.Errorf("buildEnv(): unexpected error: %v", err)
			}
		})
	}
}

func TestGoEnv(t *testing.T) {
	goVars, err := goenv(context.TODO())
	require.NoError(t, err)

	// Just check some basic values.
	require.Equal(t, runtime.GOOS, goVars["GOOS"])
	require.Equal(t, runtime.GOARCH, goVars["GOARCH"])
}

func TestGoEnvQuotedValue(t *testing.T) {
	// "go env" quotes values for the shell and escapes an embedded single
	// quote as '\''. The value must come back exactly as it was set.
	gopath := filepath.Join(t.TempDir(), "o'brien", "go")
	t.Setenv("GOPATH", gopath)

	goVars, err := goenv(context.TODO())
	require.NoError(t, err)
	require.Equal(t, gopath, goVars["GOPATH"])
}

func TestCreateTemplateData(t *testing.T) {
	t.Run("empty creation time", func(t *testing.T) {
		params, err := createTemplateData(context.TODO(), buildContext{dir: t.TempDir()})
		require.NoError(t, err)

		// Make sure the date was set to time.Now().
		actualDateStr := params["Date"].(string)
		actualDate, err := time.Parse(time.RFC3339, actualDateStr)
		require.NoError(t, err)
		if time.Since(actualDate) > time.Minute {
			t.Fatalf("expected date to be now, but was %v", actualDate)
		}

		// Check the timestamp.
		actualTimestampSec := params["Timestamp"].(int64)
		actualTimestamp := time.Unix(actualTimestampSec, 0).UTC()
		expectedTimestamp := actualDate.Truncate(time.Second).UTC()
		require.Equal(t, expectedTimestamp, actualTimestamp)
	})

	t.Run("creation time", func(t *testing.T) {
		// Create a reference time for use as a creation time.
		expectedTime, err := time.Parse(time.RFC3339, "2012-11-01T22:08:00Z")
		require.NoError(t, err)

		params, err := createTemplateData(context.TODO(), buildContext{
			creationTime: v1.Time{Time: expectedTime},
			dir:          t.TempDir(),
		})
		require.NoError(t, err)

		// Check the date.
		actualDateStr := params["Date"].(string)
		actualDate, err := time.Parse(time.RFC3339, actualDateStr)
		require.NoError(t, err)
		require.Equal(t, expectedTime, actualDate)

		// Check the timestamp.
		actualTimestampSec := params["Timestamp"].(int64)
		actualTimestamp := time.Unix(actualTimestampSec, 0).UTC()
		require.Equal(t, expectedTime, actualTimestamp)
	})

	t.Run("creation time in another time zone", func(t *testing.T) {
		zone := time.FixedZone("UTC+5:30", int((5*time.Hour + 30*time.Minute).Seconds()))
		params, err := createTemplateData(context.TODO(), buildContext{
			creationTime: v1.Time{Time: time.Date(2012, time.November, 2, 3, 38, 0, 0, zone)},
			dir:          t.TempDir(),
		})
		require.NoError(t, err)
		require.Equal(t, "2012-11-01T22:08:00Z", params["Date"])
	})

	t.Run("no git available", func(t *testing.T) {
		dir := t.TempDir()
		params, err := createTemplateData(context.TODO(), buildContext{dir: dir})
		require.NoError(t, err)

		gitParams := params["Git"].(map[string]any)
		require.Equal(t, "", gitParams["Branch"])
		require.Equal(t, "", gitParams["Tag"])
		require.Equal(t, "", gitParams["ShortCommit"])
		require.Equal(t, "", gitParams["FullCommit"])
		require.Equal(t, "clean", gitParams["TreeState"])
	})

	t.Run("git", func(t *testing.T) {
		// Create a fake git structure under the test temp dir.
		const fakeGitURL = "git@github.com:foo/bar.git"
		dir := t.TempDir()
		gittesting.GitInit(t, dir)
		gittesting.GitRemoteAdd(t, dir, fakeGitURL)
		gittesting.GitCommit(t, dir, "commit1")
		gittesting.GitTag(t, dir, "v0.0.1")

		params, err := createTemplateData(context.TODO(), buildContext{dir: dir})
		require.NoError(t, err)

		gitParams := params["Git"].(map[string]any)
		require.Equal(t, "main", gitParams["Branch"])
		require.Equal(t, "v0.0.1", gitParams["Tag"])
		require.Equal(t, "clean", gitParams["TreeState"])
	})

	t.Run("env", func(t *testing.T) {
		params, err := createTemplateData(context.TODO(), buildContext{
			dir: t.TempDir(),
			env: []string{"FOO=bar"},
		})
		require.NoError(t, err)
		vars := params["Env"].(map[string]string)
		require.Equal(t, "bar", vars["FOO"])
	})

	t.Run("bad env", func(t *testing.T) {
		_, err := createTemplateData(context.TODO(), buildContext{
			dir: t.TempDir(),
			env: []string{"bad var"},
		})
		require.Error(t, err)
	})

	t.Run("default go env", func(t *testing.T) {
		params, err := createTemplateData(context.TODO(), buildContext{dir: t.TempDir()})
		require.NoError(t, err)
		vars := params["GoEnv"].(map[string]string)
		require.Equal(t, runtime.GOOS, vars["GOOS"])
		require.Equal(t, runtime.GOARCH, vars["GOARCH"])
	})

	t.Run("env overrides go env", func(t *testing.T) {
		params, err := createTemplateData(context.TODO(), buildContext{
			dir: t.TempDir(),
			env: []string{
				"GOOS=testgoos",
				"GOARCH=testgoarch",
			},
		})
		require.NoError(t, err)
		vars := params["GoEnv"].(map[string]string)
		require.Equal(t, "testgoos", vars["GOOS"])
		require.Equal(t, "testgoarch", vars["GOARCH"])
	})
}

func TestBuildConfig(t *testing.T) {
	tests := []struct {
		description  string
		options      []Option
		importpath   string
		expectConfig Config
	}{
		{
			description: "minimal options",
			options: []Option{
				WithBaseImages(nilGetBase),
			},
		},
		{
			description: "trimpath flag",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithTrimpath(true),
			},
			expectConfig: Config{
				Flags: FlagArray{"-trimpath"},
			},
		},
		{
			description: "no trimpath flag",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithTrimpath(false),
			},
		},
		{
			description: "build config and trimpath",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithConfig(map[string]Config{
					"example.com/foo": {
						Flags: FlagArray{"-v"},
					},
				}),
				WithTrimpath(true),
			},
			importpath: "example.com/foo",
			expectConfig: Config{
				Flags: FlagArray{"-v", "-trimpath"},
			},
		},
		{
			description: "no trimpath overridden by build config flag",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithConfig(map[string]Config{
					"example.com/bar": {
						Flags: FlagArray{"-trimpath"},
					},
				}),
				WithTrimpath(false),
			},
			importpath: "example.com/bar",
			expectConfig: Config{
				Flags: FlagArray{"-trimpath"},
			},
		},
		{
			description: "disable optimizations",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithDisabledOptimizations(),
			},
			expectConfig: Config{
				Flags: FlagArray{"-gcflags", "all=-N -l"},
			},
		},
		{
			description: "defaultFlags applied when no per-build flags",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithDefaultFlags([]string{"-v", "-tags", "netgo"}),
			},
			expectConfig: Config{
				Flags: FlagArray{"-v", "-tags", "netgo"},
			},
		},
		{
			description: "defaultFlags applied with trimpath",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithDefaultFlags([]string{"-v"}),
				WithTrimpath(true),
			},
			expectConfig: Config{
				Flags: FlagArray{"-v", "-trimpath"},
			},
		},
		{
			description: "per-build flags override defaultFlags",
			options: []Option{
				WithBaseImages(nilGetBase),
				WithConfig(map[string]Config{
					"example.com/foo": {
						Flags: FlagArray{"-race"},
					},
				}),
				WithDefaultFlags([]string{"-v"}),
				WithTrimpath(true),
			},
			importpath: "example.com/foo",
			expectConfig: Config{
				Flags: FlagArray{"-race", "-trimpath"},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.description, func(t *testing.T) {
			i, err := NewGo(context.Background(), "", test.options...)
			if err != nil {
				t.Fatalf("NewGo(): unexpected error: %+v", err)
			}
			gb, ok := i.(*gobuild)
			if !ok {
				t.Fatal("NewGo() did not return *gobuild{} as expected")
			}
			config := gb.configForImportPath(test.importpath)
			if diff := cmp.Diff(test.expectConfig, config, cmpopts.EquateEmpty(),
				cmpopts.SortSlices(func(x, y string) bool { return x < y })); diff != "" {
				t.Errorf("%T differ (-got, +want): %s", test.expectConfig, diff)
			}
		})
	}
}

func TestConfigForImportPathDoesNotModifySharedFlags(t *testing.T) {
	// The spare capacity is what an append would write into.
	defaultFlags := append(make([]string, 0, 4), "-v")
	configFlags := append(make(FlagArray, 0, 4), "-race")

	i, err := NewGo(context.Background(), "",
		WithBaseImages(nilGetBase),
		WithConfig(map[string]Config{"example.com/foo": {Flags: configFlags}}),
		WithDefaultFlags(defaultFlags),
		WithTrimpath(true),
		WithDisabledOptimizations(),
	)
	if err != nil {
		t.Fatalf("NewGo(): unexpected error: %+v", err)
	}
	gb := i.(*gobuild)
	gb.configForImportPath("example.com/foo")
	gb.configForImportPath("example.com/bar")

	if diff := cmp.Diff([]string{"-v", "", "", ""}, defaultFlags[:4]); diff != "" {
		t.Errorf("default flags were modified (-want, +got): %s", diff)
	}
	if diff := cmp.Diff(FlagArray{"-race", "", "", ""}, configFlags[:4]); diff != "" {
		t.Errorf("build config flags were modified (-want, +got): %s", diff)
	}
}

func nilGetBase(context.Context, string) (name.Reference, Result, error) {
	return nil, nil, nil
}

const wantSBOM = "This is our fake SBOM"

// A helper method we use to substitute for the default "build" method.
func fauxSBOM(context.Context, string, string, string, oci.SignedEntity, string) ([]byte, types.MediaType, error) {
	return []byte(wantSBOM), "application/vnd.garbage", nil
}

// A helper method we use to substitute for the default "build" method.
func writeTempFile(_ context.Context, buildCtx buildContext) (string, error) {
	tmpDir, err := os.MkdirTemp("", "ko")
	if err != nil {
		return "", err
	}

	file, err := os.CreateTemp(tmpDir, "out")
	if err != nil {
		return "", err
	}
	defer file.Close()
	if _, err := file.WriteString(filepath.ToSlash(buildCtx.ip)); err != nil {
		return "", err
	}
	return file.Name(), nil
}

func TestGoBuildNoKoData(t *testing.T) {
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		withBuilder(writeTempFile),
		withSBOMber(fauxSBOM),
		WithPlatforms("all"),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	result, err := ng.Build(context.Background(), StrictScheme+importpath)
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	img, ok := result.(v1.Image)
	if !ok {
		t.Fatalf("Build() not an Image: %T", result)
	}

	ls, err := img.Layers()
	if err != nil {
		t.Fatalf("Layers() = %v", err)
	}

	// Check that we have the expected number of layers.
	t.Run("check layer count", func(t *testing.T) {
		// We get a layer for the go binary and a layer for the kodata/
		if got, want := int64(len(ls)), baseLayers+2; got != want {
			t.Fatalf("len(Layers()) = %v, want %v", got, want)
		}
	})

	// Check that rebuilding the image again results in the same image digest.
	t.Run("check determinism", func(t *testing.T) {
		result2, err := ng.Build(context.Background(), StrictScheme+importpath)
		if err != nil {
			t.Fatalf("Build() = %v", err)
		}

		d1, err := result.Digest()
		if err != nil {
			t.Fatalf("Digest() = %v", err)
		}
		d2, err := result2.Digest()
		if err != nil {
			t.Fatalf("Digest() = %v", err)
		}

		if d1 != d2 {
			t.Errorf("Digest mismatch: %s != %s", d1, d2)
		}
	})

	// Check that the entrypoint of the image is configured to invoke our Go application
	t.Run("check entrypoint", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Errorf("ConfigFile() = %v", err)
		}
		entrypoint := cfg.Config.Entrypoint
		if got, want := len(entrypoint), 1; got != want {
			t.Errorf("len(entrypoint) = %v, want %v", got, want)
		}

		if got, want := entrypoint[0], "/ko-app/ko"; got != want {
			t.Errorf("entrypoint = %v, want %v", got, want)
		}
	})

	t.Run("check creation time", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Errorf("ConfigFile() = %v", err)
		}

		actual := cfg.Created
		if actual.Time != creationTime.Time {
			t.Errorf("created = %v, want %v", actual, creationTime)
		}
	})
}

func validateImage(t *testing.T, img oci.SignedImage, baseLayers int64, creationTime v1.Time, checkAnnotations bool, expectSBOM bool) {
	t.Helper()

	ls, err := img.Layers()
	if err != nil {
		t.Fatalf("Layers() = %v", err)
	}

	// Check that we have the expected number of layers.
	t.Run("check layer count", func(t *testing.T) {
		// We get a layer for the go binary and a layer for the kodata/
		if got, want := int64(len(ls)), baseLayers+2; got != want {
			t.Fatalf("len(Layers()) = %v, want %v", got, want)
		}
	})

	t.Run("check app layer contents", func(t *testing.T) {
		dataLayer := ls[baseLayers]

		if _, err := dataLayer.Digest(); err != nil {
			t.Errorf("Digest() = %v", err)
		}
		// We don't check the data layer here because it includes a symlink of refs and
		// will produce a distinct hash each time we commit something.

		r, err := dataLayer.Uncompressed()
		if err != nil {
			t.Errorf("Uncompressed() = %v", err)
		}
		defer r.Close()
		tr := tar.NewReader(r)
		if _, err := tr.Next(); errors.Is(err, io.EOF) {
			t.Errorf("Layer contained no files")
		}
	})

	// Check that the kodata layer contains the expected data (even though it was a symlink
	// outside kodata).
	t.Run("check kodata", func(t *testing.T) {
		dataLayer := ls[baseLayers]
		r, err := dataLayer.Uncompressed()
		if err != nil {
			t.Errorf("Uncompressed() = %v", err)
		}
		defer r.Close()
		found := false
		tr := tar.NewReader(r)
		for {
			header, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Errorf("Next() = %v", err)
				continue
			}
			if header.Name != path.Join(kodataRoot, "kenobi") {
				continue
			}
			found = true
			body, err := io.ReadAll(tr)
			if err != nil {
				t.Errorf("ReadAll() = %v", err)
			} else if want, got := "Hello there\n", string(body); got != want {
				t.Errorf("ReadAll() = %v, wanted %v", got, want)
			}
		}
		if !found {
			t.Error("Didn't find expected file in tarball")
		}
	})

	// Check that directory headers are written for subdirectories in kodata.
	t.Run("check kodata directory headers", func(t *testing.T) {
		dataLayer := ls[baseLayers]
		r, err := dataLayer.Uncompressed()
		if err != nil {
			t.Fatalf("Uncompressed() = %v", err)
		}
		defer r.Close()

		expectedDir := path.Join(kodataRoot, "subdir")
		expectedFile := path.Join(kodataRoot, "subdir", "file.txt")
		foundDir := false
		foundFile := false

		tr := tar.NewReader(r)
		for {
			header, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Errorf("Next() = %v", err)
				continue
			}

			if header.Name == expectedDir {
				foundDir = true
				if header.Typeflag != tar.TypeDir {
					t.Errorf("expected %q to be a directory (typeflag %d), got typeflag %d",
						expectedDir, tar.TypeDir, header.Typeflag)
				}
			}
			if header.Name == expectedFile {
				foundFile = true
				if header.Typeflag != tar.TypeReg {
					t.Errorf("expected %q to be a regular file (typeflag %d), got typeflag %d",
						expectedFile, tar.TypeReg, header.Typeflag)
				}
			}
		}

		if !foundDir {
			t.Errorf("directory header for %q not found in tarball", expectedDir)
		}
		if !foundFile {
			t.Errorf("file %q not found in tarball", expectedFile)
		}
	})

	// Check that the entrypoint of the image is configured to invoke our Go application
	t.Run("check entrypoint", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Errorf("ConfigFile() = %v", err)
		}
		entrypoint := cfg.Config.Entrypoint
		if got, want := len(entrypoint), 1; got != want {
			t.Errorf("len(entrypoint) = %v, want %v", got, want)
		}

		if got, want := entrypoint[0], "/ko-app/test"; got != want {
			t.Errorf("entrypoint = %v, want %v", got, want)
		}
	})

	// Check that the environment contains the KO_DATA_PATH environment variable.
	t.Run("check KO_DATA_PATH env var", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Errorf("ConfigFile() = %v", err)
		}
		found := false
		for _, entry := range cfg.Config.Env {
			if entry == "KO_DATA_PATH="+kodataRoot {
				found = true
			}
		}
		if !found {
			t.Error("Didn't find KO_DATA_PATH.")
		}
	})

	// Check that PATH contains the directory of the produced binary.
	t.Run("check PATH env var", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Errorf("ConfigFile() = %v", err)
		}
		found := false
		for _, envVar := range cfg.Config.Env {
			if after, ok := strings.CutPrefix(envVar, "PATH="); ok {
				pathValue := after
				pathEntries := strings.SplitSeq(pathValue, ":")
				for pathEntry := range pathEntries {
					if pathEntry == "/ko-app" {
						found = true
					}
				}
			}
		}
		if !found {
			t.Error("Didn't find entrypoint in PATH.")
		}
	})

	t.Run("check creation time", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Errorf("ConfigFile() = %v", err)
		}

		actual := cfg.Created
		if actual.Time != creationTime.Time {
			t.Errorf("created = %v, want %v", actual, creationTime)
		}
	})

	t.Run("check annotations", func(t *testing.T) {
		if !checkAnnotations {
			t.Skip("skipping annotations check")
		}
		mf, err := img.Manifest()
		if err != nil {
			t.Fatalf("Manifest() = %v", err)
		}
		t.Logf("Got annotations: %v", mf.Annotations)
		if _, found := mf.Annotations[specsv1.AnnotationBaseImageDigest]; !found {
			t.Errorf("image annotations did not contain base image digest")
		}
		want := baseRef.Name()
		if got := mf.Annotations[specsv1.AnnotationBaseImageName]; got != want {
			t.Errorf("base image ref; got %q, want %q", got, want)
		}
	})

	if expectSBOM {
		t.Run("checking for SBOM", func(t *testing.T) {
			f, err := img.Attachment("sbom")
			if err != nil {
				t.Fatalf("Attachment() = %v", err)
			}
			b, err := f.Payload()
			if err != nil {
				t.Fatalf("Payload() = %v", err)
			}
			t.Logf("Got SBOM: %v", string(b))
			if string(b) != wantSBOM {
				t.Errorf("got SBOM %s, wanted %s", string(b), wantSBOM)
			}
		})
	} else {
		t.Run("checking for no SBOM", func(t *testing.T) {
			f, err := img.Attachment("sbom")
			if err == nil {
				b, err := f.Payload()
				if err != nil {
					t.Fatalf("Payload() = %v", err)
				}
				t.Fatalf("Attachment() = %v, wanted error", string(b))
			}
		})
	}
}

func TestGoBuild(t *testing.T) {
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		withBuilder(writeTempFile),
		withSBOMber(fauxSBOM),
		WithLabel("foo", "bar"),
		WithLabel("hello", "world"),
		WithAnnotation("fizz", "buzz"),
		WithAnnotation("goodbye", "world"),
		WithUser("1234:1234"),
		WithPlatforms("all"),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	result, err := ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	img, ok := result.(oci.SignedImage)
	if !ok {
		t.Fatalf("Build() not a SignedImage: %T", result)
	}

	validateImage(t, img, baseLayers, creationTime, true, true)

	// Check that rebuilding the image again results in the same image digest.
	t.Run("check determinism", func(t *testing.T) {
		result2, err := ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
		if err != nil {
			t.Fatalf("Build() = %v", err)
		}

		d1, err := result.Digest()
		if err != nil {
			t.Fatalf("Digest() = %v", err)
		}
		d2, err := result2.Digest()
		if err != nil {
			t.Fatalf("Digest() = %v", err)
		}

		if d1 != d2 {
			t.Errorf("Digest mismatch: %s != %s", d1, d2)
		}
	})

	t.Run("check labels", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Fatalf("ConfigFile() = %v", err)
		}

		want := map[string]string{
			"foo":   "bar",
			"hello": "world",
		}
		got := cfg.Config.Labels
		if d := cmp.Diff(got, want); d != "" {
			t.Fatalf("Labels diff (-got,+want): %s", d)
		}
	})

	t.Run("check annotations", func(t *testing.T) {
		baseDigest, err := base.Digest()
		if err != nil {
			t.Fatalf("base.Digest() = %v", err)
		}
		man, err := img.Manifest()
		if err != nil {
			t.Fatalf("Manifest() = %v", err)
		}
		want := map[string]string{
			specsv1.AnnotationBaseImageName:   baseRef.Name(),
			specsv1.AnnotationBaseImageDigest: baseDigest.String(),
			"fizz":                            "buzz",
			"goodbye":                         "world",
		}
		got := man.Annotations
		if d := cmp.Diff(got, want); d != "" {
			t.Fatalf("Annotations diff (-got,+want): %s", d)
		}
	})

	t.Run("check user", func(t *testing.T) {
		cfg, err := img.ConfigFile()
		if err != nil {
			t.Fatalf("ConfigFile() = %v", err)
		}

		want := "1234:1234"
		got := cfg.Config.User
		if got != want {
			t.Fatalf("User: %s != %s", want, got)
		}
	})
}

func TestGoBuild_Defaults(t *testing.T) {
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	var buildCtx buildContext
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		withBuilder(func(_ context.Context, b buildContext) (string, error) {
			buildCtx = b
			return "", errors.New("fake build error")
		}),
		withSBOMber(fauxSBOM),
		WithPlatforms("all"),
		WithDefaultEnv([]string{"FOO=foo", "BAR=bar"}),
		WithDefaultFlags([]string{"-v"}),
		WithDefaultLdflags([]string{"-s"}),
		WithConfig(map[string]Config{
			"github.com/google/ko/test": {},
		}),
	)
	require.NoError(t, err)

	// Build and capture the buildContext.
	_, err = ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	require.ErrorContains(t, err, "fake build error")
	require.Equal(t, []string{"-v"}, buildCtx.flags)
	require.Equal(t, []string{"-s"}, buildCtx.ldflags)

	envVars := make(map[string]string)
	for _, val := range buildCtx.env {
		kv := strings.SplitN(val, "=", 2)
		envVars[kv[0]] = kv[1]
	}
	require.Equal(t, "foo", envVars["FOO"])
	require.Equal(t, "bar", envVars["BAR"])
}

func TestGoBuild_CLILdflagsOverrideConfig(t *testing.T) {
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	var buildCtx buildContext
	ng, err := NewGo(
		context.Background(),
		"",
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		withBuilder(func(_ context.Context, b buildContext) (string, error) {
			buildCtx = b
			return "", errors.New("fake build error")
		}),
		withSBOMber(fauxSBOM),
		WithPlatforms("all"),
		WithDefaultLdflags([]string{"-s"}),
		WithLdflags([]string{"-X=main.version=cli"}),
		WithConfig(map[string]Config{
			"github.com/google/ko/test": {
				Ldflags: StringArray{"-w"},
			},
		}),
	)
	require.NoError(t, err)

	_, err = ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	require.ErrorContains(t, err, "fake build error")
	require.Equal(t, []string{"-X=main.version=cli"}, buildCtx.ldflags)
}

func TestGoBuild_ConfigOverrideDefaults(t *testing.T) {
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	var buildCtx buildContext
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		withBuilder(func(_ context.Context, b buildContext) (string, error) {
			buildCtx = b
			return "", errors.New("fake build error")
		}),
		withSBOMber(fauxSBOM),
		WithPlatforms("all"),
		WithDefaultEnv([]string{"FOO=foo", "BAR=bar"}),
		WithDefaultFlags([]string{"-v"}),
		WithDefaultLdflags([]string{"-s"}),
		WithConfig(map[string]Config{
			"github.com/google/ko/test": {
				Env:     StringArray{"FOO=baz"},
				Flags:   FlagArray{"-trimpath"},
				Ldflags: StringArray{"-w"},
			},
		}),
	)
	require.NoError(t, err)

	// Build and capture the buildContext.
	_, err = ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	require.ErrorContains(t, err, "fake build error")
	require.Equal(t, []string{"-trimpath"}, buildCtx.flags)
	require.Equal(t, []string{"-w"}, buildCtx.ldflags)

	envVars := make(map[string]string)
	for _, val := range buildCtx.env {
		kv := strings.SplitN(val, "=", 2)
		envVars[kv[0]] = kv[1]
	}
	require.Equal(t, "baz", envVars["FOO"])
	require.Equal(t, "", envVars["BAR"])
}

func TestGoBuildWithKOCACHE(t *testing.T) {
	now := time.Now() // current local time
	sec := now.Unix()
	tmpDir := t.TempDir()
	koCacheDir := filepath.Join(tmpDir, strconv.FormatInt(sec, 10))

	t.Setenv("KOCACHE", koCacheDir)
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		WithPlatforms("all"),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	_, err = ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	t.Run("check KOCACHE exists", func(t *testing.T) {
		_, err := os.Stat(koCacheDir)
		if os.IsNotExist(err) {
			t.Fatalf("KOCACHE directory %s should be exists= %v", koCacheDir, err)
		}
	})
}

func TestGoBuildWithoutSBOM(t *testing.T) {
	baseLayers := int64(3)
	base, err := random.Image(1024, baseLayers)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		withBuilder(writeTempFile),
		withSBOMber(fauxSBOM),
		WithLabel("foo", "bar"),
		WithLabel("hello", "world"),
		WithDisabledSBOM(),
		WithPlatforms("all"),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	result, err := ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	img, ok := result.(oci.SignedImage)
	if !ok {
		t.Fatalf("Build() not a SignedImage: %T", result)
	}

	validateImage(t, img, baseLayers, creationTime, true, false)
}

func TestGoBuildIndex(t *testing.T) {
	baseLayers := int64(3)
	images := int64(2)
	base, err := random.Index(1024, baseLayers, images)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		WithPlatforms("all"),
		withBuilder(writeTempFile),
		withSBOMber(fauxSBOM),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	result, err := ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	idx, ok := result.(oci.SignedImageIndex)
	if !ok {
		t.Fatalf("Build() not a SignedImageIndex: %T", result)
	}

	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatalf("IndexManifest() = %v", err)
	}

	for _, desc := range im.Manifests {
		img, err := idx.SignedImage(desc.Digest)
		if err != nil {
			t.Fatalf("idx.Image(%s) = %v", desc.Digest, err)
		}
		validateImage(t, img, baseLayers, creationTime, false, true)
	}

	if want, got := images, int64(len(im.Manifests)); want != got {
		t.Fatalf("len(Manifests()) = %v, want %v", got, want)
	}

	// Check that rebuilding the image again results in the same image digest.
	t.Run("check determinism", func(t *testing.T) {
		result2, err := ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
		if err != nil {
			t.Fatalf("Build() = %v", err)
		}

		d1, err := result.Digest()
		if err != nil {
			t.Fatalf("Digest() = %v", err)
		}
		d2, err := result2.Digest()
		if err != nil {
			t.Fatalf("Digest() = %v", err)
		}

		if d1 != d2 {
			t.Errorf("Digest mismatch: %s != %s", d1, d2)
		}
	})
}

func TestNestedIndex(t *testing.T) {
	baseLayers := int64(3)
	images := int64(2)
	base, err := random.Index(1024, baseLayers, images)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	nestedBase := mutate.AppendManifests(empty.Index, mutate.IndexAddendum{Add: base})

	creationTime := v1.Time{Time: time.Unix(5000, 0)}
	ng, err := NewGo(
		context.Background(),
		"",
		WithCreationTime(creationTime),
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, nestedBase, nil }),
		withBuilder(writeTempFile),
		withSBOMber(fauxSBOM),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	_, err = ng.Build(context.Background(), StrictScheme+filepath.Join(importpath, "test"))
	if err == nil {
		t.Fatal("Build() expected err")
	}

	if !strings.Contains(err.Error(), "unexpected mediaType") {
		t.Errorf("Build() expected unexpected mediaType error, got: %s", err)
	}
}

func TestGoarm(t *testing.T) {
	// From golang@sha256:1ba0da74b20aad52b091877b0e0ece503c563f39e37aa6b0e46777c4d820a2ae
	// and made up invalid cases.
	for _, tc := range []struct {
		platform v1.Platform
		variant  string
		err      bool
	}{{
		platform: v1.Platform{
			Architecture: "arm",
			OS:           "linux",
			Variant:      "vnot-a-number",
		},
		err: true,
	}, {
		platform: v1.Platform{
			Architecture: "arm",
			OS:           "linux",
			Variant:      "wrong-prefix",
		},
		err: true,
	}, {
		platform: v1.Platform{
			Architecture: "arm64",
			OS:           "linux",
			Variant:      "v3",
		},
		variant: "",
	}, {
		platform: v1.Platform{
			Architecture: "arm",
			OS:           "linux",
			Variant:      "v5",
		},
		variant: "5",
	}, {
		platform: v1.Platform{
			Architecture: "arm",
			OS:           "linux",
			Variant:      "v7",
		},
		variant: "7",
	}, {
		platform: v1.Platform{
			Architecture: "arm64",
			OS:           "linux",
			Variant:      "v8",
		},
		variant: "7",
	},
	} {
		variant, err := getGoarm(tc.platform)
		if tc.err {
			if err == nil {
				t.Errorf("getGoarm(%v) expected err", tc.platform)
			}
			continue
		}
		if err != nil {
			t.Fatalf("getGoarm failed for %v: %v", tc.platform, err)
		}
		if got, want := variant, tc.variant; got != want {
			t.Errorf("wrong variant for %v: want %q got %q", tc.platform, want, got)
		}
	}
}

func TestMatchesPlatformSpec(t *testing.T) {
	for _, tc := range []struct {
		platform *v1.Platform
		spec     []string
		result   bool
		err      bool
	}{{
		platform: nil,
		spec:     []string{"all"},
		result:   true,
	}, {
		platform: nil,
		spec:     []string{"linux/amd64"},
		result:   false,
	}, {
		platform: &v1.Platform{
			Architecture: "amd64",
			OS:           "linux",
		},
		spec:   []string{"all"},
		result: true,
	}, {
		platform: &v1.Platform{
			Architecture: "amd64",
			OS:           "windows",
		},
		spec:   []string{"linux"},
		result: false,
	}, {
		platform: &v1.Platform{
			Architecture: "arm64",
			OS:           "linux",
			Variant:      "v3",
		},
		spec:   []string{"linux/amd64", "linux/arm64"},
		result: true,
	}, {
		platform: &v1.Platform{
			Architecture: "arm64",
			OS:           "linux",
			Variant:      "v3",
		},
		spec:   []string{"linux/amd64", "linux/arm64/v4"},
		result: false,
	}, {
		platform: &v1.Platform{
			Architecture: "arm64",
			OS:           "linux",
			Variant:      "v3",
		},
		spec: []string{"linux/amd64", "linux/arm64/v3/z5"},
		err:  true,
	}, {
		spec: []string{},
		platform: &v1.Platform{
			Architecture: "amd64",
			OS:           "linux",
		},
		result: false,
	}, {
		// Exact match w/ osversion
		spec: []string{"windows/amd64:10.0.17763.1234"},
		platform: &v1.Platform{
			OS:           "windows",
			Architecture: "amd64",
			OSVersion:    "10.0.17763.1234",
		},
		result: true,
	}, {
		// OSVersion partial match using relaxed semantics.
		spec: []string{"windows/amd64:10.0.17763"},
		platform: &v1.Platform{
			OS:           "windows",
			Architecture: "amd64",
			OSVersion:    "10.0.17763.1234",
		},
		result: true,
	}, {
		// Not windows and osversion isn't exact match.
		spec: []string{"linux/amd64:10.0.17763"},
		platform: &v1.Platform{
			OS:           "linux",
			Architecture: "amd64",
			OSVersion:    "10.0.17763.1234",
		},
		result: false,
	}, {
		// Not matching X.Y.Z
		spec: []string{"windows/amd64:10"},
		platform: &v1.Platform{
			OS:           "windows",
			Architecture: "amd64",
			OSVersion:    "10.0.17763.1234",
		},
		result: false,
	}, {
		// Requirement is more specific.
		spec: []string{"windows/amd64:10.0.17763.1234"},
		platform: &v1.Platform{
			OS:           "windows",
			Architecture: "amd64",
			OSVersion:    "10.0.17763", // this won't happen in the wild, but it shouldn't match.
		},
		result: false,
	}, {
		// Requirement is not specific enough.
		spec: []string{"windows/amd64:10.0.17763.1234"},
		platform: &v1.Platform{
			OS:           "windows",
			Architecture: "amd64",
			OSVersion:    "10.0.17763.1234.5678", // this won't happen in the wild, but it shouldn't match.
		},
		result: false,
	}, {
		// Even --platform=all does not match unknown/unknown.
		platform: &v1.Platform{Architecture: "unknown", OS: "unknown"},
		spec:     []string{"all"},
		result:   false,
	}} {
		pm, err := parseSpec(tc.spec)
		if tc.err {
			if err == nil {
				t.Errorf("parseSpec(%v, %q) expected err", tc.platform, tc.spec)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parseSpec failed for %v %q: %v", tc.platform, tc.spec, err)
		}
		matches := pm.matches(tc.platform)
		if got, want := matches, tc.result; got != want {
			t.Errorf("wrong result for %v %q: want %t got %t", tc.platform, tc.spec, want, got)
		}
	}
}

func TestGoBuildConsistentMediaTypes(t *testing.T) {
	for _, c := range []struct {
		desc                      string
		mediaType, layerMediaType types.MediaType
	}{{
		desc:           "docker types",
		mediaType:      types.DockerManifestSchema2,
		layerMediaType: types.DockerLayer,
	}, {
		desc:           "oci types",
		mediaType:      types.OCIManifestSchema1,
		layerMediaType: types.OCILayer,
	}} {
		t.Run(c.desc, func(t *testing.T) {
			base := mutate.MediaType(empty.Image, c.mediaType)
			l, err := random.Layer(10, c.layerMediaType)
			if err != nil {
				t.Fatal(err)
			}
			base, err = mutate.AppendLayers(base, l)
			if err != nil {
				t.Fatal(err)
			}

			ng, err := NewGo(
				context.Background(),
				"",
				WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
				withBuilder(writeTempFile),
				withSBOMber(fauxSBOM),
				WithPlatforms("all"),
			)
			if err != nil {
				t.Fatalf("NewGo() = %v", err)
			}

			importpath := "github.com/google/ko"

			result, err := ng.Build(context.Background(), StrictScheme+importpath)
			if err != nil {
				t.Fatalf("Build() = %v", err)
			}

			img, ok := result.(v1.Image)
			if !ok {
				t.Fatalf("Build() not an Image: %T", result)
			}

			ls, err := img.Layers()
			if err != nil {
				t.Fatalf("Layers() = %v", err)
			}

			for i, l := range ls {
				gotMT, err := l.MediaType()
				if err != nil {
					t.Fatal(err)
				}
				if gotMT != c.layerMediaType {
					t.Errorf("layer %d: got mediaType %q, want %q", i, gotMT, c.layerMediaType)
				}
			}

			gotMT, err := img.MediaType()
			if err != nil {
				t.Fatal(err)
			}
			if gotMT != c.mediaType {
				t.Errorf("got image mediaType %q, want %q", gotMT, c.layerMediaType)
			}
		})
	}
}

func TestDebugger(t *testing.T) {
	base, err := random.Image(1024, 3)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	importpath := "github.com/google/ko"

	ng, err := NewGo(
		context.Background(),
		"",
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		WithPlatforms("linux/amd64"),
		WithDebugger(),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	result, err := ng.Build(context.Background(), StrictScheme+importpath)
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	img, ok := result.(v1.Image)
	if !ok {
		t.Fatalf("Build() not an Image: %T", result)
	}

	// Check that the entrypoint of the image is not overwritten
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Errorf("ConfigFile() = %v", err)
	}
	gotEntrypoint := cfg.Config.Entrypoint
	wantEntrypoint := []string{
		"/ko-app/dlv",
		"exec",
		"--listen=:40000",
		"--headless",
		"--log",
		"--accept-multiclient",
		"--api-version=2",
		"--",
		"/ko-app/ko",
	}

	if got, want := len(gotEntrypoint), len(wantEntrypoint); got != want {
		t.Fatalf("len(entrypoint) = %v, want %v", got, want)
	}

	for i := range wantEntrypoint {
		if got, want := gotEntrypoint[i], wantEntrypoint[i]; got != want {
			t.Errorf("entrypoint[%d] = %v, want %v", i, got, want)
		}
	}
}

// TestDebuggerWindows checks that WithDebugger leaves the entrypoint of a
// Windows image alone: Delve isn't added to images for that platform.
func TestDebuggerWindows(t *testing.T) {
	base, err := random.Image(1024, 3)
	if err != nil {
		t.Fatalf("random.Image() = %v", err)
	}
	cfg, err := base.ConfigFile()
	if err != nil {
		t.Fatalf("ConfigFile() = %v", err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS = "windows"
	cfg.Architecture = "amd64"
	base, err = mutate.ConfigFile(base, cfg)
	if err != nil {
		t.Fatalf("mutate.ConfigFile() = %v", err)
	}
	importpath := "github.com/google/ko"

	ng, err := NewGo(
		context.Background(),
		"",
		WithBaseImages(func(context.Context, string) (name.Reference, Result, error) { return baseRef, base, nil }),
		WithPlatforms("windows/amd64"),
		WithDebugger(),
	)
	if err != nil {
		t.Fatalf("NewGo() = %v", err)
	}

	result, err := ng.Build(context.Background(), StrictScheme+importpath)
	if err != nil {
		t.Fatalf("Build() = %v", err)
	}

	img, ok := result.(v1.Image)
	if !ok {
		t.Fatalf("Build() not an Image: %T", result)
	}

	gotCfg, err := img.ConfigFile()
	if err != nil {
		t.Fatalf("ConfigFile() = %v", err)
	}
	wantEntrypoint := []string{`C:\ko-app\ko`}
	if diff := cmp.Diff(wantEntrypoint, gotCfg.Config.Entrypoint); diff != "" {
		t.Errorf("entrypoint (-want +got) = %s", diff)
	}
}

// TestWalkRecursiveSymlinkTraversal verifies that walkRecursive rejects symlinks
// in kodata/ that point outside the kodata root, preventing host files from being
// packed into the container image.
func TestWalkRecursiveSymlinkTraversal(t *testing.T) {
	// Build a temp kodata dir with a symlink that escapes it.
	kodataDir := t.TempDir()
	outsideDir := t.TempDir()

	// Write a sensitive file outside kodata.
	sensitiveFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(sensitiveFile, []byte("supersecret"), 0600); err != nil {
		t.Fatal(err)
	}

	// Create a symlink inside kodata pointing to the file outside kodata.
	escapingLink := filepath.Join(kodataDir, "escape")
	if err := os.Symlink(sensitiveFile, escapingLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink traversal test on Windows: %v", err)
		}
		t.Fatal(err)
	}

	resolvedKodata, err := filepath.EvalSymlinks(kodataDir)
	if err != nil {
		t.Fatal(err)
	}
	absKodataRoot, err := filepath.Abs(resolvedKodata)
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	defer tw.Close()
	platform := &v1.Platform{OS: "linux", Architecture: "amd64"}
	creationTime := v1.Time{}

	err = walkRecursive(tw, kodataDir, "/var/run/ko", absKodataRoot, creationTime, platform)
	if err == nil {
		t.Error("walkRecursive: expected error for symlink escaping kodata root, got nil")
	} else if !strings.Contains(err.Error(), "outside the allowed root") {
		t.Errorf("walkRecursive: unexpected error message: %v", err)
	}
}

// TestWalkRecursiveSymlinkWithinKodata verifies that symlinks within kodata are
// still followed correctly after the traversal check is applied.
func TestWalkRecursiveSymlinkWithinKodata(t *testing.T) {
	kodataDir := t.TempDir()

	// Write a regular file and a symlink to it, both inside kodata.
	target := filepath.Join(kodataDir, "target.txt")
	if err := os.WriteFile(target, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(kodataDir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink within-kodata test on Windows: %v", err)
		}
		t.Fatal(err)
	}

	resolvedKodata, err := filepath.EvalSymlinks(kodataDir)
	if err != nil {
		t.Fatal(err)
	}
	absKodataRoot, err := filepath.Abs(resolvedKodata)
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	defer tw.Close()
	platform := &v1.Platform{OS: "linux", Architecture: "amd64"}
	creationTime := v1.Time{}

	if err := walkRecursive(tw, kodataDir, "/var/run/ko", absKodataRoot, creationTime, platform); err != nil {
		t.Fatalf("walkRecursive: unexpected error for in-kodata symlink: %v", err)
	}
	tw.Close()

	// Verify that the symlink target was actually written to the tar archive.
	wantPath := path.Join("/var/run/ko", "link.txt")
	found := false
	tr := tar.NewReader(&buf)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar.Reader.Next(): %v", err)
		}
		if hdr.Name != wantPath {
			continue
		}
		found = true
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("io.ReadAll: %v", err)
		}
		if got, want := string(body), "hello"; got != want {
			t.Errorf("link.txt content = %q, want %q", got, want)
		}
	}
	if !found {
		t.Errorf("expected %q in tar archive, not found", wantPath)
	}
}

// TestWalkRecursiveSymlinkWithinAllowedRoot verifies that a symlink in kodata
// pointing outside the kodata directory but still inside the widened allowed
// root (e.g. a top-level LICENSE in the project) is followed correctly.
func TestWalkRecursiveSymlinkWithinAllowedRoot(t *testing.T) {
	// repoDir is the widened allowed root; kodata lives beneath it.
	repoDir := t.TempDir()
	kodataDir := filepath.Join(repoDir, "cmd", "app", "kodata")
	if err := os.MkdirAll(kodataDir, 0755); err != nil {
		t.Fatal(err)
	}

	// A file inside the repo but outside kodata (the case evankanderson raised).
	licenseFile := filepath.Join(repoDir, "LICENSE")
	if err := os.WriteFile(licenseFile, []byte("license"), 0644); err != nil {
		t.Fatal(err)
	}

	// Symlink inside kodata pointing at the in-repo, out-of-kodata file.
	link := filepath.Join(kodataDir, "LICENSE")
	if err := os.Symlink(licenseFile, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("skipping symlink within-allowed-root test on Windows: %v", err)
		}
		t.Fatal(err)
	}

	resolvedRepo, err := filepath.EvalSymlinks(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	absAllowedRoot, err := filepath.Abs(resolvedRepo)
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	defer tw.Close()
	platform := &v1.Platform{OS: "linux", Architecture: "amd64"}
	creationTime := v1.Time{}

	if err := walkRecursive(tw, kodataDir, "/var/run/ko", absAllowedRoot, creationTime, platform); err != nil {
		t.Fatalf("walkRecursive: unexpected error for in-repo symlink: %v", err)
	}
	tw.Close()

	wantPath := path.Join("/var/run/ko", "LICENSE")
	found := false
	tr := tar.NewReader(&buf)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar.Reader.Next(): %v", err)
		}
		if hdr.Name != wantPath {
			continue
		}
		found = true
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("io.ReadAll: %v", err)
		}
		if got, want := string(body), "license"; got != want {
			t.Errorf("LICENSE content = %q, want %q", got, want)
		}
	}
	if !found {
		t.Errorf("expected %q in tar archive, not found", wantPath)
	}
}

// TestTarKoDataSymlinkRoot verifies that kodata can be a symlink itself, with
// the same rules as the symlinks inside of it.
func TestTarKoDataSymlinkRoot(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		target  string
		os      string
		want    []string
		wantErr string
	}{{
		name:   "inside the source tree",
		target: filepath.Join("..", "shared"),
		os:     "linux",
		want:   []string{"/var/run/ko/css", "/var/run/ko/css/a.css", "/var/run/ko/index.html"},
	}, {
		name:    "outside the source tree",
		target:  outside,
		os:      "linux",
		wantErr: "outside the allowed root",
	}, {
		name:    "missing target",
		target:  "missing",
		os:      "linux",
		wantErr: "filepath.EvalSymlinks",
	}, {
		name:   "windows image",
		target: filepath.Join("..", "shared"),
		os:     "windows",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				".git/HEAD":         "ref: refs/heads/main",
				"go.mod":            "module example.com/app\n",
				"app/main.go":       "package main\n\nfunc main() {}\n",
				"shared/index.html": "index",
				"shared/css/a.css":  "css",
			} {
				file := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(tc.target, filepath.Join(dir, "app", "kodata")); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("skipping kodata symlink test on Windows: %v", err)
				}
				t.Fatal(err)
			}

			g := &gobuild{dir: dir}
			buf, err := g.tarKoData(newRef("ko://example.com/app/app"), &v1.Platform{OS: tc.os, Architecture: "amd64"})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("tarKoData() = %v, want error containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("tarKoData() = %v", err)
			}

			var got []string
			tr := tar.NewReader(buf)
			for {
				hdr, err := tr.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("tar.Reader.Next(): %v", err)
				}
				if strings.Contains(hdr.Name, "/var/run/ko/") {
					got = append(got, hdr.Name)
				}
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("kodata files (-want +got) = %s", diff)
			}
		})
	}
}

// TestResolveKodataAllowedRoot verifies the boundary is widened to an ancestor
// candidate (env override) but never narrowed below the kodata root.
func TestResolveKodataAllowedRoot(t *testing.T) {
	base := t.TempDir()
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	kodataRoot := filepath.Join(resolvedBase, "cmd", "app", "kodata")
	if err := os.MkdirAll(kodataRoot, 0755); err != nil {
		t.Fatal(err)
	}

	// An ancestor directory that does not contain kodata (non-ancestor case).
	unrelated := t.TempDir()

	tests := []struct {
		name string
		env  string
		want string
	}{
		{name: "no override falls back to kodata root", env: "", want: kodataRoot},
		{name: "ancestor override widens boundary", env: resolvedBase, want: resolvedBase},
		{name: "non-ancestor override ignored", env: unrelated, want: kodataRoot},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KO_DATA_PATH_ALLOWED_ROOT", tc.env)
			got := resolveKodataAllowedRoot(kodataRoot)
			if got != tc.want {
				t.Errorf("resolveKodataAllowedRoot(%q) = %q, want %q", kodataRoot, got, tc.want)
			}
		})
	}
}

// TestWithinRoot covers the containment check, including a root that already
// ends in a path separator (a filesystem root such as "/"), which must not
// produce a double-separator prefix that spuriously rejects a valid path.
func TestWithinRoot(t *testing.T) {
	sep := string(filepath.Separator)
	tests := []struct {
		name string
		p    string
		root string
		want bool
	}{
		{name: "equal", p: filepath.Join(sep, "a", "b"), root: filepath.Join(sep, "a", "b"), want: true},
		{name: "child", p: filepath.Join(sep, "a", "b", "c"), root: filepath.Join(sep, "a", "b"), want: true},
		{name: "sibling rejected", p: filepath.Join(sep, "a", "bc"), root: filepath.Join(sep, "a", "b"), want: false},
		{name: "escape rejected", p: filepath.Join(sep, "etc", "passwd"), root: filepath.Join(sep, "home", "user", "repo"), want: false},
		{name: "root with trailing sep does not double up", p: filepath.Join(sep, "etc", "passwd"), root: sep, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := withinRoot(tc.p, tc.root); got != tc.want {
				t.Errorf("withinRoot(%q, %q) = %v, want %v", tc.p, tc.root, got, tc.want)
			}
		})
	}
}

// TestResolveKodataAllowedRootGitWorktree verifies that, with no env override,
// the allowed root is widened to the enclosing git worktree (detected by a .git
// entry, without shelling out to git).
func TestResolveKodataAllowedRootGitWorktree(t *testing.T) {
	t.Setenv("KO_DATA_PATH_ALLOWED_ROOT", "")
	base := t.TempDir()
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(resolvedBase, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	kodataRoot := filepath.Join(resolvedBase, "cmd", "app", "kodata")
	if err := os.MkdirAll(kodataRoot, 0755); err != nil {
		t.Fatal(err)
	}
	if got := resolveKodataAllowedRoot(kodataRoot); got != resolvedBase {
		t.Errorf("resolveKodataAllowedRoot(%q) = %q, want git worktree root %q", kodataRoot, got, resolvedBase)
	}
}

func TestUpdatePath(t *testing.T) {
	tests := []struct {
		desc    string
		os      string
		env     []string
		appPath string
		want    []string
	}{{
		desc:    "appends to an existing PATH",
		os:      "linux",
		env:     []string{"PATH=/usr/local/bin:/usr/bin"},
		appPath: "/ko-app",
		want:    []string{"PATH=/usr/local/bin:/usr/bin:/ko-app"},
	}, {
		desc:    "windows separates PATH entries with a semicolon",
		os:      "windows",
		env:     []string{`PATH=C:\Windows\system32;C:\Windows`},
		appPath: `C:\ko-app`,
		want:    []string{`PATH=C:\Windows\system32;C:\Windows;C:\ko-app`},
	}, {
		desc:    "adds PATH when the config has none",
		os:      "linux",
		env:     []string{"FOO=bar"},
		appPath: "/ko-app",
		want:    []string{"FOO=bar", "PATH=/ko-app"},
	}, {
		desc:    "adds PATH when the config has no environment",
		os:      "windows",
		appPath: `C:\ko-app`,
		want:    []string{`PATH=C:\ko-app`},
	}}

	for _, test := range tests {
		t.Run(test.desc, func(t *testing.T) {
			cf := &v1.ConfigFile{OS: test.os}
			cf.Config.Env = test.env

			updatePath(cf, test.appPath)

			if diff := cmp.Diff(test.want, cf.Config.Env); diff != "" {
				t.Errorf("updatePath() diff (-want +got):\n%s", diff)
			}
		})
	}
}
