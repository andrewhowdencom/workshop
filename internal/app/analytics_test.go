package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andrewhowdencom/ore/artifact"
	"github.com/andrewhowdencom/ore/ledger"
	"github.com/andrewhowdencom/ore/provider"
	"github.com/andrewhowdencom/ore/session"
	"github.com/andrewhowdencom/ore/x/slash"
	"github.com/andrewhowdencom/workshop/internal/threadusage"
	"github.com/stretchr/testify/require"
)

func runAnalytics(t *testing.T, reg slash.Registry, sess *session.Session) string {
	t.Helper()
	res, err := reg.Intercept(t.Context(), session.UserMessageEvent{Content: "/analytics"}, sess, sess.Emitter())
	require.NoError(t, err)
	require.Nil(t, res.Event, "/analytics must consume the event")
	require.Len(t, res.Notice, 1)
	return res.Notice[0].Content
}

func analyticsRegistry(store *threadusage.Store) slash.Registry {
	reg := slash.NewRegistry()
	reg.Bind("analytics", "", analyticsHandler(store))
	return reg
}

func TestAnalyticsIsReadOnly(t *testing.T) {
	sess := newTestSession(t)
	root := t.TempDir()
	store := threadusage.NewStore(root)
	reg := analyticsRegistry(store)
	content := runAnalytics(t, reg, sess)
	require.Contains(t, content, "Token usage is unavailable.")
	require.NoFileExists(t, filepath.Join(root, "usage-v1", sess.ID(), "history.json"))

	_, err := store.Open(sess.ID())
	require.NoError(t, err)
	content = runAnalytics(t, reg, sess)
	require.Contains(t, content, "No model attempts recorded yet.")
	require.Contains(t, content, "No artifacts in this thread yet.")

	_, err = sess.Submit(t.Context(), ledger.RoleUser, artifact.Text{Content: "example"})
	require.NoError(t, err)
	before := sess.Turns()
	content = runAnalytics(t, reg, sess)
	require.Contains(t, content, "| Kind")
	require.Contains(t, content, "**total**")
	require.Equal(t, before, sess.Turns())
}

func TestTokenDisplayKeepsCumulativeReadsSeparateFromLatest(t *testing.T) {
	sess := newTestSession(t)
	store := threadusage.NewStore(t.TempDir())
	journal, err := store.Open(sess.ID())
	require.NoError(t, err)
	reg := analyticsRegistry(store)
	now := time.Now()
	require.Equal(t, "lifecycle", statusZoneMapping[tokenUsageStatusKey], "totals belong in the highest-priority zone")

	for _, tc := range []struct {
		id, status, latest, totals string
		usage                      artifact.Usage
	}{
		{"first", "↑ 2.4K · ↓ 180 │ Σ 2.6K · Σ↻ 80", "cache reads: 80; cache writes: 10.",
			"| **Thread total** | 1 | 2400 | 180 | 80 | 10 |",
			artifact.Usage{InputTokens: new(2400), OutputTokens: new(180), CacheReadInputTokens: new(80), CacheWriteInputTokens: new(10)}},
		{"second", "↑ 60 · ↓ 0 │ Σ 2.6K · Σ↻ 80", "cache reads: 0; cache writes: 20.",
			"| **Thread total** | 2 | 2460 | 180 | 80 | 30 |",
			artifact.Usage{InputTokens: new(60), OutputTokens: new(0), CacheReadInputTokens: new(0), CacheWriteInputTokens: new(20)}},
		{"third", "↑ ? · ↓ 4 │ Σ 2.6K* · Σ↻ 80*", "cache reads: unknown; cache writes: 0.",
			"| **Thread total** | 3 | 2460 (partial) | 184 | 80 (partial) | 30 |",
			artifact.Usage{OutputTokens: new(4), CacheWriteInputTokens: new(0)}},
		{"fourth", "↑ ? · ↓ ? │ Σ 2.6K* · Σ↻ 80*", "cache reads: unknown; cache writes: unknown.",
			"| **Thread total** | 4 | 2460 (partial) | 184 (partial) | 80 (partial) | 30 (partial) |",
			artifact.Usage{}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			now = now.Add(time.Second)
			require.NoError(t, journal.Record(threadusage.Record{
				ID: tc.id, At: now, Source: threadusage.Conversation,
				Provider: "sample", Model: "model", Outcome: provider.AttemptSucceeded, Usage: tc.usage,
			}))
			publishUsage(sess, journal)
			require.Equal(t, tc.status, metadataValue(sess, tokenUsageStatusKey))
			_, err := sess.Submit(t.Context(), ledger.RoleUser, artifact.Text{Content: tc.id})
			require.NoError(t, err)
			content := runAnalytics(t, reg, sess)
			require.Contains(t, content, tc.latest)
			require.Contains(t, content, tc.totals)
			require.Less(t, strings.Index(content, tc.totals), strings.Index(content, "| Kind"))
			if tc.id == "second" {
				require.Contains(t, content, "**Input + output (Σ):** 2640.")
			}
		})
	}
}

func TestAnalyticsExplainsLegacyRecoveryAndWriteFailure(t *testing.T) {
	sess := newTestSession(t)
	root := t.TempDir()
	data := `{"tx_type":"add_turn","payload":{"turn":{"id":"early","role":"assistant","artifacts":[{"kind":"usage","data":{"prompt_tokens":150,"completion_tokens":30,"total_tokens":180,"cache_read_tokens":80}}]}}}`
	require.NoError(t, os.WriteFile(filepath.Join(root, sess.ID()+".jsonl"), []byte(data+"\n"), 0o600))
	store := threadusage.NewStore(root)
	journal, err := store.Open(sess.ID())
	require.NoError(t, err)
	reg := analyticsRegistry(store)
	publishUsage(sess, journal)
	require.Equal(t, "Σ 30* · Σ↻ 80*", metadataValue(sess, tokenUsageStatusKey))
	content := runAnalytics(t, reg, sess)
	require.Contains(t, content, "| **Thread total** | 0 | unknown | 30 (partial) | 80 (partial) | unknown |")
	require.Contains(t, content, "| Recovered history | unknown | unknown | — | unknown | 30 (partial) | 80 (partial) | unknown |")
	require.Contains(t, content, "No conversation request recorded yet.")
	require.Contains(t, content, "Recovered 1 legacy usage reports")
	require.Contains(t, content, "prompt: 150 (partial); total: 180 (partial)")

	// A failed persistence operation must not masquerade as zero usage.
	require.NoError(t, os.RemoveAll(filepath.Join(root, "usage-v1", sess.ID())))
	require.Error(t, journal.Record(threadusage.Record{ID: "failed-write", At: time.Now(), Source: threadusage.Conversation, Outcome: provider.AttemptFailed}))
	require.Contains(t, runAnalytics(t, reg, sess), "At least one attempt could not be saved to the usage ledger.")
}
