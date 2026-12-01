package threadusage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/andrewhowdencom/ore/artifact"
	"github.com/andrewhowdencom/ore/ledger"
)

type history struct {
	Partial bool                    `json:"partial"`
	Reports map[string]legacyReport `json:"reports,omitempty"` // keyed by originating turn ID
}

type legacyReport struct {
	Usage     artifact.Usage `json:"usage"`
	RawPrompt *int           `json:"reported_prompt_tokens,omitempty"`
	RawTotal  *int           `json:"reported_total_tokens,omitempty"`
}

// legacyTurn reads the raw envelopes: Ore's current decoder ignores the old
// prompt_tokens/completion_tokens fields. We never infer provider or model
// from the current configuration or normalize an ambiguous legacy input.
type legacyTurn struct {
	ID        string      `json:"id"`
	Role      ledger.Role `json:"role"`
	Artifacts []struct {
		Kind string          `json:"kind"`
		Data json.RawMessage `json:"data"`
	} `json:"artifacts"`
}

func (h *history) add(turn legacyTurn) error {
	if turn.ID == "" || turn.Role != ledger.RoleAssistant {
		return nil
	}
	// A saved assistant turn is one inference. Use only its final usage
	// snapshot even if a historical writer included multiple updates.
	for i := len(turn.Artifacts) - 1; i >= 0; i-- {
		a := turn.Artifacts[i]
		if a.Kind != "usage" {
			continue
		}
		var raw struct {
			artifact.Usage
			Prompt     *int `json:"prompt_tokens"`
			Completion *int `json:"completion_tokens"`
			Total      *int `json:"total_tokens"`
			CacheRead  *int `json:"cache_read_tokens"`
			CacheWrite *int `json:"cache_write_tokens"`
			Thinking   *int `json:"thinking_tokens"`
		}
		if err := json.Unmarshal(a.Data, &raw); err != nil {
			return err
		}
		u := raw.Usage
		if u.OutputTokens == nil {
			u.OutputTokens = positive(raw.Completion)
		}
		if u.CacheReadInputTokens == nil {
			u.CacheReadInputTokens = positive(raw.CacheRead)
		}
		if u.CacheWriteInputTokens == nil {
			u.CacheWriteInputTokens = positive(raw.CacheWrite)
		}
		if u.ReasoningOutputTokens == nil {
			u.ReasoningOutputTokens = raw.Thinking
		}
		h.Reports[turn.ID] = legacyReport{Usage: u, RawPrompt: positive(raw.Prompt), RawTotal: positive(raw.Total)}
		break
	}
	return nil
}

func positive(n *int) *int {
	if n != nil && *n > 0 {
		return n
	}
	return nil
}

func loadHistory(root, threadID string) (history, error) {
	h := history{Reports: make(map[string]legacyReport)}
	f, err := os.Open(filepath.Join(root, threadID+".jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return loadSnapshot(root, threadID, h)
	}
	if err != nil {
		return h, err
	}
	defer func() { _ = f.Close() }()
	h.Partial = true
	// Scan all append entries, not the current tip or active path. Continue
	// across parent/control updates, including a compaction boundary.
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scan.Scan() {
		if len(bytes.TrimSpace(scan.Bytes())) == 0 {
			continue
		}
		var entry ledger.JournalEntry
		if err := json.Unmarshal(scan.Bytes(), &entry); err != nil {
			break
		} // same torn-tail policy as Ore
		if entry.TxType != ledger.TxAddTurn {
			continue
		}
		var payload struct {
			Turn legacyTurn `json:"turn"`
		}
		if err := json.Unmarshal(entry.Payload, &payload); err != nil {
			return h, fmt.Errorf("decode legacy turn: %w", err)
		}
		if err := h.add(payload.Turn); err != nil {
			return h, fmt.Errorf("decode usage for turn %s: %w", payload.Turn.ID, err)
		}
	}
	return h, scan.Err()
}

func loadSnapshot(root, threadID string, h history) (history, error) {
	var snapshot struct {
		ID    string       `json:"id"`
		Turns []legacyTurn `json:"turns"`
	}
	if err := readJSON(filepath.Join(root, threadID+".json"), &snapshot); errors.Is(err, os.ErrNotExist) {
		return h, nil
	} else if err != nil {
		return h, err
	}
	if snapshot.ID != threadID {
		return h, fmt.Errorf("legacy snapshot ID %q does not match %q", snapshot.ID, threadID)
	}
	h.Partial = true
	for _, turn := range snapshot.Turns {
		if err := h.add(turn); err != nil {
			return h, fmt.Errorf("decode usage for turn %s: %w", turn.ID, err)
		}
	}
	return h, nil
}
