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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/brightpuddle/aci-collector/pkg/aci"
	"github.com/brightpuddle/aci-collector/pkg/archive"
	"github.com/brightpuddle/aci-collector/pkg/config"
	"github.com/brightpuddle/aci-collector/pkg/requests"

	"golang.org/x/sync/errgroup"

	"github.com/brightpuddle/aci-collector/pkg/log"

	"github.com/tidwall/gjson"
)

// getLogger returns a logger with fabric context if a fabric name is set.
func getLogger(cfg config.FabricConfig) log.Logger {
	if cfg.GetFabricName() != "" {
		return log.WithFabric(cfg.GetFabricName())
	}
	return log.New()
}

// GetClient creates an ACI host client
func GetClient(cfg config.FabricConfig) (aci.Client, error) {
	// Sanatize username against quotes
	cfg.Password = strings.ReplaceAll(cfg.Password, "\"", "\\\"")
	client, err := aci.NewClient(
		cfg.URL, cfg.Username, cfg.Password,
		aci.RequestTimeout(600),
	)
	if err != nil {
		return aci.Client{}, fmt.Errorf("failed to create ACI client: %v", err)
	}

	// Get logger with fabric context
	logger := getLogger(cfg)

	// Authenticate
	logger.Info().Str("host", cfg.URL).Msg("APIC host")
	logger.Info().Str("user", cfg.Username).Msg("APIC username")
	logger.Info().Msg("Authenticating to the APIC...")
	if err := client.Login(); err != nil {
		return aci.Client{}, fmt.Errorf("cannot authenticate to the APIC at %s: %v", cfg.URL, err)
	}
	return client, nil
}

func fetchWithRetry(
	client aci.Client,
	path string,
	cfg config.FabricConfig,
	mods []func(*aci.Req),
) (gjson.Result, error) {
	res, err := client.Get(path, mods...)
	if errors.Is(err, aci.ErrDatasetTooBig) {
		return res, err
	}

	// Get logger with fabric context
	logger := getLogger(cfg)

	// Retry for requestRetryCount times
	for retries := 0; err != nil && retries < cfg.GetRequestRetryCount(); retries++ {
		logger.Warn().Err(err).Msgf("request failed for %s. Retrying after %d seconds.",
			path, cfg.GetRetryDelay())
		time.Sleep(time.Second * time.Duration(cfg.GetRetryDelay()))
		res, err = client.Get(path, mods...)
		if errors.Is(err, aci.ErrDatasetTooBig) {
			return res, err
		}
	}
	if err != nil {
		return res, fmt.Errorf("request failed for %s: %w", path, err)
	}
	return res, nil
}

// Fetch fetches data via API and writes it to the provided archive.
func Fetch(client aci.Client, req requests.Request, arc archive.Writer, cfg config.FabricConfig) error {
	path := "/api/class/" + req.Class
	startTime := time.Now()

	// Get logger with fabric context
	logger := getLogger(cfg)

	logger.Debug().Time("start_time", startTime).Msgf("begin: %s", req.Class)
	logger.Debug().Msgf("fetching %s...", req.Class)

	mods := []func(*aci.Req){}
	for k, v := range req.Query {
		mods = append(mods, aci.Query(k, v))
	}

	res, err := fetchWithRetry(client, path, cfg, mods)
	if errors.Is(err, aci.ErrDatasetTooBig) {
		if err := paginate(client, req, arc, cfg, mods); err != nil {
			return err
		}
	} else {
		if err != nil {
			return err
		}
		if !gjson.Valid(res.Raw) || !res.Get("imdata").IsArray() || res.Get("imdata.0.error").Exists() {
			return fmt.Errorf("invalid APIC response for %s", req.Class)
		}
		if err := arc.Add(req.Class+".json", []byte(res.Raw)); err != nil {
			return fmt.Errorf("failed to archive %s: %w", req.Class, err)
		}
	}

	logger.Info().Msgf("%s complete", req.Class)
	logger.Debug().
		TimeDiff("elapsed_time", time.Now(), startTime).
		Msgf("done: %s", req.Class)
	return nil
}

