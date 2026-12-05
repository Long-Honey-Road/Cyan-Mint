package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

type Definition struct {
	Tool        ToolID
	Name        string
	Description string
	Parameters  json.RawMessage
}

func (d *Dispatcher) Catalog() []Definition {
	return d.catalog(false)
}

func (d *Dispatcher) catalog(controls bool) []Definition {
	var definitions []Definition
	for _, access := range d.List() {
		if access.Decision == Deny || controls != (d.codeMode && isCodeModeControl(access.Tool)) {
			continue
		}
		reg := d.tools[access.Tool]
		definitions = append(definitions, Definition{
			Tool: access.Tool, Name: reg.name, Description: reg.Description,
			Parameters: slices.Clone(reg.Parameters),
		})
	}
	return definitions
}

func (d *Dispatcher) InvokeNamed(ctx context.Context, name string, args json.RawMessage) (Outcome, error) {
	return d.Invoke(ctx, Invocation{Tool: d.names[name], Args: args})
}

func toolName(id ToolID) string {
	name := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '_'
	}, id.SourceID+"_"+id.Name)
	digest := sha256.Sum256([]byte(id.SourceID + "\x00" + id.Name))
	return name[:min(47, len(name))] + "_" + hex.EncodeToString(digest[:8])
}
