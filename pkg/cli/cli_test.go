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

package cli

import (
	"testing"
	"time"

	"github.com/brightpuddle/aci-collector/pkg/aci"
	"github.com/brightpuddle/aci-collector/pkg/config"
	"github.com/brightpuddle/aci-collector/pkg/requests"

	"github.com/stretchr/testify/assert"
	"github.com/tidwall/gjson"
	"gopkg.in/h2non/gock.v1"
)

type mockArchiveWriter struct {
	files map[string][]byte
}

func (a mockArchiveWriter) Close() error {
	return nil
}

func (a mockArchiveWriter) Add(name string, content []byte) error {
	a.files[name] = content
	return nil
}

func TestFetch(t *testing.T) {
	a := assert.New(t)
	defer gock.Off()

	// Mock API
	gock.New("https://apic").
		Get("/api/class/myClass.json").
		Reply(200).
		BodyString(aci.Body{}.
			Set("imdata.0.myClass.attributes.dn", "uni/my-zero").
			Set("imdata.1.myClass.attributes.dn", "uni/my-one").
			Str)

	// Test client
	client, _ := aci.NewClient("apic", "usr", "pwd")
	client.LastRefresh = time.Now()
	gock.InterceptClient(client.HTTPClient)

	// Test request
	req := requests.Request{
		Class: "myClass",
	}

	// Mock archive
	arc := mockArchiveWriter{
		files: make(map[string][]byte),
	}

	// Write zip
	err := Fetch(client, req, arc, config.FabricConfig{})
	a.NoError(err)

	// Verify content written to mock archive
	content, ok := arc.files["myClass.json"]
	a.True(ok)
	classes := gjson.ParseBytes(content).Get("imdata.#.myClass.attributes")
	a.Equal("uni/my-zero", classes.Get("0.dn").Str)
	a.Equal("uni/my-one", classes.Get("1.dn").Str)
}
