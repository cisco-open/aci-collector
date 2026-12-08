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

package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/brightpuddle/aci-collector/pkg/aci"
	"github.com/brightpuddle/aci-collector/pkg/archive"
	"github.com/brightpuddle/aci-collector/pkg/cli"
	"github.com/brightpuddle/aci-collector/pkg/config"
	"github.com/brightpuddle/aci-collector/pkg/log"
	"github.com/brightpuddle/aci-collector/pkg/requests"
	apicssh "github.com/brightpuddle/aci-collector/pkg/ssh"

	"github.com/rs/zerolog"
	"golang.org/x/sync/errgroup"
)

func pause(msg string) {
	fmt.Println(msg)
	var throwaway string
	fmt.Scanln(&throwaway)
}

func main() {
	cfg, err := readArgs()
	if err != nil {
		log.Fatal().Err(err).Msg("Error reading configuration.")
	}

	// Set log level based on verbose flag
	if anyVerbose(cfg) {
		log.SetLevel(zerolog.DebugLevel)
	} else {
		log.SetLevel(zerolog.InfoLevel)
	}

	if len(cfg.Fabrics) > 1 {
		runMultiFabric(cfg)
		return
	}

	runSingleFabric(cfg)
}

func runSingleFabric(cfg *config.Config) {
	fabric := cfg.Fabrics[0].MergeWithGlobal(cfg.Global)

	// Initialize ACI HTTP client
	client, err := cli.GetClient(fabric)
	if err != nil {
		log.Fatal().Err(err).Msg("Error initializing ACI client.")
	}

	// Create results archive
	outputFile := fabric.GetOutputFileName()
	arc, err := archive.NewWriter(outputFile)
	if err != nil {
		log.Fatal().Err(err).Msgf("Error creating archive file: %s.", outputFile)
	}

	// Initiate requests
	reqs, err := requests.GetRequests()
	if err != nil {
		log.Fatal().Err(err).Msgf("Error reading requests.")
	}

	// Allow overriding in-built queries with a single class query
	if fabric.GetClass() != "all" {
		reqs = []requests.Request{{
			Class: fabric.GetClass(),
			Query: fabric.Query,
		}}
	}

	// Run API and SSH CLI collection in parallel.
	// SSH failure is non-fatal: warn and continue so that API data is still collected.
	var g errgroup.Group
	g.Go(func() error {
		return collectFabric(client, arc, reqs, fabric)
	})
	g.Go(func() error {
		if err := apicssh.CollectCLI(fabric, arc); err != nil {
			log.Warn().Err(err).Msg("SSH/CLI collection failed - CLI data will not be available")
		}
		return nil
	})
	collectErr := g.Wait()

	arc.Close()
	log.Info().Msg("====== Complete ======")

	path, err := os.Getwd()
	if err != nil {
		log.Fatal().Err(err).Msg("cannot read current working directory")
	}
	outPath := filepath.Join(path, outputFile)

	if collectErr != nil {
		log.Warn().Err(collectErr).Msg("some data could not be fetched")
		log.Info().Msgf("Available data written to %s.", outPath)
	} else {
		log.Info().Msg("Collection complete.")
		log.Info().Msgf("Please provide %s to Cisco Services for further analysis.", outPath)
	}
	if !fabric.GetConfirm() {
		pause("Press enter to exit.")
	}
}

func runMultiFabric(cfg *config.Config) {
	log.Info().Msgf("Loaded config with %d fabric(s)", len(cfg.Fabrics))

	// Collect each fabric in parallel
	var g errgroup.Group
	outputFiles := make([]string, 0, len(cfg.Fabrics))
	for _, fabric := range cfg.Fabrics {
		fabric := fabric.MergeWithGlobal(cfg.Global)
		outputFiles = append(outputFiles, fabric.GetOutputFileName())
		g.Go(func() error {
			return collectSingleFabric(fabric)
		})
	}

	if err := g.Wait(); err != nil {
		log.Error().Err(err).Msg("Error collecting one or more fabrics")
	}

	if err := createAggregateArchive(outputFiles); err != nil {
		log.Error().Err(err).Msg("Failed to create aggregate archive")
	}

	log.Info().Msg("Multi-fabric collection complete.")
}

