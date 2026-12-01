package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andrewhowdencom/ore/artifact"
	"github.com/andrewhowdencom/ore/ledger"
	"github.com/andrewhowdencom/ore/models"
	"github.com/andrewhowdencom/ore/provider"
	"github.com/andrewhowdencom/ore/session"

	"github.com/andrewhowdencom/workshop/internal/threadusage"
)

type usageOwner struct {
	sess    *session.Session
	journal *threadusage.Ledger
	source  threadusage.Source
}

type usageOwnerKey struct{}
type invocationUsageKey struct{}

type invocationUsage struct {
	owner usageOwner
	err   error // Ore calls the observer synchronously inside this invocation.
}

// usageProvider binds ownership outside retry.New; the observer runs inside it
// for each wire attempt. A disk failure is surfaced, not retried as a model call.
// A shared compactor takes its owner from the slash command's context instead.
type usageProvider struct {
	inner provider.Provider
	owner usageOwner
}

func (p usageProvider) Invoke(ctx context.Context, state ledger.State, spec models.Spec, ch chan<- artifact.Artifact, opts ...provider.InvokeOption) error {
	owner := p.owner
	if owner.journal == nil {
		owner, _ = ctx.Value(usageOwnerKey{}).(usageOwner)
	}
	if owner.journal == nil {
		return fmt.Errorf("missing thread ownership for model usage")
	}
	capture := &invocationUsage{owner: owner}
	err := p.inner.Invoke(context.WithValue(ctx, invocationUsageKey{}, capture), state, spec, ch, opts...)
	publishUsage(owner.sess, owner.journal)
	return errors.Join(err, capture.err)
}

func attemptObserver(name string) provider.AttemptObserver {
	return func(ctx context.Context, a provider.Attempt) {
		capture, ok := ctx.Value(invocationUsageKey{}).(*invocationUsage)
		if !ok {
			return
		}
		err := capture.owner.journal.Record(threadusage.Record{
			ID: a.ID, At: time.Now().UTC(), Source: capture.owner.source,
			Provider: name, Service: a.Service, Model: a.Model, Outcome: a.Outcome, Usage: a.Usage,
		})
		if err != nil {
			capture.err = errors.Join(capture.err, err)
		}
	}
}

const tokenUsageStatusKey = "workshop.token_usage"

// Serialize the snapshot and metadata update so concurrent completions can't
// replace a newer status with an older one. One property keeps both halves of
// the TUI display in sync and in the highest-priority status zone.
var usageStatusMu sync.Mutex

func publishUsage(sess *session.Session, journal *threadusage.Ledger) {
	usageStatusMu.Lock()
	defer usageStatusMu.Unlock()
	value := tokenUsageStatus(journal.Summary())
	if old, _ := sess.GetMetadata(tokenUsageStatusKey); old != value {
		sess.SetMetadata(tokenUsageStatusKey, value)
	}
}

func tokenUsageStatus(s threadusage.Summary) string {
	if s.Attempts == 0 && !hasCoverageGap(s) {
		return ""
	}
	latest := ""
	if s.HasConversation {
		u := s.LatestConversation
		latest = "↑ " + requestCount(u.InputTokens).compact() + " · ↓ " + requestCount(u.OutputTokens).compact() + " │ "
	}
	return latest + "Σ " + inputOutput(s).compact() + " · Σ↻ " + threadCount(s, s.CacheRead).compact()
}

// A known zero needs a report, except for a ledger with no attempts and no
// history gaps. Known subtotals are partial when any expected report is missing.
type displayedCount struct {
	tokens           uint64
	unknown, partial bool
}

func observedCount(c threadusage.Count, expected int, gap bool) displayedCount {
	partial := gap || c.Reports < expected
	return displayedCount{tokens: c.Tokens, unknown: partial && c.Reports == 0, partial: partial}
}

func hasCoverageGap(s threadusage.Summary) bool {
	return s.LegacyHistory || s.WriteFailed
}

func threadCount(s threadusage.Summary, c threadusage.Count) displayedCount {
	return observedCount(c, s.Attempts+s.LegacyReports, hasCoverageGap(s))
}

func inputOutput(s threadusage.Summary) displayedCount {
	return observedCount(threadusage.Count{
		Tokens:  s.Input.Tokens + s.Output.Tokens,
		Reports: s.Input.Reports + s.Output.Reports,
	}, 2*(s.Attempts+s.LegacyReports), hasCoverageGap(s))
}

func requestCount(v *int) displayedCount {
	if v == nil || *v < 0 {
		return displayedCount{unknown: true}
	}
	return displayedCount{tokens: uint64(*v)}
}

func (c displayedCount) exact() string {
	if c.unknown {
		return "unknown"
	}
	n := strconv.FormatUint(c.tokens, 10)
	if c.partial {
		return n + " (partial)"
	}
	return n
}

func (c displayedCount) compact() string {
	if c.unknown {
		return "?"
	}
	n := compactTokens(c.tokens)
	if c.partial {
		return n + "*"
	}
	return n
}

func compactTokens(n uint64) string {
	if n < 1000 {
		return strconv.FormatUint(n, 10)
	}
	v := float64(n)
	for _, unit := range []string{"K", "M", "B", "T", "Q", "E"} {
		v /= 1000
		if v < 999.95 {
			return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + unit
		}
	}
	return strconv.FormatUint(n, 10)
}
