// Copyright 2021 ko Build Authors All Rights Reserved.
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

package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/crane"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"

	"github.com/google/ko/pkg/commands/options"
)

func TestOverrideDefaultBaseImageUsingBuildOption(t *testing.T) {
	namespace := "base"
	s, err := registryServerWithImage(namespace)
	if err != nil {
		t.Fatalf("could not create test registry server: %v", err)
	}
	defer s.Close()
	baseImage := fmt.Sprintf("%s/%s", s.Listener.Addr().String(), namespace)
	wantDigest, err := crane.Digest(baseImage)
	if err != nil {
		t.Fatalf("crane.Digest(%s): %v", baseImage, err)
	}
	wantImage := fmt.Sprintf("%s@%s", baseImage, wantDigest)
	bo := &options.BuildOptions{
		BaseImage: wantImage,
		Platforms: []string{"all"},
	}

	baseFn := getBaseImage(bo)
	_, res, err := baseFn(context.Background(), "ko://example.com/helloworld")
	if err != nil {
		t.Fatalf("getBaseImage(): %v", err)
	}

	digest, err := res.Digest()
	if err != nil {
		t.Fatalf("res.Digest(): %v", err)
	}
	gotDigest := digest.String()
	if gotDigest != wantDigest {
		t.Errorf("got digest %s, wanted %s", gotDigest, wantDigest)
	}
}

func TestGetBaseImageLocalHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bo := &options.BuildOptions{
		BaseImage: "ko.local/does-not-exist",
	}
	_, _, err := getBaseImage(bo)(ctx, "ko://example.com/helloworld")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("getBaseImage() = %v, want context.Canceled", err)
	}
}

func TestGetBaseImageConcurrentFetch(t *testing.T) {
	s, err := registryServerWithImage("base")
	if err != nil {
		t.Fatalf("could not create test registry server: %v", err)
	}
	defer s.Close()

	const workers = 8
	baseImage := fmt.Sprintf("%s/base", s.Listener.Addr().String())
	baseDigest, err := crane.Digest(baseImage)
	if err != nil {
		t.Fatalf("crane.Digest(%s): %v", baseImage, err)
	}

	overrides := make(map[string]string, workers)
	overrideDigests := make(map[string]string, workers)
	sameDigests := make(map[string]string, workers)
	for i := range workers {
		importPath := fmt.Sprintf("example.com/cmd%d", i)
		sameDigests[importPath] = baseDigest

		img, err := random.Image(1024, 1)
		if err != nil {
			t.Fatalf("random.Image(): %v", err)
		}
		ref := fmt.Sprintf("%s/base%d", s.Listener.Addr().String(), i)
		if err := crane.Push(img, ref); err != nil {
			t.Fatalf("crane.Push(%s): %v", ref, err)
		}
		overrides[importPath] = ref
		overrideDigests[importPath] = mustDigest(img).String()
	}

	tests := []struct {
		name      string
		kocache   bool
		bo        *options.BuildOptions
		wantByPkg map[string]string
	}{
		{
			name:      "same_base_no_kocache",
			bo:        &options.BuildOptions{BaseImage: baseImage},
			wantByPkg: sameDigests,
		},
		{
			name:      "same_base_with_kocache_tag",
			kocache:   true,
			bo:        &options.BuildOptions{BaseImage: baseImage},
			wantByPkg: sameDigests,
		},
		{
			name:      "distinct_base_overrides",
			bo:        &options.BuildOptions{BaseImageOverrides: overrides},
			wantByPkg: overrideDigests,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.kocache {
				t.Setenv("KOCACHE", t.TempDir())
			} else {
				t.Setenv("KOCACHE", "")
			}

			baseFn := getBaseImage(tc.bo)
			start := make(chan struct{})
			var ready, wg sync.WaitGroup
			ready.Add(len(tc.wantByPkg))
			for importPath, wantDigest := range tc.wantByPkg {
				wg.Go(func() {
					ready.Done()
					<-start
					_, res, err := baseFn(t.Context(), "ko://"+importPath)
					if err != nil {
						t.Errorf("getBaseImage(%s): %v", importPath, err)
						return
					}
					dig, err := res.Digest()
					if err != nil {
						t.Errorf("res.Digest(%s): %v", importPath, err)
						return
					}
					if got := dig.String(); got != wantDigest {
						t.Errorf("getBaseImage(%s) digest = %s, want %s", importPath, got, wantDigest)
					}
				})
			}
			ready.Wait()
			close(start)
			wg.Wait()
		})
	}
}

func TestCreationTimeIgnoresLocalTimeZone(t *testing.T) {
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	time.Local = time.FixedZone("UTC+5:30", int((5*time.Hour + 30*time.Minute).Seconds()))

	t.Setenv("SOURCE_DATE_EPOCH", "1700000000")
	t.Setenv("KO_DATA_DATE_EPOCH", "1700000000")

	for name, get := range map[string]func() (*v1.Time, error){
		"SOURCE_DATE_EPOCH":  getCreationTime,
		"KO_DATA_DATE_EPOCH": getKoDataCreationTime,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := get()
			if err != nil {
				t.Fatalf("getting time: %v", err)
			}
			// This is how the time ends up in the image config, so it decides the digest.
			b, err := json.Marshal(got)
			if err != nil {
				t.Fatalf("json.Marshal(): %v", err)
			}
			if got, want := string(b), `"2023-11-14T22:13:20Z"`; got != want {
				t.Errorf("got %s, wanted %s", got, want)
			}
		})
	}
}
