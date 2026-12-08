// SPDX-License-Identifier: Apache-2.0

// Copyright 2026 Cisco Systems, Inc. and their affiliates

// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at

// http://www.apache.org/licenses/LICENSE-2.0

// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package ssh

import (
	"testing"

	"github.com/brightpuddle/aci-collector/pkg/requests"
	"github.com/stretchr/testify/assert"
)

func TestParseHost(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"bare IP", "192.168.1.1", "192.168.1.1"},
		{"https scheme", "https://192.168.1.1", "192.168.1.1"},
		{"http scheme", "http://192.168.1.1", "192.168.1.1"},
		{"IP with port", "192.168.1.1:443", "192.168.1.1"},
		{"https with port", "https://192.168.1.1:443", "192.168.1.1"},
		{"hostname", "apic.example.com", "apic.example.com"},
		{"https hostname", "https://apic.example.com", "apic.example.com"},
		{"hostname with trailing slash", "https://apic.example.com/", "apic.example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseHost(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCLIRequestsValid(t *testing.T) {
	a := assert.New(t)

	for _, r := range requests.CLIRequests {
		a.NotEmpty(r.Command, "CLIRequest.Command must not be empty")
		a.NotEmpty(r.Filename, "CLIRequest.Filename must not be empty")
		a.True(
			len(r.Filename) > 4 && r.Filename[len(r.Filename)-4:] == ".txt",
			"CLIRequest.Filename must end in .txt: %s", r.Filename,
		)
	}
}
