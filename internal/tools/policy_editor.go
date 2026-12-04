package tools

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/pelletier/go-toml/v2"
)

var (
	ErrPolicyReadOnly    = errors.New("policy editing is unavailable")
	ErrPolicyConflict    = errors.New("policy changed; refresh it and review your changes again")
	ErrPolicyFileChanged = errors.New("policy file changed on disk; restart the daemon to load it")
	ErrPolicyInvalid     = errors.New("invalid policy edits")
)

type policyState struct {
	active atomic.Pointer[Policy]
	mu     sync.Mutex
	path   string
}

type PermissionCatalog struct {
	Tools    []Access
	Groups   []PolicyGroup
	Revision string
}

type PolicyEdits struct {
	Groups  []GroupEdit  `json:"groups,omitempty"`
	Tools   []ToolEdit   `json:"tools,omitempty"`
	Sources []SourceEdit `json:"sources,omitempty"`
}

type GroupEdit struct {
	ID      string   `json:"id"`
	Default Decision `json:"default,omitempty"`
	Blocked bool     `json:"blocked"`
}

type ToolEdit struct {
	Tool      ToolID   `json:"tool"`
	GroupID   string   `json:"group,omitempty"`
	Exception Decision `json:"exception,omitempty"`
	Blocked   bool     `json:"blocked"`
}

type SourceEdit struct {
	Source  string `json:"source"`
	Blocked bool   `json:"blocked"`
}

type PolicyImpact struct {
	Tool       ToolID   `json:"tool"`
	Before     Decision `json:"before"`
	After      Decision `json:"after"`
	BeforeRule string   `json:"before_rule"`
	AfterRule  string   `json:"after_rule"`
}

