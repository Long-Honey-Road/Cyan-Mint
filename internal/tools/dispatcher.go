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
	Tool          ToolID   `json:"tool"`
	Description   string   `json:"description,omitempty"`
	Decision      Decision `json:"decision"`
	Rule          string   `json:"rule"`
	GroupID       string   `json:"group,omitempty"`
	Exception     Decision `json:"exception,omitempty"`
	ToolBlocked   bool     `json:"tool_blocked,omitempty"`
	SourceBlocked bool     `json:"source_blocked,omitempty"`
}

type Invocation struct {
	Tool ToolID          `json:"tool"`
	Args json.RawMessage `json:"args,omitempty"`
}

type Caller struct {
	Source string `json:"source"`
	ChatID string `json:"chat_id,omitempty"`
	TurnID uint64 `json:"turn_id,omitempty"`
	RunID  string `json:"run_id,omitempty"`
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
	Cause  string          `json:"cause,omitempty"`
	Rule   string          `json:"rule,omitempty"`
	Detail string          `json:"detail,omitempty"`
	Value  json.RawMessage `json:"value,omitempty"`
}

var ErrOutcomeUnknown = errors.New("tool outcome unknown")

// ReportedError identifies a diagnostic returned by a tool for its caller.
type ReportedError string

func (e ReportedError) Error() string { return string(e) }

// DiagnosticError carries a fixed diagnostic code from a trusted tool adapter.
type DiagnosticError struct {
	Cause string
	Err   error
}

func (e DiagnosticError) Error() string { return e.Err.Error() }
func (e DiagnosticError) Unwrap() error { return e.Err }

type Dispatcher struct {
	tools     map[ToolID]registration
	names     map[string]ToolID
	codeMode  bool
	policy    *policyState
	approvals *approvals
	journal   interface{ Append(Record) error }
}

func NewDispatcher(policy *Policy, journal interface{ Append(Record) error }, registrations ...Registration) (*Dispatcher, error) {
	if policy == nil || journal == nil {
		return nil, errors.New("dispatcher requires a policy and journal")
	}
	d := &Dispatcher{
		tools: make(map[ToolID]registration), names: make(map[string]ToolID),
		policy: &policyState{path: policy.filePath}, journal: journal,
	}
	d.policy.active.Store(policy)
	for _, reg := range registrations {
		if err := d.register(reg, toolName(reg.ID)); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *Dispatcher) register(reg Registration, name string) error {
	if !reg.ID.valid() || reg.Call == nil {
		return fmt.Errorf("invalid tool registration: %v", reg.ID)
	}
	if _, ok := d.tools[reg.ID]; ok {
		return fmt.Errorf("duplicate tool registration: %v", reg.ID)
	}
	if _, ok := d.names[name]; ok {
		return fmt.Errorf("duplicate alias for tool %v", reg.ID)
	}
	schema, err := compileSchema(reg.Parameters)
	if err != nil {
		return fmt.Errorf("schema for tool %v: %w", reg.ID, err)
	}
	reg.Parameters = slices.Clone(reg.Parameters)
	d.tools[reg.ID] = registration{Registration: reg, schema: schema, name: name}
	d.names[name] = reg.ID
	return nil
}

func (d *Dispatcher) Explain(id ToolID) Access {
	return d.explain(id, d.policy.active.Load())
}

func (d *Dispatcher) explain(id ToolID, p *Policy) Access {
	reg, ok := d.tools[id]
	if !ok {
		return Access{Tool: id, Decision: Deny, Rule: "unknown_tool"}
	}
	verdict, rule := p.decide(id)
	return Access{Tool: id, Description: reg.Description, Decision: verdict, Rule: rule}
}

func (d *Dispatcher) List() []Access {
	return d.list(d.policy.active.Load())
}

func (d *Dispatcher) list(p *Policy) []Access {
	list := make([]Access, 0, len(d.tools))
	for id := range d.tools {
		list = append(list, d.explain(id, p))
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

func (d *Dispatcher) Permissions() PermissionCatalog {
	return d.permissions(d.policy.active.Load())
}

func (d *Dispatcher) permissions(p *Policy) PermissionCatalog {
	access := d.list(p)
	blockedGroups := make(map[string]bool)
	blockedSources := make(map[string]bool)
	blockedTools := make(map[ToolID]bool)
	for _, deny := range p.denies {
		switch {
		case deny.Group != "":
			blockedGroups[deny.Group] = true
		case deny.Name == "":
			blockedSources[deny.Source] = true
		default:
			blockedTools[ToolID{SourceID: deny.Source, Name: deny.Name}] = true
		}
	}
	for i := range access {
		id := access[i].Tool
		access[i].GroupID = p.membership[id]
		access[i].Exception = p.exceptions[id]
		access[i].SourceBlocked = blockedSources[id.SourceID]
		access[i].ToolBlocked = blockedTools[id]
	}
	groups := make([]PolicyGroup, 0, len(p.titles))
	for id, title := range p.titles {
		groups = append(groups, PolicyGroup{
			ID: id, Title: title, Default: p.defaults[id], Blocked: blockedGroups[id],
		})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].ID < groups[j].ID })
	return PermissionCatalog{Tools: access, Groups: groups, Revision: p.revision}
}

func (d *Dispatcher) Invoke(ctx context.Context, in Invocation) (Outcome, error) {
	result := Outcome{CallID: rand.Text()}
	caller, _ := ctx.Value(callerKey{}).(Caller)
	if !validKey(caller.Source) {
		return Outcome{}, errors.New("missing or invalid dispatcher caller")
	}
	reg, ok := d.tools[in.Tool]
	var args = in.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}

	if !ok {
		result.Status, result.Code, result.Rule = Denied, "unknown_tool", "unknown_tool"
	} else if d.codeMode && isCodeModeControl(in.Tool) && (caller.Source != "loom_chat" || caller.ChatID == "" || caller.TurnID == 0 || caller.RunID != "") {
		result.Status, result.Code, result.Rule = Denied, "forbidden", "model_only"
	} else if err := checkArguments(reg.schema, args); err != nil {
		result.Status, result.Code, result.Rule = Denied, "invalid_args", "invalid_args"
	} else if err := ctx.Err(); err != nil {
		return Outcome{}, err
	} else {
		access := d.Explain(in.Tool)
		result.Rule = access.Rule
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
	if d.codeMode && isCodeModeControl(in.Tool) {
		// Nested calls must use the approval state of the live dispatcher.
		ctx = context.WithValue(ctx, codeModeCallKey{}, codeModeCall{dispatcher: d, id: result.CallID})
	}
	data, callErr := reg.Call(ctx, args)
	if diagnostic, ok := errors.AsType[DiagnosticError](callErr); ok {
		result.Cause = diagnostic.Cause
	}
	switch {
	case errors.Is(callErr, ErrOutcomeUnknown), callErr != nil && ctx.Err() != nil:
		result.Status, result.Code = Unknown, "outcome_unknown"
	case callErr != nil:
		result.Status, result.Code = Failed, "tool_failed"
		if failure, ok := errors.AsType[codeModeFailure](callErr); ok {
			result.Detail, result.Value, result.Cause = failure.detail, failure.result, failure.cause
		} else if reported, ok := errors.AsType[ReportedError](callErr); ok {
			result.Detail = string(reported)
		}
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
		Status: out.Status, Code: out.Code, Cause: out.Cause, Rule: out.Rule,
	})
}
