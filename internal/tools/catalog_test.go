package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCatalogMatchesPolicyAndKeepsStableAliases(t *testing.T) {
	p, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	call := func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"ok":true}`), nil
	}
	var records []Record
	j := auditFunc(func(record Record) error {
		records = append(records, record)
		return nil
	})
	d, err := NewDispatcher(p, j, exampleTool(stage, call), exampleTool(prod, call), exampleTool(retired, call))
	if err != nil {
		t.Fatal(err)
	}
	catalog := d.Catalog()
	if len(catalog) != 2 || catalog[0].Tool != prod || catalog[1].Tool != stage || catalog[0].Name == catalog[1].Name {
		t.Fatalf("catalog: %+v", catalog)
	}
	p, err = ParsePolicy(strings.NewReader(strings.Replace(samplePolicy, "changes = \"ask\"", "changes = \"deny\"", 1)))
	if err != nil {
		t.Fatal(err)
	}
	updated, err := NewDispatcher(p, j, exampleTool(prod, call), exampleTool(stage, call))
	if err != nil {
		t.Fatal(err)
	}
	if now := updated.Catalog(); len(now) != 1 || now[0].Name != catalog[1].Name {
		t.Fatalf("catalog after policy update: %+v", now)
	}
	ctx := WithCaller(context.Background(), Caller{Source: "test"})
	out, err := updated.InvokeNamed(ctx, catalog[0].Name, []byte(`{"enabled":true}`))
	if err != nil || out.Status != Denied || out.Code != "forbidden" || len(records) != 1 {
		t.Fatalf("stale alias resolved without enforcing current policy: out = %+v, err = %v, records = %+v", out, err, records)
	}
}

func TestDispatcherValidatesTheArgumentsItSends(t *testing.T) {
	p, err := ParsePolicy(strings.NewReader(samplePolicy))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	d, err := NewDispatcher(p, auditFunc(func(Record) error { return nil }), Registration{
		ID:         stage,
		Parameters: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","maximum":9007199254740992}},"required":["n"]}`),
		Call: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{}`), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithCaller(context.Background(), Caller{Source: "test"})
	for _, args := range []string{
		`{"n":1,"n":1}`,
		`{"n":1,"nested":{"a":1,"a":2}}`,
		`{"n":9007199254740993}`,
	} {
		out, err := d.Invoke(ctx, Invocation{Tool: stage, Args: json.RawMessage(args)})
		if err != nil || out.Code != "invalid_args" {
			t.Errorf("args %s: out = %+v, err = %v", args, out, err)
		}
	}
	out, err := d.Invoke(ctx, Invocation{Tool: stage, Args: json.RawMessage(`{"n":9007199254740992}`)})
	if err != nil || out.Status != Succeeded || calls != 1 {
		t.Fatalf("valid exact integer: out = %+v, err = %v, calls = %d", out, err, calls)
	}
}

func TestToolSchemaDoesNotLoadExternalReferences(t *testing.T) {
	_, err := compileSchema(json.RawMessage(`{"type":"object","properties":{"a":{"$ref":"urn:cyan-mint:outside"}}}`))
	if err == nil || !strings.Contains(err.Error(), "external tool schema references are disabled") {
		t.Fatalf("external references must fail closed, got %v", err)
	}
	schema, err := compileSchema(json.RawMessage(`{"type":"object","$defs":{"number":{"type":"number"}},"properties":{"a":{"$ref":"#/$defs/number"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkArguments(schema, json.RawMessage(`{"a":0.001}`)); err != nil {
		t.Fatal(err)
	}
}