func collectSingleFabric(fabric config.FabricConfig) error {
	fabricName := fabric.GetFabricName()
	outputFile := fabric.GetOutputFileName()

	log := log.WithFabric(fabricName)
	log.Info().Msgf("Starting collection for fabric: %s", fabricName)

	// Initialize ACI HTTP client
	client, err := cli.GetClient(fabric)
	if err != nil {
		return fmt.Errorf("error initializing ACI client for %s: %w", fabricName, err)
	}

	// Create results archive
	arc, err := archive.NewWriter(outputFile)
	if err != nil {
		return fmt.Errorf("error creating archive file %s: %w", outputFile, err)
	}
	defer arc.Close()

	// Initiate requests
	reqs, err := requests.GetRequests()
	if err != nil {
		return fmt.Errorf("error reading requests for %s: %w", fabricName, err)
	}

	// Allow overriding in-built queries with a single class query
	if fabric.GetClass() != "all" {
		reqs = []requests.Request{{
			Class: fabric.GetClass(),
			Query: fabric.Query,
		}}
	}

	// Run API and SSH CLI collection in parallel.
	// SSH failure is non-fatal: warn and continue so that API data is still collected.
	var cg errgroup.Group
	cg.Go(func() error {
		return collectFabric(client, arc, reqs, fabric)
	})
	cg.Go(func() error {
		if err := apicssh.CollectCLI(fabric, arc); err != nil {
			log.Warn().Err(err).Msgf("SSH/CLI collection failed for %s - CLI data will not be available", fabricName)
		}
		return nil
	})
	collectErr := cg.Wait()

	path, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("cannot read current working directory: %w", err)
	}
	outPath := filepath.Join(path, outputFile)

	if collectErr != nil {
		log.Warn().Err(collectErr).Msgf("Some data could not be fetched for %s", fabricName)
	}

	log.Info().Str("path", outPath).Msg("Collection complete.")
	return collectErr
}

func collectFabric(
	client aci.Client,
	arc archive.Writer,
	reqs []requests.Request,
	cfg config.FabricConfig,
) error {
	var logger log.Logger
	if cfg.GetFabricName() != "" {
		logger = log.WithFabric(cfg.GetFabricName())
	} else {
		logger = log.New()
	}

	batch := 1
	var firstErr error
	for i := 0; i < len(reqs); i += cfg.GetBatchSize() {
		var g errgroup.Group
		logger.Info().Msgf("Fetching request batch %d", batch)
		for j := i; j < i+cfg.GetBatchSize() && j < len(reqs); j++ {
			req := reqs[j]
			g.Go(func() error {
				return cli.Fetch(client, req, arc, cfg)
			})
		}
		err := g.Wait()
		if err != nil {
			logger.Error().Err(err).Msg("Error fetching data.")
			if firstErr == nil {
				firstErr = err
			}
		}
		batch++
	}
	return firstErr
}

func anyVerbose(cfg *config.Config) bool {
	if cfg.Global.Verbose {
		return true
	}
	for _, fabric := range cfg.Fabrics {
		if fabric.Verbose != nil && *fabric.Verbose {
			return true
		}
	}
	return false
}

func createAggregateArchive(files []string) error {
	const aggregateZip = "aci-collection.zip"
	arc, err := archive.NewWriter(aggregateZip)
	if err != nil {
		return err
	}
	defer arc.Close()

	seen := make(map[string]bool)
	for _, file := range files {
		if file == "" {
			continue
		}
		name := filepath.Base(file)
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, err := os.Stat(file); err != nil {
			log.Warn().Err(err).Msgf("Skipping missing archive: %s", file)
			continue
		}
		content, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("failed to read archive %s: %w", file, err)
		}
		if err := arc.Add(name, content); err != nil {
			return fmt.Errorf("failed to add %s to aggregate archive: %w", file, err)
		}
	}
	return nil
}
