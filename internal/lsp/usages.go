package lsp

import (
	"context"
	"encoding/json"
	"fmt"
)

// Highlight kinds of textDocument/documentHighlight.
const (
	HighlightText  = 1
	HighlightRead  = 2
	HighlightWrite = 3
)

// Highlight is one occurrence of the symbol at the asked position, in the asked
// document. Kind is 0 when the server did not say.
type Highlight struct {
	Range Range `json:"range"`
	Kind  int   `json:"kind,omitempty"`
}

// DocumentHighlight requests textDocument/documentHighlight at pos: every
// occurrence of the symbol there inside the document, each marked Text, Read
// or Write. A server that did not advertise documentHighlightProvider is not
// asked.
func (cl *Client) DocumentHighlight(ctx context.Context, uri string, pos Position) ([]Highlight, error) {
	if !cl.caps.Highlight {
		return nil, fmt.Errorf("documentHighlight: %w", ErrNotAdvertised)
	}
	var raw json.RawMessage
	err := cl.Call(ctx, "textDocument/documentHighlight", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     pos,
	}, &raw)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var out []Highlight
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("documentHighlight result: %w", err)
	}
	return out, nil
}
