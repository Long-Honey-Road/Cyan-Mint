package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const samplePolicy = `format_version = 1
[groups.changes]
title = "Service changes"
tools = [
  { source = "local:stage", name = "set_mode" },
  { source = "local:prod", name = "set_mode" },
]
[defaults]
changes = "ask"
[[exceptions]]
source = "local:stage"
name = "set_mode"
decision = "allow"
[[denies]]
source = "local:retired"
`

var (
	stage   = ToolID{SourceID: "local:stage", Name: "set_mode"}
	prod    = ToolID{SourceID: "local:prod", Name: "set_mode"}
	retired = ToolID{SourceID: "local:retired", Name: "set_mode"}
	newTool = ToolID{SourceID: "local:prod", Name: "unclassified"}
)

func exampleTool(id ToolID, call func(context.Context, json.RawMessage) (json.RawMessage, error)) Registration {
	return Registration{
		ID: id, Description: "Set test mode",
		Parameters: json.RawMessage(`{"type":"object","properties":{"enabled":{"type":"boolean"}},"required":["enabled"],"additionalProperties":false}`),
		Call:       call,
	}
}

type auditFunc func(Record) error

func (f auditFunc) Append(record Record) error { return f(record) }

func TestDispatchAppliesPolicyBeforeInvoking(t *testing.T) {
	p, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, args string
		id         ToolID
		status     Status
		rule       string
		wantCall   bool
	}{
		{"allowed exception", `{"enabled":true}`, stage, Succeeded, "exception", true},
		{"approval required", `{"enabled":true}`, prod, ApprovalRequired, "group:changes", false},
		{"denied source", `{"enabled":true}`, retired, Denied, "deny:source", false},
		{"unclassified", `{"enabled":true}`, newTool, Denied, "default_deny", false},
		{"unregistered", `{"enabled":true}`, ToolID{"local:prod", "missing"}, Denied, "unknown_tool", false},
		{"invalid arguments", `{"enabled":2}`, stage, Denied, "invalid_args", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var records []Record
			calls := 0
			call := func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
				calls++
				if len(records) != 1 || records[0].Status != Started || string(args) != `{"enabled":true}` {
					t.Fatalf("audit before call = %+v, args = %s", records, args)
				}
				return args, nil
			}
			d, err := NewDispatcher(p, auditFunc(func(record Record) error {
				records = append(records, record)
				return nil
			}), exampleTool(stage, call), exampleTool(prod, call), exampleTool(retired, call), exampleTool(newTool, call))
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithCaller(context.Background(), Caller{Source: "cli"})
			out, err := d.Invoke(ctx, Invocation{Tool: tt.id, Args: json.RawMessage(tt.args)})
			if err != nil || out.Status != tt.status || out.Rule != tt.rule || (calls == 1) != tt.wantCall {
				t.Fatalf("out = %+v, calls = %d, err = %v", out, calls, err)
			}
			if len(records) == 0 || records[len(records)-1].CallID != out.CallID || records[len(records)-1].Status != out.Status {
				t.Fatalf("out = %+v, audit = %+v", out, records)
			}
			if !tt.wantCall && len(records) != 1 {
				t.Fatalf("unexpected attempt recorded: %+v", records)
			}
		})
	}
}

func TestDispatchStopsWhenAttemptCannotBeRecorded(t *testing.T) {
	p, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDispatcher(p, auditFunc(func(Record) error { return errors.New("disk full") }),
		exampleTool(stage, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Fatal("handler ran with an unavailable journal")
			return nil, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.Invoke(WithCaller(context.Background(), Caller{Source: "cli"}), Invocation{Tool: stage, Args: json.RawMessage(`{"enabled":true}`)})
	if err == nil || out.Code != "audit_unavailable" {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
}

func TestPolicyRejectsAmbiguousGroupsAndExceptions(t *testing.T) {
	for _, suffix := range []string{
		`
[groups.other]
tools = [{ source = "local:stage", name = "set_mode" }]
`,
		`
[[exceptions]]
source = "local:stage"
name = "set_mode"
decision = "ask"
`,
		`
[[denies]]
group = "missing"
`,
	} {
		if _, err := ParsePolicy(strings.NewReader(samplePolicy + suffix)); err == nil {
			t.Errorf("accepted conflicting policy suffix %q", suffix)
		}
	}
}

func TestPolicyExplicitDenyOverridesException(t *testing.T) {
	p, err := ParsePolicy(strings.NewReader(samplePolicy + `
[[denies]]
group = "changes"
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDispatcher(p, auditFunc(func(Record) error { return nil }),
		exampleTool(stage, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			t.Fatal("handler ran despite group deny")
			return nil, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	decision := d.Explain(stage)
	if decision.Decision != Deny || decision.Rule != "deny:group:changes" {
		t.Fatalf("decision = %+v; want explicit group deny", decision)
	}
}

func TestJournalRecoversInterruptedAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	j, err := OpenJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Record{CallID: "incomplete", Tool: stage, Status: Started}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Record{CallID: "complete", Tool: stage, Status: Started}); err != nil {
		t.Fatal(err)
	}
	if err := j.Append(Record{CallID: "complete", Tool: stage, Status: Succeeded}); err != nil {
		t.Fatal(err)
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		j, err := OpenJournal(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := j.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 4 {
		t.Fatalf("journal = %s; want one recovery record", raw)
	}
	var last Record
	if err := json.Unmarshal([]byte(lines[3]), &last); err != nil {
		t.Fatal(err)
	}
	if last.CallID != "incomplete" || last.Status != Unknown {
		t.Fatalf("last record = %+v", last)
	}
}
