// SPDX-License-Identifier: SUL-1.0

// Package registry lists every provider compiled into the hub. Adding a
// provider is one line in All.
package registry

import (
	"github.com/B1F030/ai-usage-monitor/internal/provider"
	"github.com/B1F030/ai-usage-monitor/internal/provider/anthropic"
	"github.com/B1F030/ai-usage-monitor/internal/provider/copilot"
	"github.com/B1F030/ai-usage-monitor/internal/provider/deepseek"
	"github.com/B1F030/ai-usage-monitor/internal/provider/googleaistudio"
	"github.com/B1F030/ai-usage-monitor/internal/provider/manual"
	"github.com/B1F030/ai-usage-monitor/internal/provider/moonshot"
	"github.com/B1F030/ai-usage-monitor/internal/provider/openai"
	"github.com/B1F030/ai-usage-monitor/internal/provider/openrouter"
	"github.com/B1F030/ai-usage-monitor/internal/provider/typesafe"
	"github.com/B1F030/ai-usage-monitor/internal/provider/xai"
	"github.com/B1F030/ai-usage-monitor/internal/provider/zai"
)

// All returns every provider, in catalog display order: API adapters first,
// then catalog-only entries.
func All(c *provider.HTTPClient) []provider.Provider {
	ps := []provider.Provider{
		openrouter.New(c),
		anthropic.New(c),
		openai.New(c),
		xai.New(c),
		deepseek.New(c),
		moonshot.New(c),
		zai.New(c),
		zai.NewAPI(c),
		googleaistudio.New(c),
		typesafe.New(c),
		copilot.New(c),
	}
	return append(ps, manual.All()...)
}

// ByID finds a provider by its Info().ID.
func ByID(ps []provider.Provider, id string) (provider.Provider, bool) {
	for _, p := range ps {
		if p.Info().ID == id {
			return p, true
		}
	}
	return nil, false
}
