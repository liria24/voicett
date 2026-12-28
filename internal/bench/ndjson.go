package bench

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	NDJSONMetaPrefix     = "BENCH_META_JSON:"
	NDJSONHostPrefix     = "BENCH_HOST_JSON:"
	NDJSONScenarioPrefix = "BENCH_SCENARIO_JSON:"
	NDJSONRunCostPrefix  = "BENCH_RUN_COST_JSON:"
	NDJSONDoneMarker     = "BENCH_DONE"
)

// ReportMeta carries non-host SuiteReport metadata in NDJSON log streams.
type ReportMeta struct {
	SchemaVersion int    `json:"schema_version"`
	GeneratedAt   string `json:"generated_at_utc"`
	Label         string `json:"label,omitempty"`
	GitCommit     string `json:"git_commit,omitempty"`
	Environment   string `json:"environment,omitempty"`
}

// ParseSuiteReportOrNDJSON decodes either a complete SuiteReport JSON document or
// a raw log stream containing BENCH_*_JSON NDJSON lines (including Railway JSON log envelopes).
func ParseSuiteReportOrNDJSON(raw []byte) (SuiteReport, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return SuiteReport{}, errors.New("empty benchmark report input")
	}
	if trimmed[0] == '{' {
		var rep SuiteReport
		if err := json.Unmarshal(trimmed, &rep); err == nil && (rep.SchemaVersion > 0 || len(rep.Scenarios) > 0) {
			return rep, nil
		}
	}
	return AssembleFromNDJSON(bytes.NewReader(raw))
}

// AssembleFromNDJSON reconstructs a SuiteReport from raw container logs (plain text or
// `railway logs --json` envelopes) emitted by `voicett-bench --ndjson`.
func AssembleFromNDJSON(r io.Reader) (SuiteReport, error) {
	rep := SuiteReport{
		SchemaVersion: 1,
		GeneratedAt:   time.Now().UTC().Format(time.RFC3339),
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	var foundAny bool
	for scanner.Scan() {
		line := extractLogMessage(scanner.Text())
		if line == "" {
			continue
		}
		switch {
		case strings.Contains(line, NDJSONMetaPrefix):
			_, payload, _ := strings.Cut(line, NDJSONMetaPrefix)
			var meta ReportMeta
			if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &meta); err != nil {
				return SuiteReport{}, fmt.Errorf("parse %s: %w", NDJSONMetaPrefix, err)
			}
			if meta.SchemaVersion > 0 {
				rep.SchemaVersion = meta.SchemaVersion
			}
			if meta.GeneratedAt != "" {
				rep.GeneratedAt = meta.GeneratedAt
			}
			rep.Label = meta.Label
			rep.GitCommit = meta.GitCommit
			rep.Environment = meta.Environment
			foundAny = true
		case strings.Contains(line, NDJSONHostPrefix):
			_, payload, _ := strings.Cut(line, NDJSONHostPrefix)
			var host HostInfo
			if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &host); err != nil {
				return SuiteReport{}, fmt.Errorf("parse %s: %w", NDJSONHostPrefix, err)
			}
			rep.Host = host
			foundAny = true
		case strings.Contains(line, NDJSONScenarioPrefix):
			_, payload, _ := strings.Cut(line, NDJSONScenarioPrefix)
			var sc ScenarioResult
			if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &sc); err != nil {
				return SuiteReport{}, fmt.Errorf("parse %s: %w", NDJSONScenarioPrefix, err)
			}
			rep.Scenarios = append(rep.Scenarios, sc)
			foundAny = true
		case strings.Contains(line, NDJSONRunCostPrefix):
			_, payload, _ := strings.Cut(line, NDJSONRunCostPrefix)
			var cost RunCostSummary
			if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &cost); err != nil {
				return SuiteReport{}, fmt.Errorf("parse %s: %w", NDJSONRunCostPrefix, err)
			}
			rep.RunCost = &cost
			foundAny = true
		}
	}
	if err := scanner.Err(); err != nil {
		return SuiteReport{}, fmt.Errorf("scan ndjson logs: %w", err)
	}
	if !foundAny || len(rep.Scenarios) == 0 {
		return SuiteReport{}, errors.New("no BENCH_SCENARIO_JSON records found in input")
	}
	return rep, nil
}

// extractLogMessage unwraps Railway JSON log lines (`{"message":"..."}`) when present,
// falling back to the raw trimmed line.
func extractLogMessage(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ""
	}
	if trimmed[0] == '{' {
		var env struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(trimmed), &env); err == nil && env.Message != "" {
			return strings.TrimSpace(env.Message)
		}
	}
	return trimmed
}