func paginate(
	client aci.Client,
	req requests.Request,
	arc archive.Writer,
	cfg config.FabricConfig,
	mods []func(*aci.Req),
) (resultErr error) {
	path := "/api/class/" + req.Class
	logger := getLogger(cfg)
	pageSize, batchSize := cfg.GetPageSize(), cfg.GetBatchSize()
	if pageSize <= 0 || batchSize <= 0 {
		return fmt.Errorf("page size and batch size must be positive for %s", req.Class)
	}
	if _, ok := req.Query["page"]; ok {
		return fmt.Errorf("cannot automatically paginate %s with an explicit page query", req.Class)
	}
	if _, ok := req.Query["page-size"]; ok {
		return fmt.Errorf("cannot automatically paginate %s with an explicit page-size query", req.Class)
	}
	logger.Info().Msgf("fetching large dataset for %s...", req.Class)
	pageMods := append(append([]func(*aci.Req){}, mods...), aci.Query("page-size", strconv.Itoa(pageSize)))
	firstMods := append(append([]func(*aci.Req){}, pageMods...), aci.Query("page", "0"))
	res, err := fetchWithRetry(client, path, cfg, firstMods)
	if err != nil {
		return fmt.Errorf("failed to fetch page 0 for %s: %w", req.Class, err)
	}
	cnt, err := strconv.Atoi(res.Get("totalCount").String())
	if err != nil || cnt < 0 {
		return fmt.Errorf("invalid totalCount for %s: %q", req.Class, res.Get("totalCount").String())
	}
	if err := validatePage(res, req.Class, 0, pageSize, cnt); err != nil {
		return err
	}
	logger.Info().Msgf("Total record count for %s: %d", req.Class, cnt)
	if cnt == 0 {
		if err := arc.Add(req.Class+".json", []byte(res.Raw)); err != nil {
			return fmt.Errorf("failed to archive %s: %w", req.Class, err)
		}
		return nil
	}
	pages := 1 + (cnt-1)/pageSize
	dir, err := os.MkdirTemp("", "aci-collector-pages-")
	if err != nil {
		return fmt.Errorf("failed to stage pages for %s: %w", req.Class, err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("failed to remove staged pages for %s: %w", req.Class, err))
		}
	}()
	pagePath := func(page int) string { return filepath.Join(dir, strconv.Itoa(page)+".json") }
	if err := os.WriteFile(pagePath(0), []byte(res.Raw), 0600); err != nil {
		return fmt.Errorf("failed to stage page 0 for %s: %w", req.Class, err)
	}
	for i := 1; i < pages; i += batchSize {
		var g errgroup.Group
		for j := i; j < i+batchSize && j < pages; j++ {
			page := j
			g.Go(func() error {
				logger.Info().Msgf("fetching page %d of %d for %s...", page, pages, req.Class)
				mods := append(append([]func(*aci.Req){}, pageMods...), aci.Query("page", strconv.Itoa(page)))
				res, err := fetchWithRetry(client, path, cfg, mods)
				if err != nil {
					return fmt.Errorf("failed to fetch page %d for %s: %w", page, req.Class, err)
				}
				if err := validatePage(res, req.Class, page, pageSize, cnt); err != nil {
					return err
				}
				if err := os.WriteFile(pagePath(page), []byte(res.Raw), 0600); err != nil {
					return fmt.Errorf("failed to stage page %d for %s: %w", page, req.Class, err)
				}
				return nil
			})
		}
		if err := g.Wait(); err != nil {
			return err
		}
	}
	for page := 0; page < pages; page++ {
		body, err := os.ReadFile(pagePath(page))
		if err != nil {
			return fmt.Errorf("failed to read staged page %d for %s: %w", page, req.Class, err)
		}
		if err := arc.Add(fmt.Sprintf("%s-%d.json", req.Class, page), body); err != nil {
			return fmt.Errorf("failed to archive page %d for %s: %w", page, req.Class, err)
		}
	}
	return nil
}

func validatePage(res gjson.Result, class string, page, pageSize, total int) error {
	if !gjson.Valid(res.Raw) || !res.Get("imdata").IsArray() || res.Get("imdata.0.error").Exists() {
		return fmt.Errorf("invalid APIC response for %s page %d", class, page)
	}
	count, err := strconv.Atoi(res.Get("totalCount").String())
	if err != nil || count != total {
		return fmt.Errorf("inconsistent totalCount for %s page %d", class, page)
	}
	expected := total - page*pageSize
	if expected > pageSize {
		expected = pageSize
	}
	if actual := len(res.Get("imdata").Array()); actual != expected {
		return fmt.Errorf("incomplete %s page %d: expected %d objects, got %d", class, page, expected, actual)
	}
	return nil
}
