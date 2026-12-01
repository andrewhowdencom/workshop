package threadusage

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/andrewhowdencom/ore/artifact"
	"github.com/andrewhowdencom/ore/ledger"
	"github.com/andrewhowdencom/ore/provider"
	"github.com/stretchr/testify/require"
)

func TestLegacyBaselineBeforeCompactionAndNewObservations(t *testing.T) {
	root := t.TempDir()
	journal := `{"tx_type":"add_turn","payload":{"turn":{"id":"early","role":"assistant","artifacts":[{"kind":"usage","data":{"prompt_tokens":150,"completion_tokens":30,"total_tokens":180,"cache_read_tokens":80,"cache_write_tokens":10,"thinking_tokens":0}}]}}}
{"tx_type":"add_turn","payload":{"turn":{"id":"summary","parent_id":"early","role":"system","artifacts":[]}}}
{"tx_type":"update_control","payload":{"turn_id":"summary","control":"stop"}}
{"tx_type":"update_tip","payload":{"current_tip":"summary"}}
`
	path := filepath.Join(root, "legacy.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(journal), 0o600))
	repo, err := ledger.NewFileRepository(root)
	require.NoError(t, err)
	turns, tip, err := repo.HydrateThread(t.Context(), "legacy")
	require.NoError(t, err)
	require.Len(t, turns, 2)
	require.Equal(t, ledger.ControlStop, turns[tip].Metadata.Control)

	l, err := NewStore(root).Open("legacy")
	require.NoError(t, err)
	s := l.Summary()
	require.True(t, s.LegacyHistory)
	require.Equal(t, 1, s.LegacyReports)
	require.Equal(t, Count{}, s.Input)
	require.Equal(t, Count{30, 1}, s.Output)
	require.Equal(t, Count{80, 1}, s.CacheRead)
	require.Equal(t, Count{10, 1}, s.CacheWrite)
	require.Equal(t, Count{0, 1}, s.Reasoning)
	require.Equal(t, Count{150, 1}, s.LegacyReportedPrompt)
	require.Equal(t, Count{180, 1}, s.LegacyReportedTotal)

	usage := artifact.Usage{InputTokens: new(100), OutputTokens: new(20), CacheReadInputTokens: new(0)}
	record := Record{ID: "live", At: time.Now().UTC(), Source: Conversation, Outcome: provider.AttemptSucceeded, Usage: usage}
	require.NoError(t, l.Record(record))
	require.NoError(t, repo.SaveTurn(t.Context(), "legacy", &ledger.Turn{ID: "after", Role: ledger.RoleAssistant, ParentID: "summary", Artifacts: []artifact.Artifact{usage}}))
	restored, err := NewStore(root).Open("legacy")
	require.NoError(t, err)
	require.NoError(t, restored.Record(record))
	require.Equal(t, l.Summary(), restored.Summary())
	s = restored.Summary()
	require.Equal(t, 1, s.Attempts)
	require.Equal(t, 1, s.LegacyReports)
	require.Equal(t, Count{100, 1}, s.Input)
	require.Equal(t, Count{50, 2}, s.Output)
	require.Equal(t, Count{80, 2}, s.CacheRead)
	require.True(t, s.LegacyHistory)
	// The saved baseline and attempts are sufficient even without the transcript.
	require.NoError(t, os.Remove(path))
	withoutTranscript, err := NewStore(root).Open("legacy")
	require.NoError(t, err)
	require.Equal(t, s, withoutTranscript.Summary())
}

func TestReplayConcurrentCancelledAndFailedAttempts(t *testing.T) {
	root := t.TempDir()
	l, err := NewStore(root).Open("thread")
	require.NoError(t, err)
	now := time.Now().UTC()
	records := []Record{
		{ID: "failed", At: now, Source: Compaction, Outcome: provider.AttemptFailed, Usage: artifact.Usage{InputTokens: new(17)}},
		{ID: "canceled", At: now, Source: Subagent, Outcome: provider.AttemptCanceled, Usage: artifact.Usage{InputTokens: new(12), OutputTokens: new(0)}},
		{ID: "no-report", At: now, Source: Conversation, Outcome: provider.AttemptCanceled},
	}
	var wg sync.WaitGroup
	for range 4 {
		for _, r := range records {
			wg.Go(func() {
				if err := l.Record(r); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	other, err := NewStore(root).Open("unrelated")
	require.NoError(t, err)
	require.Zero(t, other.Summary().Attempts)
	restored, err := NewStore(root).Open("thread")
	require.NoError(t, err)
	require.Equal(t, l.Summary(), restored.Summary())
	got := restored.Summary()
	require.Equal(t, 3, got.Attempts)
	require.Equal(t, 1, got.MissingUsage)
	require.Equal(t, Count{29, 2}, got.Input)
	require.Equal(t, Count{0, 1}, got.Output)
	require.False(t, got.LegacyHistory)
	require.ElementsMatch(t, records, restored.Records())
	require.NoError(t, os.Remove(filepath.Join(root, "usage-v1", "thread", "history.json")))
	_, err = NewStore(root).Open("thread")
	require.ErrorContains(t, err, "missing history baseline")
}

func TestLegacySnapshotUsedOnlyWithoutJournal(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"snapshot", "both"} {
		data := fmt.Sprintf(`{"id":%q,"turns":[{"id":"turn","role":"assistant","artifacts":[{"kind":"usage","data":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}]}]}`, id)
		require.NoError(t, os.WriteFile(filepath.Join(root, id+".json"), []byte(data), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "both.jsonl"), []byte(`{"tx_type":"add_turn","payload":{"turn":{"id":"turn","role":"assistant","artifacts":[{"kind":"usage","data":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}]}}}`), 0o600))
	for _, id := range []string{"snapshot", "both"} {
		l, err := NewStore(root).Open(id)
		require.NoError(t, err)
		require.Equal(t, 1, l.Summary().LegacyReports)
		require.Equal(t, Count{23, 1}, l.Summary().LegacyReportedTotal)
	}
}

func TestDuplicateAttemptAgainstUnrefreshedLedger(t *testing.T) {
	root := t.TempDir()
	first, err := NewStore(root).Open("thread")
	require.NoError(t, err)
	second, err := NewStore(root).Open("thread")
	require.NoError(t, err)
	r := Record{ID: "shared", At: time.Now().UTC(), Source: Conversation, Outcome: provider.AttemptSucceeded, Usage: artifact.Usage{InputTokens: new(11)}}
	require.NoError(t, first.Record(r))
	replay := r
	replay.At = r.At.Add(time.Second)
	require.NoError(t, second.Record(replay))
	require.Equal(t, []Record{r}, second.Records())
	require.Equal(t, first.Summary(), second.Summary())
}
