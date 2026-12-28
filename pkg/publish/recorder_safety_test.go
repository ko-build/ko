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

package publish

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/ko/pkg/build"
)

type errClosePublisher struct {
	cb  func(context.Context, build.Result, string) (name.Reference, error)
	err error
}

func (p *errClosePublisher) Publish(ctx context.Context, br build.Result, ref string) (name.Reference, error) {
	return p.cb(ctx, br, ref)
}

func (p *errClosePublisher) Close() error { return p.err }

func TestRecorderConcurrentPublishAndCloseError(t *testing.T) {
	repo := name.MustParseReference("docker.io/ubuntu:latest")
	innerErr := errors.New("inner close failed")
	inner := &errClosePublisher{
		err: innerErr,
		cb: func(_ context.Context, b build.Result, _ string) (name.Reference, error) {
			h, err := b.Digest()
			if err != nil {
				return nil, err
			}
			return repo.Context().Digest(h.String()), nil
		},
	}
	file := filepath.Join(t.TempDir(), "refs.txt")
	rec, err := NewRecorder(inner, file)
	if err != nil {
		t.Fatalf("NewRecorder() = %v", err)
	}

	const n = 8
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			img, err := random.Image(3, 3)
			if err != nil {
				errs <- err
				return
			}
			if _, err := rec.Publish(context.Background(), img, ""); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Publish() = %v", err)
	}

	if err := rec.Close(); !errors.Is(err, innerErr) {
		t.Fatalf("Close() = %v, want %v", err, innerErr)
	}
	// Closing wc must have completed even though inner.Close() failed.
	r := rec.(*recorder)
	if r.wc != nil {
		t.Fatalf("expected recorder writer to be closed and cleared when inner.Close() fails")
	}

	buf, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("os.ReadFile() = %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(buf)), "\n")
	if len(lines) != n {
		t.Fatalf("len(lines) = %d, want %d", len(lines), n)
	}
}
