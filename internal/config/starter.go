package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/wamra/code-index/internal/provider"
)

// Older versions of `config init` (up to v2.0.0) wrote a starter file that pins
// the built-in embedder off: embed.enabled false with provider ollama and the
// default model, and index.auto_embed false. Since then embeddings are on by
// default for a file that sets no embed key, so such a file keeps a user on full
// text without saying why. OldStarter recognises exactly that file and
// UpgradeStarter removes the pin.

// oldInitCommentSums are the SHA-256 sums of the "_comment" texts that the
// older `config init` versions (v0.7.0, v0.7.1, v0.8.0 to v1.0.0, v1.1.0 and
// v2.0.0) wrote. A comment that still equals one of them was never edited and
// is replaced by InitComment on upgrade.
var oldInitCommentSums = map[string]bool{
	"55a8ff59f1edb6b783b555f4fd5a689880495d4e9092a6c15a316835574f85b6": true,
	"7f4e0eca6c9099cbd1cef3202dcb44a7f7531fe965f080ec57ee54f0e8a9e943": true,
	"2aaab0420d1f639e1a71abb9e8b7739d28117b6ed25bf267fa171280a503bdc7": true,
	"196d93cc6cff34de35007c9a4784a1958d8450a657fb78e341a84b7889c48fca": true,
	"caa7260447127922582d87f81e6649b3bc2fe1fa15c09a1cc9991c8ad359d5d8": true,
}

// oldStarterEmbedKeys are the keys of the embed section the old `config init`
// wrote that the upgrade removes (summaries stays: its default is the same).
var oldStarterEmbedKeys = []string{"enabled", "provider", "base_url", "model", "dims", "api_key_env"}

// jobj is a JSON object that keeps the order of its keys, so that rewriting a
// file changes only what the caller changed.
type jobj struct {
	keys []string
	vals map[string]any
}

func (o *jobj) get(k string) (any, bool) { v, ok := o.vals[k]; return v, ok }

func (o *jobj) del(k string) {
	if _, ok := o.vals[k]; !ok {
		return
	}
	delete(o.vals, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *jobj) set(k string, v any) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *jobj) obj(k string) *jobj {
	v, _ := o.vals[k].(*jobj)
	return v
}

func (o *jobj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(o.vals[k])
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// parseOrdered decodes data as one JSON object, numbers kept as written.
func parseOrdered(data []byte) (*jobj, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the top-level value")
	}
	o, ok := v.(*jobj)
	if !ok {
		return nil, errors.New("the top-level value is not an object")
	}
	return o, nil
}

func decodeValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	d, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	switch d {
	case '{':
		o := &jobj{vals: map[string]any{}}
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k := kt.(string)
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			o.set(k, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return o, nil
	case '[':
		arr := []any{}
		for dec.More() {
			v, err := decodeValue(dec)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return arr, nil
	}
	return nil, fmt.Errorf("unexpected %q", d)
}

func isFalse(v any) bool { b, ok := v.(bool); return ok && !b }
func isTrue(v any) bool  { b, ok := v.(bool); return ok && b }

// onlyKeys reports whether every key of o is in allowed.
func onlyKeys(o *jobj, allowed ...string) bool {
	for _, k := range o.keys {
		found := false
		for _, a := range allowed {
			if a == k {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// matchesOldStarter is the signature check on a parsed file.
func matchesOldStarter(root *jobj) bool {
	embed := root.obj("embed")
	if embed == nil || !onlyKeys(embed, "enabled", "summaries", "provider", "base_url", "model", "dims", "api_key_env") {
		return false
	}
	if v, ok := embed.get("enabled"); !ok || !isFalse(v) {
		return false
	}
	if v, ok := embed.get("provider"); !ok || v != provider.Ollama {
		return false
	}
	if v, ok := embed.get("model"); !ok || v != provider.DefaultEmbedModel {
		return false
	}
	if v, ok := embed.get("base_url"); ok && v != "" && v != provider.DefaultOllamaURL {
		return false
	}
	if v, ok := embed.get("dims"); ok {
		n, isNum := v.(json.Number)
		if !isNum || (n.String() != "0" && n.String() != fmt.Sprint(defaultEmbedDims())) {
			return false
		}
	}
	if v, ok := embed.get("api_key_env"); ok && v != "" {
		return false
	}
	if v, ok := embed.get("summaries"); ok && !isTrue(v) {
		return false
	}
	if idx := root.obj("index"); idx != nil {
		if v, ok := idx.get("auto_embed"); ok && v != nil && !isFalse(v) {
			return false
		}
	}
	return true
}

func defaultEmbedDims() int {
	k, _ := provider.KnownEmbedModel(provider.DefaultEmbedModel)
	return k.Dims
}

// OldStarter reports whether data is a config file as the older `config init`
// wrote it, with the embedder pinned off: embed.enabled false, provider
// "ollama", the default model and nothing else chosen in the embed section, and
// index.auto_embed false or unset. Anything else, including text that is not a
// JSON object, is false.
func OldStarter(data []byte) bool {
	root, err := parseOrdered(data)
	return err == nil && matchesOldStarter(root)
}

// UpgradeStarter removes the pin from a file for which OldStarter is true: the
// embed keys the old `config init` wrote (enabled, provider, base_url, model,
// dims, api_key_env) and index.auto_embed false. Every other key keeps its
// place; the "_comment" is replaced by InitComment only when it is still the text
// an older `config init` wrote. The file is re-indented with two spaces, as
// `config init` writes it. It returns an error for a file that does not match.
func UpgradeStarter(data []byte) ([]byte, error) {
	root, err := parseOrdered(data)
	if err != nil {
		return nil, err
	}
	if !matchesOldStarter(root) {
		return nil, errors.New("not a config file written by an older `config init`")
	}
	embed := root.obj("embed")
	for _, k := range oldStarterEmbedKeys {
		embed.del(k)
	}
	if len(embed.keys) == 0 {
		root.del("embed")
	}
	if idx := root.obj("index"); idx != nil {
		idx.del("auto_embed")
	}
	if c, ok := root.get("_comment"); ok {
		if s, isStr := c.(string); isStr {
			sum := sha256.Sum256([]byte(s))
			if oldInitCommentSums[hex.EncodeToString(sum[:])] {
				root.set("_comment", InitComment)
			}
		}
	}
	b, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// OldStarterFile reads path and reports whether it is an old starter (false when the
// file is missing or unreadable).
func OldStarterFile(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && OldStarter(b)
}
