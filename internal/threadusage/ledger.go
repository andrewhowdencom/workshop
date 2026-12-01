// Package threadusage stores token accounting independently of conversation state.
package threadusage

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/andrewhowdencom/ore/artifact"
	"github.com/andrewhowdencom/ore/provider"
)

type Source string

const (
	Conversation Source = "conversation"
	Compaction   Source = "compaction"
	Subagent     Source = "subagent"
)

// Record describes a completed Ore attempt. The surrounding ledger owns the
// thread ID. Provider is the Workshop config name; Service is Ore's adapter.
type Record struct {
	ID       string                  `json:"id"`
	At       time.Time               `json:"at"`
	Source   Source                  `json:"source"`
	Provider string                  `json:"provider"`
	Service  string                  `json:"service"`
	Model    string                  `json:"model,omitempty"`
	Outcome  provider.AttemptOutcome `json:"outcome"`
	Usage    artifact.Usage          `json:"usage"`
}

// Count sums reported values only. Reports distinguishes known zero from
// unknown; compare it with Attempts+LegacyReports to detect incomplete fields.
type Count struct {
	Tokens  uint64
	Reports int
}

func (c *Count) add(n *int) {
	if n != nil && *n >= 0 {
		c.Tokens += uint64(*n)
		c.Reports++
	}
}

type Summary struct {
	Attempts, MissingUsage, LegacyReports           int
	LegacyHistory                                   bool // Not all pre-observer calls are known.
	WriteFailed                                     bool // At least one observation could not be persisted in this process.
	Input, Output, CacheRead, CacheWrite, Reasoning Count
	LegacyReportedPrompt, LegacyReportedTotal       Count // Raw, not normalized; never add to Input or Output.
	HasConversation                                 bool
	LatestConversation                              artifact.Usage
}

func (s *Summary) addAttempt(u artifact.Usage) {
	s.Attempts++
	if u == (artifact.Usage{}) {
		s.MissingUsage++
	}
	s.add(u)
}

func (s *Summary) add(u artifact.Usage) {
	s.Input.add(u.InputTokens)
	s.Output.add(u.OutputTokens)
	s.CacheRead.add(u.CacheReadInputTokens)
	s.CacheWrite.add(u.CacheWriteInputTokens)
	s.Reasoning.add(u.ReasoningOutputTokens)
}

// CallGroup identifies observed usage without attributing legacy reports to
// the current provider or model.
type CallGroup struct {
	Source          Source
	Provider, Model string
}

// Report is a consistent snapshot of totals and their breakdown.
type Report struct {
	Total, Legacy Summary
	Calls         map[CallGroup]Summary
}

// Store is the single-process owner of live ledgers, alongside Ore's single-
// process transcript repository. Opening a new Store replays durable records.
type Store struct {
	root    string
	mu      sync.Mutex
	ledgers map[string]*Ledger
}

func NewStore(root string) *Store {
	return &Store{root: root, ledgers: make(map[string]*Ledger)}
}

var safeID = regexp.MustCompile(`^[a-zA-Z0-9_.-]+$`)

func (s *Store) path(threadID string) (string, error) {
	if !safeID.MatchString(threadID) || threadID == "." || threadID == ".." {
		return "", fmt.Errorf("invalid usage thread ID %q", threadID)
	}
	return filepath.Join(s.root, "usage-v1", threadID), nil
}

// HasAttempts checks for usage-only threads without creating or migrating one.
func (s *Store) HasAttempts(threadID string) (bool, error) {
	dir, err := s.path(threadID)
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "attempt-") && strings.HasSuffix(e.Name(), ".json") {
			return true, nil
		}
	}
	return false, nil
}

// Lookup returns an already-open ledger without reading or writing disk.
func (s *Store) Lookup(threadID string) *Ledger {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ledgers[threadID]
}

