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

package build

import "testing"

func TestWithJobs(t *testing.T) {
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
			gbo := &gobuildOpener{}
			err := WithJobs(tc.jobs)(gbo)
			if tc.wantErr && err == nil {
				t.Errorf("WithJobs(%d): got nil error, want error", tc.jobs)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("WithJobs(%d): got %v, want nil", tc.jobs, err)
			}
			if !tc.wantErr && gbo.jobs != tc.jobs {
				t.Errorf("WithJobs(%d): jobs = %d", tc.jobs, gbo.jobs)
			}
		})
	}
}
