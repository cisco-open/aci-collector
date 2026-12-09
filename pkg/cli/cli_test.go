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
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/brightpuddle/aci-collector/pkg/aci"
	"github.com/brightpuddle/aci-collector/pkg/archive"
	"github.com/brightpuddle/aci-collector/pkg/config"
	"github.com/brightpuddle/aci-collector/pkg/requests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"gopkg.in/h2non/gock.v1"
)

type mockArchiveWriter struct {
	files map[string][]byte
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestFetchPagination(t *testing.T) {
	for _, count := range []int{1, 2, 3, 4, 7} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			client, err := aci.NewClient("apic", "usr", "pwd")
			require.NoError(t, err)
			client.LastRefresh = time.Now()
			client.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Query().Get("query-target-filter") != "filter" {
					return nil, fmt.Errorf("filter missing")
				}
				if r.URL.Query().Get("page-size") == "" {
					return response(400, `{"imdata":[{"error":{"attributes":{"text":"Unable to process the query, result dataset is too big"}}}]}`), nil
				}
				page := 0
				if value := r.URL.Query().Get("page"); value != "" {
					parsed, parseErr := strconv.Atoi(value)
					if parseErr != nil {
						return nil, parseErr
					}
					page = parsed
				}
				var objects []map[string]any
				for i := page * 2; i < (page+1)*2 && i < count; i++ {
					objects = append(objects, map[string]any{"myClass": map[string]any{"attributes": map[string]string{"dn": fmt.Sprintf("uni/item-%d", i)}}})
				}
				body, err := json.Marshal(map[string]any{"totalCount": strconv.Itoa(count), "imdata": objects})
				if err != nil {
					return nil, err
				}
				return response(200, string(body)), nil
			})
			pageSize, batchSize, retries := 2, 3, 0
			cfg := config.FabricConfig{PageSize: &pageSize, BatchSize: &batchSize, RequestRetryCount: &retries}
			arc := mockArchiveWriter{files: make(map[string][]byte)}
			err = Fetch(client, requests.Request{Class: "myClass", Query: map[string]string{"query-target-filter": "filter"}}, arc, cfg)
			require.NoError(t, err)
			require.Len(t, arc.files, (count+1)/2)
			seen := map[string]bool{}
			for name, content := range arc.files {
				require.NotEqual(t, "myClass.json", name)
				for _, object := range gjson.ParseBytes(content).Get("imdata").Array() {
					dn := object.Get("myClass.attributes.dn").String()
					require.False(t, seen[dn], "duplicate %s", dn)
					seen[dn] = true
				}
			}
			require.Len(t, seen, count)
		})
	}
}

func TestFetchFailureDoesNotArchivePartialClass(t *testing.T) {
	for _, fail := range []string{"initial", "invalid-response", "page", "invalid-count", "changed-count", "short-page"} {
		t.Run(fail, func(t *testing.T) {
			client, err := aci.NewClient("apic", "usr", "pwd")
			require.NoError(t, err)
			client.LastRefresh = time.Now()
			client.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Query().Get("page-size") == "" {
					if fail == "initial" {
						return response(503, "{}"), nil
					}
					if fail == "invalid-response" {
						return response(200, `{"imdata":[{"error":{"attributes":{"text":"failure"}}}]}`), nil
					}
					return response(400, `{"imdata":[{"error":{"attributes":{"text":"Unable to process the query, result dataset is too big"}}}]}`), nil
				}
				if fail == "page" && r.URL.Query().Get("page") == "1" {
					return response(503, "{}"), nil
				}
				if fail == "invalid-count" {
					return response(200, `{"totalCount":"invalid","imdata":[]}`), nil
				}
				if fail == "changed-count" && r.URL.Query().Get("page") == "1" {
					return response(200, `{"totalCount":"4","imdata":[{"myClass":{"attributes":{"dn":"uni/2"}}}]}`), nil
				}
				if fail == "short-page" {
					return response(200, `{"totalCount":"3","imdata":[{"myClass":{"attributes":{"dn":"uni/0"}}}]}`), nil
				}
				return response(200, `{"totalCount":"3","imdata":[{"myClass":{"attributes":{"dn":"uni/0"}}},{"myClass":{"attributes":{"dn":"uni/1"}}}]}`), nil
			})
			pageSize, batchSize, retries := 2, 1, 0
			cfg := config.FabricConfig{PageSize: &pageSize, BatchSize: &batchSize, RequestRetryCount: &retries}
			arc := mockArchiveWriter{files: make(map[string][]byte)}
			require.Error(t, Fetch(client, requests.Request{Class: "myClass"}, arc, cfg))
			require.Empty(t, arc.files)
		})
	}
}

