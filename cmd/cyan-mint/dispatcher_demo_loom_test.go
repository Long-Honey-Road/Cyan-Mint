//go:build loom_dispatcher

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Long-Honey-Road/Cyan-Mint/internal/tools"
	"github.com/Long-Honey-Road/Go-loom/agent"
	"github.com/Long-Honey-Road/Go-loom/model"
)

type recordingJournal struct{ records []tools.Record }

func (j *recordingJournal) Append(r tools.Record) error {
	j.records = append(j.records, r)
	return nil
}

func TestDemoChatExecutionsUseDispatcher(t *testing.T) {
	policy, err := tools.ParsePolicy(strings.NewReader(`format_version = 1
[[exceptions]]
source = "local:test"
name = "set_mode"
decision = "allow"
[[exceptions]]
source = "local:ask"
name = "set_mode"
decision = "ask"
`))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	var regs []tools.Registration
	for _, source := range []string{"local:test", "local:ask"} {
		regs = append(regs, tools.Registration{
			ID:         tools.ToolID{SourceID: source, Name: "set_mode"},
			Parameters: json.RawMessage(`{"type":"object"}`),
			Call: func(context.Context, json.RawMessage) (json.RawMessage, error) {
				calls++
				return json.RawMessage(`{"mode":"on"}`), nil
			},
		})
	}
	j := &recordingJournal{}
	d, err := tools.NewDispatcher(policy, j, regs...)
	if err != nil {
		t.Fatal(err)
	}
	catalog := d.Catalog()
	if len(catalog) != 2 {
		t.Fatalf("catalog: %+v", catalog)
	}
	for i, want := range []tools.Status{tools.ApprovalRequired, tools.Succeeded} {
		result, err := newDemoAgent(d).Run(context.Background(), agent.Turn{
			Messages: []model.Message{{Role: model.RoleUser, Content: "call " + catalog[i].Name + ` {"mode":"on"}`}},
		})
		var out tools.Outcome
		if err != nil || json.Unmarshal([]byte(result.Text), &out) != nil || out.Status != want {
			t.Fatalf("got %q, err = %v; want %s", result.Text, err, want)
		}
	}
	if calls != 1 || len(j.records) != 3 || j.records[0].Caller.Source != "loom_chat" {
		t.Fatalf("calls = %d, journal = %+v", calls, j.records)
	}
}
