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

package options

import "testing"

func TestValidateJobs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		jobs    int
		wantErr bool
	}{
		{name: "negative", jobs: -1, wantErr: true},
		{name: "zero uses default", jobs: 0},
		{name: "positive", jobs: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			po := &PublishOptions{}
			bo := &BuildOptions{ConcurrentBuilds: tc.jobs}
			err := Validate(po, bo)
			if tc.wantErr && err == nil {
				t.Errorf("Validate with jobs=%d: got nil error, want error", tc.jobs)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("Validate with jobs=%d: got %v, want nil", tc.jobs, err)
			}
		})
	}
}
