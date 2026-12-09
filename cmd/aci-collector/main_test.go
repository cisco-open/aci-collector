// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/brightpuddle/aci-collector/pkg/aci"
	"github.com/brightpuddle/aci-collector/pkg/config"
	"github.com/brightpuddle/aci-collector/pkg/requests"
	"github.com/stretchr/testify/require"
)

type testTransport func(*http.Request) (*http.Response, error)

func (fn testTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

type testArchive struct{}

func (testArchive) Add(string, []byte) error { return nil }
func (testArchive) Close() error             { return nil }

func TestCollectFabricReportsRequestFailure(t *testing.T) {
	client, err := aci.NewClient("apic", "usr", "pwd")
	require.NoError(t, err)
	client.LastRefresh = time.Now()
	client.HTTPClient.Transport = testTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})
	retries := 0
	err = collectFabric(client, testArchive{}, []requests.Request{{Class: "myClass"}, {Class: "otherClass"}}, config.FabricConfig{RequestRetryCount: &retries})
	require.ErrorContains(t, err, "503")
	require.ErrorContains(t, err, "myClass")
	require.ErrorContains(t, err, "otherClass")
}

func TestCollectFabricRejectsInvalidBatchSize(t *testing.T) {
	batchSize := 0
	err := collectFabric(aci.Client{}, testArchive{}, nil, config.FabricConfig{BatchSize: &batchSize})
	require.ErrorContains(t, err, "batch size")
}
