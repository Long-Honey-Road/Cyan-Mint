package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const maxArguments = 64 << 10

type ToolID struct {
	SourceID string `json:"source" toml:"source"`
	Name     string `json:"name" toml:"name"`
}

func validKey(key string) bool {
	return key != "" && len(key) <= 128 && strings.IndexFunc(key, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

func validSource(source string) bool {
	kind, id, ok := strings.Cut(source, ":")
	return ok && (kind == "local" || kind == "mcp") && validKey(id)
}

func (id ToolID) valid() bool {
	return validSource(id.SourceID) && validKey(id.Name)
}

type Registration struct {
	ID          ToolID
	Description string
	Parameters  json.RawMessage
	Call        func(context.Context, json.RawMessage) (json.RawMessage, error)
}

type registration struct {
	Registration
	schema *jsonschema.Schema
	name   string
}

type Access struct {
	Tool        ToolID   `json:"tool"`
	Description string   `json:"description,omitempty"`
	Decision    Decision `json:"decision"`
	Rule        string   `json:"rule"`
}

type Invocation struct {
	Tool ToolID          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
}

type Caller struct {
	Source string `json:"source"`
	ChatID string `json:"chat_id,omitempty"`
	TurnID uint64 `json:"turn_id,omitempty"`
}

type callerKey struct{}

func WithCaller(ctx context.Context, caller Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, caller)
}

type Status string

const (
	Started          Status = "started"
	Succeeded        Status = "succeeded"
	Denied           Status = "denied"
	ApprovalRequired Status = "approval_required"
	AwaitingApproval Status = "awaiting_approval"
	ApprovalGranted  Status = "approval_granted"
	Interrupted      Status = "interrupted"
	Failed           Status = "failed"
	Unknown          Status = "unknown"
)

type Outcome struct {
	CallID string          `json:"call_id"`
	Status Status          `json:"status"`
	Code   string          `json:"code,omitempty"`
	Rule   string          `json:"rule,omitempty"`
	Value  json.RawMessage `json:"value,omitempty"`
}

var ErrOutcomeUnknown = errors.New("tool outcome unknown")

type Dispatcher struct {
	tools     map[ToolID]registration
	names     map[string]ToolID
	policy    *Policy
	approvals *approvals
	journal   interface{ Append(Record) error }
}

func NewDispatcher(policy *Policy, journal interface{ Append(Record) error }, registrations ...Registration) (*Dispatcher, error) {
	if policy == nil || journal == nil {
		return nil, errors.New("dispatcher requires a policy and journal")
	}
	d := &Dispatcher{
		tools: make(map[ToolID]registration), names: make(map[string]ToolID),
		policy: policy, journal: journal,
	}
	for _, reg := range registrations {
		if !reg.ID.valid() || reg.Call == nil {
			return nil, fmt.Errorf("invalid tool registration: %v", reg.ID)
		}
		if _, ok := d.tools[reg.ID]; ok {
			return nil, fmt.Errorf("duplicate tool registration: %v", reg.ID)
		}
		resolved, err := compileSchema(reg.Parameters)
		if err != nil {
			return nil, fmt.Errorf("schema for tool %v: %w", reg.ID, err)
		}
		name := toolName(reg.ID)
		if _, exists := d.names[name]; exists {
			return nil, fmt.Errorf("duplicate alias for tool %v", reg.ID)
		}
		reg.Parameters = slices.Clone(reg.Parameters)
		d.tools[reg.ID] = registration{Registration: reg, schema: resolved, name: name}
		d.names[name] = reg.ID
	}
	return d, nil
}

func (d *Dispatcher) Explain(id ToolID) Access {
	reg, ok := d.tools[id]
	if !ok {
		return Access{Tool: id, Decision: Deny, Rule: "unknown_tool"}
	}
	verdict, rule := d.policy.decide(id)
	return Access{Tool: id, Description: reg.Description, Decision: verdict, Rule: rule}
}

func (d *Dispatcher) List() []Access {
	list := make([]Access, 0, len(d.tools))
	for id := range d.tools {
		list = append(list, d.Explain(id))
	}
	sort.Slice(list, func(i, j int) bool {
		a, b := list[i].Tool, list[j].Tool
		if a.SourceID == b.SourceID {
			return a.Name < b.Name
		}
		return a.SourceID < b.SourceID
	})
	return list
}

func (d *Dispatcher) Invoke(ctx context.Context, in Invocation) (Outcome, error) {
	result := Outcome{CallID: rand.Text()}
	caller, _ := ctx.Value(callerKey{}).(Caller)
	if !validKey(caller.Source) {
		return Outcome{}, errors.New("missing or invalid dispatcher caller")
	}
	access := d.Explain(in.Tool)
	result.Rule = access.Rule
	reg, ok := d.tools[in.Tool]
	var args = in.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}

	if !ok {
		result.Status, result.Code = Denied, "unknown_tool"
	} else if err := checkArguments(reg.schema, args); err != nil {
		result.Status, result.Code, result.Rule = Denied, "invalid_args", "invalid_args"
	} else if err := ctx.Err(); err != nil {
		return Outcome{}, err
	} else {
		switch access.Decision {
		case Deny:
			result.Status, result.Code = Denied, "forbidden"
		case Ask:
			result.Status, result.Code = ApprovalRequired, "approval_required"
			if d.approvals != nil {
				result.Status = AwaitingApproval
			}
		case Allow:
			result.Status = Started
		}
	}

	if result.Status == AwaitingApproval {
		if err := d.record(caller, in.Tool, result); err != nil {
			result.Code, result.Status = "audit_unavailable", Failed
			return result, err
		}
		args = slices.Clone(args)
		decision, approvalErr := d.waitApproval(ctx, ApprovalRequest{
			CallID: result.CallID, Tool: in.Tool, Caller: caller, Args: string(args), Rule: result.Rule,
		})
		switch {
		case decision.Status == Denied:
			return decision, nil
		case ctx.Err() != nil:
			result.Status, result.Code = Interrupted, "approval_interrupted"
		case approvalErr != nil || decision.Status != ApprovalGranted:
			result.Status, result.Code = Failed, "approval_failed"
		default:
			current := d.Explain(in.Tool)
			result.Status, result.Code, result.Rule = Started, "", current.Rule
			if current.Decision == Deny {
				result.Status, result.Code = Denied, "forbidden"
			}
		}
	}

	if err := d.record(caller, in.Tool, result); err != nil {
		result.Code, result.Status = "audit_unavailable", Failed
		return result, err
	}
	if result.Status != Started {
		return result, nil
	}

	if err := ctx.Err(); err != nil {
		result.Status, result.Code = Failed, "canceled"
		return result, errors.Join(err, d.record(caller, in.Tool, result))
	}
	data, callErr := reg.Call(ctx, args)
	switch {
	case errors.Is(callErr, ErrOutcomeUnknown), callErr != nil && ctx.Err() != nil:
		result.Status, result.Code = Unknown, "outcome_unknown"
	case callErr != nil:
		result.Status, result.Code = Failed, "tool_failed"
	case !json.Valid(data):
		result.Status, result.Code = Failed, "invalid_tool_result"
	default:
		result.Status, result.Value = Succeeded, data
	}
	if err := d.record(caller, in.Tool, result); err != nil {
		return Outcome{CallID: result.CallID, Status: Unknown, Code: "audit_unavailable", Rule: result.Rule}, err
	}
	return result, nil
}