func LoadPolicyFile(path string) (*Policy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	p, err := ParsePolicy(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	p.revision = policyRevision(data)
	p.filePath = path
	return p, nil
}

func (d *Dispatcher) PolicyRevision() string {
	return d.policy.active.Load().revision
}

func (d *Dispatcher) EditPolicy(revision string, edits PolicyEdits, apply bool) (PermissionCatalog, []PolicyImpact, error) {
	if d == nil || d.policy.path == "" {
		return PermissionCatalog{}, nil, ErrPolicyReadOnly
	}
	state := d.policy
	state.mu.Lock()
	defer state.mu.Unlock()

	current := state.active.Load()
	if revision != current.revision {
		return PermissionCatalog{}, nil, ErrPolicyConflict
	}
	data, err := os.ReadFile(state.path)
	if err != nil {
		return PermissionCatalog{}, nil, fmt.Errorf("read active policy: %w", err)
	}
	if policyRevision(data) != current.revision {
		return PermissionCatalog{}, nil, ErrPolicyFileChanged
	}
	if len(edits.Groups)+len(edits.Tools)+len(edits.Sources) == 0 {
		return PermissionCatalog{}, nil, fmt.Errorf("%w: no changes", ErrPolicyInvalid)
	}

	doc, err := d.editDocument(current, edits)
	if err != nil {
		return PermissionCatalog{}, nil, err
	}
	encoded, err := toml.Marshal(doc)
	if err != nil {
		return PermissionCatalog{}, nil, err
	}
	next, err := ParsePolicy(bytes.NewReader(encoded))
	if err != nil {
		return PermissionCatalog{}, nil, fmt.Errorf("%w: %v", ErrPolicyInvalid, err)
	}

	var impact []PolicyImpact
	for _, access := range d.list(current) {
		decision, rule := next.decide(access.Tool)
		if decision != access.Decision || rule != access.Rule {
			impact = append(impact, PolicyImpact{
				Tool: access.Tool, Before: access.Decision, After: decision, BeforeRule: access.Rule, AfterRule: rule,
			})
		}
	}
	next.revision = current.revision
	if apply {
		if err := writePolicyFile(state.path, encoded, revision); err != nil {
			return PermissionCatalog{}, nil, err
		}
		next.revision = policyRevision(encoded)
		state.active.Store(next)
	}
	return d.permissions(next), impact, nil
}

func (d *Dispatcher) editDocument(current *Policy, edits PolicyEdits) (policyFile, error) {
	doc := current.document
	doc.Groups = maps.Clone(doc.Groups)
	doc.Defaults = maps.Clone(doc.Defaults)
	if doc.Defaults == nil {
		doc.Defaults = make(map[string]Decision)
	}
	doc.Exceptions = slices.Clone(doc.Exceptions)
	doc.Denies = slices.Clone(doc.Denies)
	for _, edit := range edits.Groups {
		if _, ok := doc.Groups[edit.ID]; !ok {
			return policyFile{}, fmt.Errorf("%w: unknown group %q", ErrPolicyInvalid, edit.ID)
		}
		if edit.Default == "" {
			delete(doc.Defaults, edit.ID)
		} else {
			doc.Defaults[edit.ID] = edit.Default
		}
		doc.Denies = setDeny(doc.Denies, denyRule{Group: edit.ID}, edit.Blocked)
	}
	seenTools := make(map[ToolID]bool)
	for _, edit := range edits.Tools {
		if seenTools[edit.Tool] {
			return policyFile{}, fmt.Errorf("%w: duplicate tool edit", ErrPolicyInvalid)
		}
		seenTools[edit.Tool] = true
		if _, ok := d.tools[edit.Tool]; !ok {
			return policyFile{}, fmt.Errorf("%w: unknown tool", ErrPolicyInvalid)
		}
		oldGroup := current.membership[edit.Tool]
		if oldGroup != edit.GroupID {
			if oldGroup != "" {
				g := doc.Groups[oldGroup]
				g.Tools = slices.DeleteFunc(slices.Clone(g.Tools), func(id ToolID) bool { return id == edit.Tool })
				doc.Groups[oldGroup] = g
			}
			if edit.GroupID != "" {
				g, ok := doc.Groups[edit.GroupID]
				if !ok {
					return policyFile{}, fmt.Errorf("%w: unknown group %q", ErrPolicyInvalid, edit.GroupID)
				}
				g.Tools = append(slices.Clone(g.Tools), edit.Tool)
				doc.Groups[edit.GroupID] = g
			}
		}
		doc.Exceptions = slices.DeleteFunc(doc.Exceptions, func(ex exception) bool {
			return ex.Source == edit.Tool.SourceID && ex.Name == edit.Tool.Name
		})
		if edit.Exception != "" {
			doc.Exceptions = append(doc.Exceptions, exception{
				Source: edit.Tool.SourceID, Name: edit.Tool.Name, Decision: edit.Exception,
			})
		}
		doc.Denies = setDeny(doc.Denies, denyRule{Source: edit.Tool.SourceID, Name: edit.Tool.Name}, edit.Blocked)
	}
	sources := make(map[string]bool)
	for id := range d.tools {
		sources[id.SourceID] = true
	}
	for _, edit := range edits.Sources {
		if !sources[edit.Source] {
			return policyFile{}, fmt.Errorf("%w: unknown source %q", ErrPolicyInvalid, edit.Source)
		}
		doc.Denies = setDeny(doc.Denies, denyRule{Source: edit.Source}, edit.Blocked)
	}
	return doc, nil
}

func setDeny(denies []denyRule, rule denyRule, blocked bool) []denyRule {
	if !blocked {
		return slices.DeleteFunc(denies, func(value denyRule) bool { return value == rule })
	}
	if !slices.Contains(denies, rule) {
		return append(denies, rule)
	}
	return denies
}

func policyRevision(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func writePolicyFile(path string, data []byte, revision string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".policy-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		return errors.Join(err, file.Close())
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if policyRevision(current) != revision {
		return ErrPolicyFileChanged
	}
	return os.Rename(file.Name(), path)
}
