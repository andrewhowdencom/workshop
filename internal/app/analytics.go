package app

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/andrewhowdencom/ore/loop"
	"github.com/andrewhowdencom/ore/x/analytics"
	"github.com/andrewhowdencom/ore/x/slash"

	"github.com/andrewhowdencom/workshop/internal/threadusage"
)

// /analytics consumes the event and reads the already-open ledger. It neither
// changes the thread nor invokes the model. The registry supplies the session
// that owns the event, even before its first inference.
func analyticsHandler(store *threadusage.Store) slash.Handler {
	return func(_ context.Context, _ loop.Emitter, cmd slash.Command) (slash.Result, error) {
		sess := cmd.Session()
		if sess == nil {
			return slash.Result{}, fmt.Errorf("no active session")
		}
		usage := "### Thread token usage\n\nToken usage is unavailable."
		if journal := store.Lookup(sess.ID()); journal != nil {
			usage = renderTokenUsage(journal.Report())
		}
		return slash.Result{Notice: loop.Notice{
			Content:  usage + "\n\n### Artifact breakdown\n\n" + analytics.Render(analytics.AnalyzeTurns(sess.Turns())),
			Severity: loop.SeverityInfo,
		}}, nil
	}
}

func renderTokenUsage(report threadusage.Report) string {
	s := report.Total
	var b strings.Builder
	b.WriteString("### Thread token usage\n\n")
	if s.Attempts == 0 && !hasCoverageGap(s) {
		b.WriteString("No model attempts recorded yet.")
		return b.String()
	}

	b.WriteString("| Scope | Recorded attempts | Input | Output | Cache reads | Cache writes |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")
	fmt.Fprintf(&b, "| **Thread total** | %d", s.Attempts)
	writeTokenCells(&b, s)
	fmt.Fprintf(&b, "\n**Input + output (Σ):** %s. Cache reads and writes are input breakdowns, not additional tokens.\n\n", inputOutput(s).exact())

	if s.HasConversation {
		u := s.LatestConversation
		fmt.Fprintf(&b, "**Latest conversation request:** cache reads: %s; cache writes: %s.\n\n",
			requestCount(u.CacheReadInputTokens).exact(), requestCount(u.CacheWriteInputTokens).exact())
		if u.ReasoningOutputTokens != nil {
			fmt.Fprintf(&b, "Latest request reasoning (included in output): %s.\n\n", requestCount(u.ReasoningOutputTokens).exact())
		}
	} else {
		b.WriteString("No conversation request recorded yet.\n\n")
	}

	if len(report.Calls) > 0 || s.LegacyReports > 0 {
		b.WriteString("#### Usage by call type and provider/model\n\n")
		b.WriteString("| Call type | Provider | Model | Recorded attempts | Input | Output | Cache reads | Cache writes |\n")
		b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: |\n")
		groups := slices.SortedFunc(maps.Keys(report.Calls), func(a, b threadusage.CallGroup) int {
			return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Provider, b.Provider), cmp.Compare(a.Model, b.Model))
		})
		for _, key := range groups {
			group := report.Calls[key]
			source := string(key.Source) // Sources are validated, nonempty constants.
			fmt.Fprintf(&b, "| %s | %s | %s | %d", strings.ToUpper(source[:1])+source[1:], markdownCell(key.Provider), markdownCell(key.Model), group.Attempts)
			writeTokenCells(&b, group)
		}
		if s.LegacyReports > 0 {
			b.WriteString("| Recovered history | unknown | unknown | —")
			writeTokenCells(&b, report.Legacy)
		}
		b.WriteByte('\n')
	}

	b.WriteString("Only reported counters are summed. **Partial** means a known subtotal; **unknown** is not a reported zero. Providers may omit individual counters.\n")
	if s.MissingUsage > 0 {
		fmt.Fprintf(&b, "\n%d of %d recorded attempts reported no usage.\n", s.MissingUsage, s.Attempts)
	}
	if s.LegacyHistory {
		fmt.Fprintf(&b, "\nRecovered %d legacy usage reports from saved turns. Older calls and counters may be missing, and legacy prompt counts may not include cached input.\n", s.LegacyReports)
	}
	if s.LegacyReportedPrompt.Reports > 0 || s.LegacyReportedTotal.Reports > 0 {
		fmt.Fprintf(&b, "\nRecovered raw legacy subtotals (not added to normalized totals): prompt: %s; total: %s.\n",
			threadCount(report.Legacy, s.LegacyReportedPrompt).exact(), threadCount(report.Legacy, s.LegacyReportedTotal).exact())
	}
	if s.WriteFailed {
		b.WriteString("\nAt least one attempt could not be saved to the usage ledger.\n")
	}
	return strings.TrimSpace(b.String())
}

func writeTokenCells(b *strings.Builder, s threadusage.Summary) {
	for _, c := range []threadusage.Count{s.Input, s.Output, s.CacheRead, s.CacheWrite} {
		fmt.Fprintf(b, " | %s", threadCount(s, c).exact())
	}
	b.WriteString(" |\n")
}

var markdownEscapes = strings.NewReplacer(`\`, `\\`, `|`, `\|`, `*`, `\*`, `_`, `\_`, "`", "\\`", `[`, `\[`, `]`, `\]`, `<`, `\<`, `>`, `\>`)

func markdownCell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "unknown"
	}
	return markdownEscapes.Replace(s)
}
