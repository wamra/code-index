package lsp

import (
	"context"
	"encoding/json"
	"fmt"
)

// parseLocations reads the answer of a request that returns Location |
// Location[] | LocationLink[] | null (definition-like requests).
func parseLocations(raw json.RawMessage) ([]Location, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '{' {
		raw = append(append([]byte("["), raw...), ']')
	}
	var items []struct {
		Location
		TargetURI            string `json:"targetUri"`
		TargetSelectionRange Range  `json:"targetSelectionRange"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	out := make([]Location, 0, len(items))
	for _, it := range items {
		if it.URI == "" && it.TargetURI != "" {
			out = append(out, Location{URI: it.TargetURI, Range: it.TargetSelectionRange})
			continue
		}
		out = append(out, it.Location)
	}
	return out, nil
}

// Implementation requests textDocument/implementation at pos: the locations
// of the implementations of an interface or of an interface method (null
// gives none). A server that did not advertise implementationProvider is not
// asked.
func (cl *Client) Implementation(ctx context.Context, uri string, pos Position) ([]Location, error) {
	if !cl.caps.Implementation {
		return nil, fmt.Errorf("implementation: %w", ErrNotAdvertised)
	}
	var raw json.RawMessage
	err := cl.Call(ctx, "textDocument/implementation", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     pos,
	}, &raw)
	if err != nil {
		return nil, err
	}
	locs, err := parseLocations(raw)
	if err != nil {
		return nil, fmt.Errorf("implementation result: %w", err)
	}
	return locs, nil
}

// TypeHierarchyItem is a type the server knows, as answered by
// textDocument/prepareTypeHierarchy. Data is opaque server state that must be
// sent back unchanged.
type TypeHierarchyItem struct {
	Name           string          `json:"name"`
	Kind           int             `json:"kind"`
	Detail         string          `json:"detail,omitempty"`
	URI            string          `json:"uri"`
	Range          Range           `json:"range"`
	SelectionRange Range           `json:"selectionRange"`
	Data           json.RawMessage `json:"data,omitempty"`
}

// PrepareTypeHierarchy requests textDocument/prepareTypeHierarchy at pos.
func (cl *Client) PrepareTypeHierarchy(ctx context.Context, uri string, pos Position) ([]TypeHierarchyItem, error) {
	if !cl.caps.TypeHierarchy {
		return nil, fmt.Errorf("prepareTypeHierarchy: %w", ErrNotAdvertised)
	}
	var items []TypeHierarchyItem
	err := cl.Call(ctx, "textDocument/prepareTypeHierarchy", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     pos,
	}, &items)
	return items, err
}

// Supertypes requests typeHierarchy/supertypes for an item returned by
// PrepareTypeHierarchy.
func (cl *Client) Supertypes(ctx context.Context, item TypeHierarchyItem) ([]TypeHierarchyItem, error) {
	if !cl.caps.TypeHierarchy {
		return nil, fmt.Errorf("supertypes: %w", ErrNotAdvertised)
	}
	var items []TypeHierarchyItem
	err := cl.Call(ctx, "typeHierarchy/supertypes", map[string]any{"item": item}, &items)
	return items, err
}
