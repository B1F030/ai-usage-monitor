// SPDX-License-Identifier: SUL-1.0

package agent

import (
	"crypto/ed25519"
	"fmt"

	"github.com/B1F030/ai-usage-monitor/internal/agentupdate"
)

// UpdateClient uses the enrollment already saved on this device.
func UpdateClient(dataDir string, key ed25519.PublicKey, repository string) (*agentupdate.Client, error) {
	cfg, err := Load(dataDir)
	if err != nil {
		return nil, err
	}
	token, err := loadMachineToken(dataDir)
	if err != nil {
		return nil, fmt.Errorf("reading Agent update device credential: %w", err)
	}
	return agentupdate.NewClient(cfg.HubURL, cfg.OrgID, token, key, repository)
}
