// SPDX-License-Identifier: SUL-1.0

package agent

import (
	"encoding/json"
	"github.com/B1F030/ai-usage-monitor/internal/agentlink"
	"github.com/B1F030/ai-usage-monitor/internal/sharing"
	"testing"
	"time"
)

func TestWithdrawnConsentIsCheckedBeforeReplay(t *testing.T) {
	dir := t.TempDir()
	a, err := New(dir, nil, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef("shared")
	at := time.Now().UTC()
	if err := sharing.Allow(dir, ref, at); err != nil {
		t.Fatal(err)
	}
	usage := agentlink.Usage{Events: []agentlink.UsageEvent{
		{Account: ref, MessageID: "old", OccurredAt: at.Add(-time.Second)},
		{Account: ref, MessageID: "shared", OccurredAt: at, Project: "sensitive project"},
		{Account: testRef("private"), MessageID: "other", OccurredAt: at},
	}}
	payload, err := json.Marshal(usage)
	if err != nil {
		t.Fatal(err)
	}
	e := agentlink.Envelope{Type: agentlink.TypeUsage, Payload: payload}
	cleaned, send, err := a.sharedPayload(e)
	if err != nil || !send {
		t.Fatal(send, err)
	}
	rows := cleaned.(agentlink.Usage).Events
	if len(rows) != 1 || rows[0].MessageID != "shared" || rows[0].Project != "" {
		t.Fatal(rows)
	}
	if err = sharing.Revoke(dir, ref); err != nil {
		t.Fatal(err)
	}
	if _, send, err = a.sharedPayload(e); err != nil || send {
		t.Fatal("revoked offline message delivered")
	}
	if err = sharing.Allow(dir, ref, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, send, err = a.sharedPayload(e); err != nil || send {
		t.Fatal("old message delivered after new grant")
	}
}
