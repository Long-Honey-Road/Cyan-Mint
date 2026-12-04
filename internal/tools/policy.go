package tools

import (
	"fmt"
	"io"

	"github.com/pelletier/go-toml/v2"
)

type Decision string

const (
	Allow Decision = "allow"
	Ask   Decision = "ask"
	Deny  Decision = "deny"
)

type policyFile struct {
	Version    int                 `toml:"format_version"`
	Groups     map[string]group    `toml:"groups"`
	Defaults   map[string]Decision `toml:"defaults"`
	Exceptions []exception         `toml:"exceptions"`
	Denies     []denyRule          `toml:"denies"`
}

type group struct {
	Title string   `toml:"title"`
	Tools []ToolID `toml:"tools,inline,multiline"`
}

type exception struct {
	Source   string   `toml:"source"`
	Name     string   `toml:"name"`
	Decision Decision `toml:"decision"`
}

type denyRule struct {
	Source string `toml:"source"`
	Name   string `toml:"name"`
	Group  string `toml:"group"`
}

type PolicyGroup struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Default Decision `json:"default,omitempty"`
	Blocked bool     `json:"blocked,omitempty"`
}

type Policy struct {
	document   policyFile
	revision   string
	filePath   string
	titles     map[string]string
	membership map[ToolID]string
	defaults   map[string]Decision
	exceptions map[ToolID]Decision
	denies     []denyRule
}

func ParsePolicy(r io.Reader) (*Policy, error) {
	var file policyFile
	if err := toml.NewDecoder(r).DisallowUnknownFields().Decode(&file); err != nil {
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("unsupported policy format_version %d", file.Version)
	}
	p := &Policy{
		document:   file,
		titles:     make(map[string]string, len(file.Groups)),
		membership: make(map[ToolID]string),
		defaults:   file.Defaults,
		exceptions: make(map[ToolID]Decision),
		denies:     file.Denies,
	}
	for name, g := range file.Groups {
		if !validKey(name) {
			return nil, fmt.Errorf("invalid group ID %q", name)
		}
		p.titles[name] = g.Title
		for _, id := range g.Tools {
			if !id.valid() {
				return nil, fmt.Errorf("invalid tool ID in group %q: %v", name, id)
			}
			if previous, exists := p.membership[id]; exists {
				return nil, fmt.Errorf("tool %v listed in groups %q and %q", id, previous, name)
			}
			p.membership[id] = name
		}
	}
	for name, value := range file.Defaults {
		if _, ok := file.Groups[name]; !ok || !validDecision(value) {
			return nil, fmt.Errorf("invalid default for group %q: %q", name, value)
		}
	}
	for _, ex := range file.Exceptions {
		id := ToolID{SourceID: ex.Source, Name: ex.Name}
		if !id.valid() || !validDecision(ex.Decision) {
			return nil, fmt.Errorf("invalid exception for %v", id)
		}
		if _, exists := p.exceptions[id]; exists {
			return nil, fmt.Errorf("duplicate exception for %v", id)
		}
		p.exceptions[id] = ex.Decision
	}
	for _, rule := range file.Denies {
		if rule.Group != "" {
			if _, ok := file.Groups[rule.Group]; !ok || rule.Source != "" || rule.Name != "" {
				return nil, fmt.Errorf("invalid deny for group %q", rule.Group)
			}
		} else if !validSource(rule.Source) || (rule.Name != "" && !validKey(rule.Name)) {
			return nil, fmt.Errorf("invalid deny for source %q and tool %q", rule.Source, rule.Name)
		}
	}
	return p, nil
}

func validDecision(decision Decision) bool {
	return decision == Allow || decision == Ask || decision == Deny
}

func (p *Policy) decide(id ToolID) (Decision, string) {
	group := p.membership[id]
	for _, rule := range p.denies {
		switch {
		case rule.Group != "" && rule.Group == group:
			return Deny, "deny:group:" + group
		case rule.Source == id.SourceID && rule.Name == "":
			return Deny, "deny:source"
		case rule.Source == id.SourceID && rule.Name == id.Name:
			return Deny, "deny:tool"
		}
	}
	if d, ok := p.exceptions[id]; ok {
		return d, "exception"
	}
	if d, ok := p.defaults[group]; ok {
		return d, "group:" + group
	}
	return Deny, "default_deny"
}
