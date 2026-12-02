// SPDX-License-Identifier: SUL-1.0

package pricing_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/B1F030/ai-usage-monitor/internal/pricing"
	"github.com/B1F030/ai-usage-monitor/internal/provider/providertest"
)

func TestParseLiteLLMGolden(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "litellm.fixture.json"))
	if err != nil {
		t.Fatalf("opening fixture: %v", err)
	}
	defer f.Close()

	prices, err := pricing.ParseLiteLLM(f)
	if err != nil {
		t.Fatalf("parsing fixture: %v", err)
	}
	providertest.Golden(t, "litellm", prices)
}
