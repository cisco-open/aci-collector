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
	"fmt"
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
	if err != nil && err.Error() == "result dataset is too big" {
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
	}
	if err != nil {
		return res, fmt.Errorf("request failed for %s: %v", path, err)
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

	// Handle tenants individually for scale purposes
	res, err := fetchWithRetry(client, path, cfg, mods)
	if err != nil && err.Error() == "result dataset is too big" {
		if err := paginate(client, req, arc, cfg, mods); err != nil {
			return err
		}
	}

	logger.Info().Msgf("%s complete", req.Class)
	err = arc.Add(req.Class+".json", []byte(res.Raw))
	if err != nil {
		return err
	}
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
) error {
	path := "/api/class/" + req.Class

	// Get logger with fabric context
	logger := getLogger(cfg)

	logger.Info().Msgf("fetching large dataset for %s...", req.Class)
	mods = append(mods, aci.Query("page-size", strconv.Itoa(cfg.GetPageSize())))

	logger.Info().Msgf("fetching page 0 for %s...", req.Class)
	res, err := fetchWithRetry(client, path, cfg, mods)
	if err != nil {
		return err
	}

	cnt, _ := strconv.Atoi(res.Get("totalCount").Str)

	logger.Info().Msgf("Total record count for %s: %d", req.Class, cnt)
	pages := cnt / cfg.GetPageSize()

	batch := 1
	for i := 0; i < pages; i += cfg.GetBatchSize() {
		var g errgroup.Group
		logger.Info().Msg(strings.Repeat("*", 30))
		logger.Info().Msgf("Fetching paginated request batch %d", batch)
		logger.Info().Msg(strings.Repeat("*", 30))
		for j := i; j < i+cfg.GetBatchSize() && j < pages; j++ {
			page := j
			g.Go(func() error {
				// Get logger with fabric context for goroutine
				pageLogger := getLogger(cfg)

				pageLogger.Info().Msgf("fetching page %d of %d for %s...", page, pages, req.Class)
				mods := append(mods, aci.Query("page", strconv.Itoa(page)))
				res, err := fetchWithRetry(client, path, cfg, mods)
				if err != nil {
					return fmt.Errorf("failed to fetch large dataset for %s", req.Class)
				}
				pageLogger.Info().Msgf("%d of %d for %s complete", page, pages, req.Class)
				err = arc.Add(fmt.Sprintf("%s-%d.json", req.Class, page), []byte(res.Raw))
				if err != nil {
					return fmt.Errorf("failed to write large dataset for %s", req.Class)
				}
				return nil
			})
		}
		err = g.Wait()
		if err != nil {
			logger.Error().Err(err).Msg("Error fetching data.")
		}
		batch++
	}
	return nil
}
