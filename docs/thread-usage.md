# Thread token accounting

Workshop records each completed Ore provider attempt on its owning thread,
including conversation, `/compact`, and subagent requests. Retries are separate
attempts. An attempt can fail or be canceled and still report tokens; an attempt
with no counters is recorded without inventing a zero. This is not a bill or a
measure of what remains in the provider cache. Commands run by tools that call
providers on their own are outside the accounting boundary.

## Reading usage in the TUI

```text
↑ 2.4K · ↓ 180 │ Σ 30.4K · Σ↻ 16K
```

`↑` and `↓` are the latest completed conversation request's input and output.
`Σ` is the thread's input plus output; `Σ↻` is the thread's input served from
cache. Cache writes never count as reads, and cache reads aren't added to `Σ`
again. `*` marks a known subtotal with incomplete coverage; `?` means the
count is unknown, not zero.

Run `/analytics` to see exact totals, a breakdown by call type and configured
provider/model, and the latest conversation request's reported cache reads
and writes. It explains any reporting gaps above the artifact breakdown and
makes no model calls. The usage views are restored on resume before the next
request.

## Storage and coverage

Back up `usage-v1/<thread-id>/` under `store.dir` alongside the transcript. The
directory contains `history.json` (a one-time baseline) and one immutable
`attempt-<id>.json` per observed attempt. Workshop writes the attempt before the
provider call returns, rather than waiting for the transcript to save a turn.
Replaying the baseline and attempt IDs restores the same totals before the next
request; neither compaction nor a missing transcript changes those totals.

New records include the Workshop provider name, Ore adapter, resolved request
model if known, source, outcome, and reported counters. Normalized input includes
cache reads and cache writes where reported as input subsets; output includes
reasoning. The breakdowns must not be added again. An omitted counter is unknown;
a reported zero is stored explicitly. A complete set of attempt records can still
have incomplete counters. Data may be missing if Workshop exits before Ore
observes completion (for example, `SIGKILL`) or cannot write the ledger. Workshop
surfaces write failures; if the host cannot save a record at all it cannot record
the gap on that disk either.

## Historical recovery

The first ledger open freezes existing recoverable usage before starting any
observed request. Later transcript writes are never imported again: they can
contain copies of the new observations. Legacy history is marked partial even if
all recorded counters were recovered because saved turns do not prove that all
calls were captured.

| Source | Providers, requests, and period | Recovery and limits |
| --- | --- | --- |
| `<thread-id>.jsonl` transcript | Any configured provider (including OpenAI-compatible servers, Anthropic, and Codex) that saved usage on an assistant turn before the first ledger open | Recover the final usage artifact per saved turn ID across the entire journal, including turns before compaction and off the active path. Saved summary text and tool results are not usage reports. |
| Earlier `<thread-id>.json` snapshots | Any provider with usage artifacts in retained assistant turns from the pre-journal store format | The usage loader can read snapshots with a matching thread ID and stable turn IDs when no journal exists. It does not merge a snapshot and a journal: overlap across those formats has not been verified. This is not a transcript migration and does not change which snapshots Workshop can resume. |
| OpenTelemetry traces | Optional, exporter-retention dependent. Older Ore OpenAI Chat Completions, Anthropic Messages, and Codex Responses adapters emitted provider spans; exact fields depend on the adapter/version. | A saved trace may corroborate a request where its provider span has `thread_id` or can be joined to a Workshop session span with `session.thread_id`. This is not guaranteed for old compaction/subagent paths, failures, or unsampled spans. Old `gen_ai.usage.*` values may use pre-normalization conventions. Spans do not share an attempt ID with saved turns. No automatic import. |
| Provider request logs / exports | Whatever requests the provider retained and exposes, dependent on provider, account, and retention. | Workshop has no historical request-ID-to-thread index. Account-level aggregates, model names, and approximate timestamps do not establish attribution or non-overlap. No automatic import. |

Older OpenAI-style prompt counts could include cache reads already; older
Anthropic prompt counts could exclude the cache buckets. Because the turn does
not reliably identify the provider or model, legacy `prompt_tokens` and
`total_tokens` are kept separately as **reported**, not normalized counts.
Recoverable output/cache/reasoning counters contribute to their respective known
subtotals. Older default-valued or omitted fields that cannot distinguish a
reported zero remain unknown. The TUI marks the affected totals as incomplete;
`/analytics` shows raw legacy subtotals separately rather than mixing them into
normalized counts.

Follow-up reconciliation work tracked under [#154](https://github.com/andrewhowdencom/workshop/issues/154):

- Define a trace import format with a verified owning-thread join, provider/span
  identity, and a way to prove a record does not overlap a saved turn or attempt.
- Reconcile provider exports only if historical request IDs can be linked to an
  owning thread and matched against other sources. Support snapshot/journal merges
  only with verifiable overlap and preserved turn identities.

Unrecorded requests, discarded history with no retained source, and unreported
counters cannot be reconstructed.