// Open replays the usage ledger, or snapshots attributable pre-observer usage
// before the first observed attempt. Never rescan turns once that baseline is
// committed: turns written after this point can duplicate attempt records.
func (s *Store) Open(threadID string) (*Ledger, error) {
	dir, err := s.path(threadID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l := s.ledgers[threadID]; l != nil {
		return l, nil
	}
	l, err := s.open(dir, threadID)
	if err != nil {
		return nil, fmt.Errorf("open usage ledger for %s: %w", threadID, err)
	}
	s.ledgers[threadID] = l
	return l, nil
}

func (s *Store) open(dir, threadID string) (*Ledger, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	l := &Ledger{dir: dir, records: make(map[string]Record)}
	baselinePath := filepath.Join(dir, "history.json")
	var baseline *history
	if err := readJSON(baselinePath, &baseline); errors.Is(err, os.ErrNotExist) {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), "attempt-") {
				return nil, fmt.Errorf("missing history baseline")
			}
		}
		h, err := loadHistory(s.root, threadID)
		if err != nil {
			return nil, err
		}
		if err := writeJSON(baselinePath, h); errors.Is(err, os.ErrExist) {
			return s.open(dir, threadID) // Another open published the baseline first.
		} else if err != nil {
			return nil, err
		}
		baseline = &h
	} else if err != nil {
		return nil, err
	}
	if baseline == nil {
		return nil, fmt.Errorf("null history baseline")
	}
	l.summary.LegacyHistory = baseline.Partial
	for _, report := range baseline.Reports {
		l.summary.LegacyReports++
		l.summary.add(report.Usage)
		l.summary.LegacyReportedPrompt.add(report.RawPrompt)
		l.summary.LegacyReportedTotal.add(report.RawTotal)
	}
	l.legacy = l.summary
	for _, e := range entries {
		id, ok := strings.CutPrefix(e.Name(), "attempt-")
		if !ok {
			continue
		}
		id, ok = strings.CutSuffix(id, ".json")
		if !ok {
			continue
		}
		var record Record
		if err := readJSON(filepath.Join(dir, e.Name()), &record); err != nil {
			return nil, err
		}
		if record.ID != id {
			return nil, fmt.Errorf("attempt ID does not match %s", e.Name())
		}
		if err := validateRecord(record); err != nil {
			return nil, err
		}
		l.add(record)
	}
	return l, nil
}

type Ledger struct {
	dir      string
	mu       sync.Mutex
	records  map[string]Record
	summary  Summary
	legacy   Summary
	latestAt time.Time
	latestID string
}

// Record commits once by attempt ID, including empty usage and canceled calls.
// This intentionally does not take the provider's potentially canceled context.
func (l *Ledger) Record(record Record) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer func() {
		if err != nil {
			l.summary.WriteFailed = true
		}
	}()
	if err := validateRecord(record); err != nil {
		return err
	}
	if _, ok := l.records[record.ID]; ok {
		return nil
	}
	path := filepath.Join(l.dir, "attempt-"+record.ID+".json")
	if err := writeJSON(path, record); errors.Is(err, os.ErrExist) {
		// Another open ledger already persisted this ID. Use the original
		// (including its observation time) rather than the replayed payload.
		var existing Record
		if err := readJSON(path, &existing); err != nil {
			return err
		}
		if existing.ID != record.ID {
			return fmt.Errorf("attempt ID does not match %s", path)
		}
		if err := validateRecord(existing); err != nil {
			return err
		}
		record = existing
	} else if err != nil {
		return fmt.Errorf("persist attempt %s: %w", record.ID, err)
	}
	l.add(record)
	return nil
}

func validateRecord(r Record) error {
	if !safeID.MatchString(r.ID) || r.At.IsZero() {
		return fmt.Errorf("invalid attempt identity %q or timestamp", r.ID)
	}
	switch r.Source {
	case Conversation, Compaction, Subagent:
	default:
		return fmt.Errorf("invalid attempt source %q", r.Source)
	}
	switch r.Outcome {
	case provider.AttemptSucceeded, provider.AttemptFailed, provider.AttemptCanceled:
	default:
		return fmt.Errorf("invalid attempt outcome %q", r.Outcome)
	}
	return nil
}

func (l *Ledger) add(r Record) {
	l.records[r.ID] = r
	l.summary.addAttempt(r.Usage)
	if r.Source == Conversation && (r.At.After(l.latestAt) || (r.At.Equal(l.latestAt) && r.ID > l.latestID)) {
		l.latestAt, l.latestID = r.At, r.ID
		l.summary.HasConversation = true
		l.summary.LatestConversation = r.Usage
	}
}

// Summary is safe to call concurrently. Treat its usage counters as immutable.
func (l *Ledger) Summary() Summary {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.summary
}

// Report groups the deduplicated attempts under the same lock as the totals.
// This work is only needed on demand, not on every status update.
func (l *Ledger) Report() Report {
	l.mu.Lock()
	defer l.mu.Unlock()
	report := Report{Total: l.summary, Legacy: l.legacy, Calls: make(map[CallGroup]Summary)}
	for _, r := range l.records {
		key := CallGroup{Source: r.Source, Provider: r.Provider, Model: r.Model}
		group := report.Calls[key]
		group.addAttempt(r.Usage)
		report.Calls[key] = group
	}
	return report
}

// Records returns the observed attempts in completion order. Treat their
// usage counters as immutable. Legacy reports aggregate separately in Summary.
func (l *Ledger) Records() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	records := make([]Record, 0, len(l.records))
	for _, r := range l.records {
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b Record) int {
		if n := a.At.Compare(b.At); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	return records
}

func readJSON(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

// Write and sync before publishing the name; an interrupted write cannot leave
// a torn record or overwrite an earlier observation. Ignore unpublished temps
// during replay. The transcript repository still assumes one process per thread.
func writeJSON(path string, value any) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".pending-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	return nil
}
