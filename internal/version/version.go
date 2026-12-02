// SPDX-License-Identifier: SUL-1.0

// Package version holds the product name and build version shared by the hub
// and the agent.
package version

const Name = "ai-usage-monitor"
const ProductName = "AI Usage Monitor"
const HubBinary = "aum"

// Version is set at build time with -ldflags "-X github.com/B1F030/ai-usage-monitor/internal/version.Version=v1.2.3".
var Version = "dev"

// Managed builds embed a release sequence and one trust source: an offline
// signing public key or the repository for immutable GitHub releases.
var AgentUpdateKey string
var AgentUpdateRepository string
var AgentReleaseSequence = "0"

// AgentBinary is the agent's executable name.
const AgentBinary = "aum-agent"
const AgentDataDir = Name + "-agent"

// LegacyAgentBinary also names the binary in the original release archives.
const LegacyAgentBinary = "ai-monitor-agent"
const LegacyWindowsFolder = "AI Monitor"