func compileSchema(raw json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if doc["type"] != "object" {
		return nil, errors.New("tool schema must have type object")
	}
	const uri = "urn:cyan-mint:tool-schema"
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(noSchemaIO{})
	if err := compiler.AddResource(uri, doc); err != nil {
		return nil, err
	}
	return compiler.Compile(uri)
}

type noSchemaIO struct{}

func (noSchemaIO) Load(string) (any, error) {
	return nil, errors.New("external tool schema references are disabled")
}

func checkArguments(schema *jsonschema.Schema, args json.RawMessage) error {
	if len(args) > maxArguments {
		return errors.New("tool arguments exceed size limit")
	}
	object, err := decodeObject(args)
	if err != nil {
		return err
	}
	return schema.Validate(object)
}

func decodeObject(raw json.RawMessage) (map[string]any, error) {
	if !jsontext.Value(raw).IsValid() {
		return nil, errors.New("expected JSON with unique object keys")
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("expected a JSON object")
	}
	return object, nil
}

func (d *Dispatcher) record(caller Caller, id ToolID, out Outcome) error {
	// Malformed tool IDs must not bloat the audit log.
	if !id.valid() {
		id = ToolID{}
	}
	return d.journal.Append(Record{
		CallID: out.CallID, Tool: id, Caller: caller, At: time.Now().UTC(),
		Status: out.Status, Code: out.Code, Rule: out.Rule,
	})
}
