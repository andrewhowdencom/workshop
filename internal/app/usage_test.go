package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/adrg/xdg"
	"github.com/andrewhowdencom/ore/artifact"
	"github.com/andrewhowdencom/ore/ledger"
	"github.com/andrewhowdencom/ore/provider"
	"github.com/andrewhowdencom/ore/x/slash"
	"github.com/andrewhowdencom/workshop/internal/threadusage"
	"github.com/stretchr/testify/require"
)

func TestThreadUsage_ConversationRetrySubagentAndCompaction(t *testing.T) {
	root := t.TempDir()
	prev := xdg.DataHome
	xdg.DataHome = root
	t.Cleanup(func() { xdg.DataHome = prev })
	dir := filepath.Join(root, "workshop", "subagents")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "research.md"), []byte("---\ndescription: Research the prompt.\n---\nReturn structured findings."), 0o600))

	var chatCalls, compactCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		switch req.Model {
		case "summary-model":
			if compactCalls.Add(1) == 1 {
				writeUsageStream(w, `{"content":"truncated"}`, "length", 50, 5, 0)
			} else {
				writeUsageStream(w, `{"content":"summary"}`, "stop", 40, 4, 0)
			}
		case "chat-model":
			switch chatCalls.Add(1) {
			case 1:
				w.Header().Set("Retry-After", "0.01")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprint(w, `{"error":{"message":"retry"}}`)
			case 2:
				writeUsageStream(w, `{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"research","arguments":"{\"prompt\":\"investigate\"}"}}]}`, "tool_calls", 100, 10, 80)
			case 3:
				writeUsageStream(w, `{"content":"{\"status\":\"success\",\"summary\":\"found it\"}"}`, "stop", 20, 2, 0)
			case 4, 5:
				writeUsageStream(w, `{"content":"finished"}`, "stop", 120, 12, 0)
			default:
				http.Error(w, "unexpected extra model request", http.StatusBadRequest)
			}
		default:
			http.Error(w, "unexpected model", http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg := &config{
		storeDir: root, defaultProviderName: "chat", providerHTTPClient: server.Client(),
		providers: map[string]ProviderConfig{
			"chat":    {Kind: "openai", APIKey: "test", BaseURL: server.URL, Model: "chat-model"},
			"summary": {Kind: "openai", APIKey: "test", BaseURL: server.URL, Model: "summary-model"},
		},
		compaction: CompactionConfig{Provider: "summary", MaxTokens: 200},
	}
	setup, err := setupSession(cfg)
	require.NoError(t, err)
	t.Cleanup(setup.factory.Close)
	sess := setup.newSession()
	t.Cleanup(func() { _ = sess.Close() })
	_, err = sess.Submit(ctx, ledger.RoleUser, artifact.Text{Content: "research this"})
	require.NoError(t, err)
	ag, err := setup.factory.Build(sess)
	require.NoError(t, err)
	_, err = ag.Run(ctx, sess.Thread())
	require.NoError(t, err)
	journal, err := setup.usage.Open(sess.ID())
	require.NoError(t, err)
	require.Equal(t, int32(4), chatCalls.Load())
	require.Equal(t, 4, journal.Summary().Attempts)
	require.Equal(t, threadusage.Count{Tokens: 80, Reports: 3}, journal.Summary().CacheRead)
	require.Equal(t, new(0), journal.Summary().LatestConversation.CacheReadInputTokens)
	require.Equal(t, "↑ 120 · ↓ 12 │ Σ 264* · Σ↻ 80*", metadataValue(sess, tokenUsageStatusKey))

	journaler := newThreadJournaler(setup.repo, sess.ID(), nil)
	require.NoError(t, journaler.Persist(ctx, sess.Thread()))
	cc, ok := setup.handlers[0].(*compactCommand)
	require.True(t, ok)
	before := len(sess.Turns())
	result, err := cc.Handler(ctx, sess.Emitter(), slash.Command{})
	require.NoError(t, err)
	require.Contains(t, result.Notice.Content, "truncated")
	require.Len(t, sess.Turns(), before)
	require.Equal(t, 5, journal.Summary().Attempts)
	require.Equal(t, "↑ 120 · ↓ 12 │ Σ 319* · Σ↻ 80*", metadataValue(sess, tokenUsageStatusKey))
	_, err = cc.Handler(ctx, sess.Emitter(), slash.Command{})
	require.NoError(t, err)
	require.Len(t, sess.Turns(), 1)
	require.NoError(t, journaler.Persist(ctx, sess.Thread()))

	got := journal.Summary()
	require.Equal(t, 6, got.Attempts)
	require.Equal(t, 1, got.MissingUsage)
	require.False(t, got.LegacyHistory)
	require.Equal(t, threadusage.Count{Tokens: 330, Reports: 5}, got.Input)
	require.Equal(t, threadusage.Count{Tokens: 33, Reports: 5}, got.Output)
	require.Equal(t, threadusage.Count{Tokens: 80, Reports: 5}, got.CacheRead)
	require.Zero(t, got.CacheWrite.Reports)
	require.Equal(t, "↑ 120 · ↓ 12 │ Σ 363* · Σ↻ 80*", metadataValue(sess, tokenUsageStatusKey))
	content := runAnalytics(t, setup.slashReg, sess)
	require.Contains(t, content, "| **Thread total** | 6 | 330 (partial) | 33 (partial) | 80 (partial) | unknown |")
	require.Contains(t, content, "| Conversation | chat | chat-model | 3 | 220 (partial) | 22 (partial) | 80 (partial) | unknown |")
	require.Contains(t, content, "| Compaction | summary | summary-model | 2 | 90 | 9 | 0 | unknown |")
	require.Contains(t, content, "| Subagent | chat | chat-model | 1 | 20 | 2 | 0 | unknown |")
	require.Contains(t, content, "**Latest conversation request:** cache reads: 0; cache writes: unknown.")
	require.Contains(t, content, "1 of 6 recorded attempts reported no usage.")
	seen := map[threadusage.Source]int{}
	for _, record := range journal.Records() {
		seen[record.Source]++
		require.Equal(t, "openai", record.Service)
		if record.Source == threadusage.Compaction {
			require.Equal(t, "summary", record.Provider)
			require.Equal(t, "summary-model", record.Model)
		} else {
			require.Equal(t, "chat", record.Provider)
			require.Equal(t, "chat-model", record.Model)
		}
		if record.Outcome == provider.AttemptFailed {
			require.Nil(t, record.Usage.InputTokens)
		}
		require.NoError(t, journal.Record(record))
	}
	require.Equal(t, map[threadusage.Source]int{threadusage.Conversation: 3, threadusage.Subagent: 1, threadusage.Compaction: 2}, seen)
	require.Equal(t, got, journal.Summary())

	resumed, err := setupSession(cfg)
	require.NoError(t, err)
	t.Cleanup(resumed.factory.Close)
	attached, err := resumed.attachSession(ctx, sess.ID())
	require.NoError(t, err)
	t.Cleanup(func() { _ = attached.Close() })
	require.Len(t, attached.Turns(), 1)
	restored, err := resumed.usage.Open(attached.ID())
	require.NoError(t, err)
	require.Equal(t, got, restored.Summary())
	require.Equal(t, journal.Records(), restored.Records())
	publishUsage(attached, restored)
	require.Equal(t, metadataValue(sess, tokenUsageStatusKey), metadataValue(attached, tokenUsageStatusKey))
	expectedUsage, _, _ := strings.Cut(content, "\n\n### Artifact breakdown")
	restoredUsage, _, _ := strings.Cut(runAnalytics(t, resumed.slashReg, attached), "\n\n### Artifact breakdown")
	require.Equal(t, expectedUsage, restoredUsage)
	require.Equal(t, int32(4), chatCalls.Load(), "/analytics must not call the model")
	require.Equal(t, int32(2), compactCalls.Load())
	ag, err = resumed.factory.Build(attached)
	require.NoError(t, err)
	_, err = attached.Submit(ctx, ledger.RoleUser, artifact.Text{Content: "continue"})
	require.NoError(t, err)
	_, err = ag.Run(ctx, attached.Thread())
	require.NoError(t, err)
	require.Equal(t, "↑ 120 · ↓ 12 │ Σ 495* · Σ↻ 80*", metadataValue(attached, tokenUsageStatusKey))
	require.Equal(t, 7, restored.Summary().Attempts)
}

// A failed stream has no assistant turn to backfill. The wire observer still
// supplies usage, and a fresh process can open the thread without a transcript.
func TestThreadUsage_FailedStreamRestoresWithoutTranscript(t *testing.T) {
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":42,\"completion_tokens\":0}}\n\ndata: {\"error\":{\"message\":\"stream stopped\"}}\n\n")
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cfg := &config{storeDir: root, defaultProviderName: "primary", providerHTTPClient: server.Client(),
		providers: map[string]ProviderConfig{"primary": {Kind: "openai", APIKey: "test", BaseURL: server.URL, Model: "chat-model"}},
	}
	setup, err := setupSession(cfg)
	require.NoError(t, err)
	t.Cleanup(setup.factory.Close)
	sess := setup.newSession()
	t.Cleanup(func() { _ = sess.Close() })
	_, err = sess.Submit(ctx, ledger.RoleUser, artifact.Text{Content: "start"})
	require.NoError(t, err)
	ag, err := setup.factory.Build(sess)
	require.NoError(t, err)
	_, err = ag.Run(ctx, sess.Thread())
	require.ErrorContains(t, err, "stream stopped")
	require.Len(t, sess.Turns(), 1)

	resumed, err := setupSession(cfg)
	require.NoError(t, err)
	t.Cleanup(resumed.factory.Close)
	attached, err := resumed.attachSession(ctx, sess.ID())
	require.NoError(t, err)
	t.Cleanup(func() { _ = attached.Close() })
	require.Empty(t, attached.Turns())
	journal, err := resumed.usage.Open(attached.ID())
	require.NoError(t, err)
	require.Len(t, journal.Records(), 1)
	require.Equal(t, provider.AttemptFailed, journal.Records()[0].Outcome)
	require.Equal(t, threadusage.Count{Tokens: 42, Reports: 1}, journal.Summary().Input)
	require.Equal(t, threadusage.Count{Tokens: 0, Reports: 1}, journal.Summary().Output)
	require.Zero(t, journal.Summary().MissingUsage)
	publishUsage(attached, journal)
	require.Equal(t, "↑ 42 · ↓ 0 │ Σ 42 · Σ↻ ?", metadataValue(attached, tokenUsageStatusKey))
	require.Contains(t, runAnalytics(t, resumed.slashReg, attached), "| Conversation | primary | chat-model | 1 | 42 | 0 | unknown | unknown |")
}

func metadataValue(sess metadataReader, key string) string {
	value, _ := sess.GetMetadata(key)
	return value
}

func writeUsageStream(w http.ResponseWriter, delta, finish string, input, output, cached int) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":%s,\"finish_reason\":%q}]}\n\n", delta, finish)
	_, _ = fmt.Fprintf(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":%d,\"completion_tokens\":%d,\"prompt_tokens_details\":{\"cached_tokens\":%d}}}\n\n", input, output, cached)
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}
