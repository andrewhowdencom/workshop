package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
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

func publishUsage(sess *session.Session, journal *threadusage.Ledger) {
	summary := journal.Summary()
	latest := summary.LatestConversation
	for key, count := range map[string]*int{
		"sent": latest.InputTokens, "received": latest.OutputTokens,
		"cache_read": latest.CacheReadInputTokens, "cache_write": latest.CacheWriteInputTokens,
		"thinking": latest.ReasoningOutputTokens,
	} {
		value := ""
		if count != nil {
			value = strconv.Itoa(*count)
		}
		setUsageMetadata(sess, key, value)
	}
	// Keep the existing status keys with a qualified subtotal. Detailed
	// breakdowns are left to #151. Raw legacy totals are never mixed in.
	known := summary.Input.Reports + summary.Output.Reports
	var total string
	if known > 0 {
		total = strconv.FormatUint(summary.Input.Tokens+summary.Output.Tokens, 10)
	}
	if summary.LegacyHistory || summary.WriteFailed || known != 2*(summary.Attempts+summary.LegacyReports) {
		if total == "" {
			total = "unknown"
		}
		total += " (partial)"
	}
	setUsageMetadata(sess, "total", total)
	if summary.LegacyReportedTotal.Reports > 0 {
		setUsageMetadata(sess, "legacy reported", strconv.FormatUint(summary.LegacyReportedTotal.Tokens, 10))
	}
}

func setUsageMetadata(sess *session.Session, key, value string) {
	if old, _ := sess.GetMetadata(key); old != value {
		sess.SetMetadata(key, value)
	}
}