type failingArchiveWriter struct{}

func (failingArchiveWriter) Add(string, []byte) error { return fmt.Errorf("archive failed") }
func (failingArchiveWriter) Close() error             { return nil }

func TestFetchPropagatesArchiveError(t *testing.T) {
	client, err := aci.NewClient("apic", "usr", "pwd")
	require.NoError(t, err)
	client.LastRefresh = time.Now()
	client.HTTPClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(200, `{"totalCount":"0","imdata":[]}`), nil
	})
	err = Fetch(client, requests.Request{Class: "myClass"}, failingArchiveWriter{}, config.FabricConfig{})
	require.ErrorContains(t, err, "archive failed")
}

func TestPaginationRejectsInvalidPageSize(t *testing.T) {
	client, err := aci.NewClient("apic", "usr", "pwd")
	require.NoError(t, err)
	client.LastRefresh = time.Now()
	client.HTTPClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return response(400, `{"imdata":[{"error":{"attributes":{"text":"Unable to process the query, result dataset is too big"}}}]}`), nil
	})
	pageSize, retries := 0, 0
	arc := mockArchiveWriter{files: make(map[string][]byte)}
	err = Fetch(client, requests.Request{Class: "myClass"}, arc, config.FabricConfig{PageSize: &pageSize, RequestRetryCount: &retries})
	require.ErrorContains(t, err, "page size")
	require.Empty(t, arc.files)
}

func TestFetchPaginationWritesCompleteZIP(t *testing.T) {
	client, err := aci.NewClient("apic", "usr", "pwd")
	require.NoError(t, err)
	client.LastRefresh = time.Now()
	client.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("page-size") == "" {
			return response(400, `{"imdata":[{"error":{"attributes":{"text":"Unable to process the query, result dataset is too big"}}}]}`), nil
		}
		page := r.URL.Query().Get("page")
		return response(200, fmt.Sprintf(`{"totalCount":"3","imdata":[{"myClass":{"attributes":{"dn":"uni/%s"}}}]}`, page)), nil
	})
	pageSize, batchSize, retries := 1, 2, 0
	cfg := config.FabricConfig{PageSize: &pageSize, BatchSize: &batchSize, RequestRetryCount: &retries}
	path := filepath.Join(t.TempDir(), "collection.zip")
	writer, err := archive.NewWriter(path)
	require.NoError(t, err)
	require.NoError(t, Fetch(client, requests.Request{Class: "myClass"}, writer, cfg))
	require.NoError(t, writer.Close())
	result, err := zip.OpenReader(path)
	require.NoError(t, err)
	defer result.Close()
	require.Len(t, result.File, 3)
	for page, file := range result.File {
		require.Equal(t, fmt.Sprintf("myClass-%d.json", page), file.Name)
		content, err := file.Open()
		require.NoError(t, err)
		data, err := io.ReadAll(content)
		require.NoError(t, err)
		require.NoError(t, content.Close())
		require.Equal(t, fmt.Sprintf("uni/%d", page), gjson.ParseBytes(data).Get("imdata.0.myClass.attributes.dn").String())
	}
}

func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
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
