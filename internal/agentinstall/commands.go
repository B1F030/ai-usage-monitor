// SPDX-License-Identifier: SUL-1.0

package agentinstall

import (
	"fmt"
	"strings"
)

// Commands loads a bootstrap script from the configured Hub and passes
// enrollment credentials only to that script, never in a download URL.
func Commands(hub, org, key, token string) (shellCommand, powershellCommand string) {
	scheme, err := Scheme(hub)
	if err != nil {
		return "", ""
	}
	sh := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	ps := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	return fmt.Sprintf(
			`installer=$(curl --disable --fail --silent --show-error --location --max-redirs 0 --proto %s %s) && [ -n "$installer" ] && sh -c "$installer" ai-usage-monitor-install %s %s %s %s && export PATH="$HOME/.local/bin:$PATH"`,
			sh("="+scheme), sh(hub+ShellPath), sh(hub), sh(org), sh(key), sh(token)),
		fmt.Sprintf(
			`& { $installer = (Invoke-WebRequest -UseBasicParsing -ErrorAction Stop -MaximumRedirection 0 -Uri %s).Content; & ([ScriptBlock]::Create($installer)) -HubUrl %s -Organization %s -HubKey %s -EnrollToken %s }`,
			ps(hub+PowerShellPath), ps(hub), ps(org), ps(key), ps(token))
}
