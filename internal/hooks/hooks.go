// Package hooks edits the code-index entries of a Claude Code settings.json:
// the SessionStart and PostToolUse command hooks that run `index --hook
// --stdin-hook`. Edits are made in the text of the file, so every byte outside
// the inserted or removed entry stays as it was (key order, indentation, odd
// spacing), and a file that is not valid JSON is refused untouched.
package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Marker identifies our command in a hook entry.
const Marker = "index --hook --stdin-hook"

// Timeout is the "timeout" of an entry in seconds. A command hook with async
// true is not cut by it, but it is the documented bound and exceeds
// index.auto_deadline_s (120 by default).
const Timeout = 180

// Spec is one hook event we install into.
type Spec struct {
	Event   string
	Matcher string
}

// Specs are the events that start an automatic run: a session starting (not a
// compact) and the file-editing tools finishing.
var Specs = []Spec{
	{"SessionStart", "startup|resume|clear"},
	{"PostToolUse", "Edit|Write|MultiEdit|NotebookEdit"},
}

// Command is the hook command line for the binary at path (quoted when it
// needs it; on Windows with forward slashes, which both bash and PowerShell
// read, since bash would eat backslashes).
func Command(bin string) string {
	if os.PathSeparator == '\\' {
		bin = filepath.ToSlash(bin)
	}
	if strings.ContainsAny(bin, " \t\"'$`\\&|;<>()*?[]{}~#") {
		if os.PathSeparator == '\\' {
			bin = `"` + strings.ReplaceAll(bin, `"`, `\"`) + `"`
		} else {
			bin = "'" + strings.ReplaceAll(bin, "'", `'\''`) + "'"
		}
	}
	return bin + " " + Marker
}

type handler struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
	Async   bool   `json:"async"`
}

type group struct {
	Matcher string    `json:"matcher"`
	Hooks   []handler `json:"hooks"`
}

func entry(s Spec, bin string) group {
	return group{s.Matcher, []handler{{"command", Command(bin), Timeout, true}}}
}

// orderedOne is a JSON object with one member.
type orderedOne struct {
	key string
	val any
}

func (o orderedOne) MarshalJSON() ([]byte, error) {
	k, _ := json.Marshal(o.key)
	v, err := json.Marshal(o.val)
	return append(append(append([]byte("{"), k...), ':'), append(v, '}')...), err
}

// span is a byte range [s, e) of the settings text.
type span struct{ s, e int }

type member struct {
	key      string
	keyStart int
	val      span
}

// scanValue returns the end of the JSON value that starts at i (after any
// whitespace) in src.
func scanValue(src []byte, i int) (span, error) {
	for i < len(src) && isSpace(src[i]) {
		i++
	}
	dec := json.NewDecoder(bytes.NewReader(src[i:]))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return span{}, err
	}
	return span{i, i + len(raw)}, nil
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }

// members lists the members of the object at v.
func members(src []byte, v span) ([]member, error) {
	if src[v.s] != '{' {
		return nil, errors.New("not an object")
	}
	var out []member
	i := v.s + 1
	for {
		for i < v.e && (isSpace(src[i]) || src[i] == ',') {
			i++
		}
		if src[i] == '}' {
			return out, nil
		}
		ks, err := scanValue(src, i)
		if err != nil {
			return nil, err
		}
		var key string
		if err := json.Unmarshal(src[ks.s:ks.e], &key); err != nil {
			return nil, err
		}
		j := ks.e
		for isSpace(src[j]) {
			j++
		}
		if src[j] != ':' {
			return nil, errors.New("expected ':'")
		}
		val, err := scanValue(src, j+1)
		if err != nil {
			return nil, err
		}
		out = append(out, member{key, ks.s, val})
		i = val.e
	}
}

// elements lists the elements of the array at v.
func elements(src []byte, v span) ([]span, error) {
	if src[v.s] != '[' {
		return nil, errors.New("not an array")
	}
	var out []span
	i := v.s + 1
	for {
		for i < v.e && (isSpace(src[i]) || src[i] == ',') {
			i++
		}
		if src[i] == ']' {
			return out, nil
		}
		el, err := scanValue(src, i)
		if err != nil {
			return nil, err
		}
		out = append(out, el)
		i = el.e
	}
}

// doc is a settings text under edit.
type doc struct {
	src  []byte
	unit string // one level of indentation; "" for a file on one line
}

func newDoc(src []byte) *doc {
	d := &doc{src: src, unit: "  "}
	if !bytes.Contains(bytes.TrimRight(src, "\r\n"), []byte("\n")) {
		d.unit = ""
		return d
	}
	// the indentation of the first line that starts with whitespace then a quote
	for _, line := range strings.Split(string(src), "\n") {
		t := strings.TrimLeft(line, " \t")
		if t != line && strings.HasPrefix(t, `"`) {
			d.unit = line[:len(line)-len(t)]
			break
		}
	}
	return d
}

func (d *doc) splice(s, e int, with string) {
	d.src = append(append(append([]byte(nil), d.src[:s]...), with...), d.src[e:]...)
}

// render is v as JSON at nesting depth (the first line is not indented).
func (d *doc) render(v any, depth int) string {
	if d.unit == "" {
		b, _ := json.Marshal(v)
		return string(b)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent(strings.Repeat(d.unit, depth), d.unit)
	_ = enc.Encode(v)
	return strings.TrimRight(buf.String(), "\n")
}

// gap is the separator before a child at depth: a newline and the indent.
func (d *doc) gap(depth int) string {
	if d.unit == "" {
		return ""
	}
	return "\n" + strings.Repeat(d.unit, depth)
}

// appendElement adds rendered (an element at depth+1) to the array at v.
func (d *doc) appendElement(v span, depth int, rendered string) error {
	els, err := elements(d.src, v)
	if err != nil {
		return err
	}
	if len(els) == 0 {
		d.splice(v.s, v.e, "["+d.gap(depth+1)+rendered+d.gap(depth)+"]")
		return nil
	}
	last := els[len(els)-1]
	d.splice(last.e, last.e, ","+d.gap(depth+1)+rendered)
	return nil
}

// appendMember adds "key": rendered to the object at v.
func (d *doc) appendMember(v span, depth int, key, rendered string) error {
	ms, err := members(d.src, v)
	if err != nil {
		return err
	}
	k, _ := json.Marshal(key)
	text := string(k) + ": " + rendered
	if d.unit == "" {
		text = string(k) + ":" + rendered
	}
	if len(ms) == 0 {
		d.splice(v.s, v.e, "{"+d.gap(depth+1)+text+d.gap(depth)+"}")
		return nil
	}
	last := ms[len(ms)-1]
	d.splice(last.val.e, last.val.e, ","+d.gap(depth+1)+text)
	return nil
}

// removeRange deletes the child that occupies [cs, ce) from a container whose
// other children are at siblings (the container's children, in order),
// together with one comma and the whitespace before it.
func (d *doc) removeChild(open int, idx int, starts, ends []int) {
	cs, ce := starts[idx], ends[idx]
	switch {
	case len(starts) == 1:
		// the only child: leave the container empty
		i := open + 1
		j := ce
		for isSpace(d.src[j]) {
			j++
		}
		d.splice(i, j, "")
	case idx > 0:
		// drop from the end of the previous child (its comma comes with us)
		d.splice(ends[idx-1], ce, "")
	default:
		// the first child: drop it and the comma and whitespace after it
		j := ce
		for isSpace(d.src[j]) {
			j++
		}
		if d.src[j] == ',' {
			j++
		}
		for isSpace(d.src[j]) && j < starts[1] {
			j++
		}
		d.splice(cs, j, "")
	}
}

// rootObject parses src and returns the root object's span.
func rootObject(src []byte, path string) (span, error) {
	v, err := scanValue(src, 0)
	if err != nil {
		return span{}, fmt.Errorf("%s: %w", path, err)
	}
	if src[v.s] != '{' {
		return span{}, fmt.Errorf("%s: the top level is not a JSON object", path)
	}
	if rest := bytes.TrimSpace(src[v.e:]); len(rest) > 0 {
		return span{}, fmt.Errorf("%s: unexpected text after the JSON object", path)
	}
	return v, nil
}

func find(ms []member, key string) (member, bool) {
	for _, m := range ms {
		if m.key == key {
			return m, true
		}
	}
	return member{}, false
}

// ours reports whether a hook handler object (json) is one of ours.
func ours(raw []byte) bool {
	var h struct {
		Command string `json:"command"`
	}
	return json.Unmarshal(raw, &h) == nil && strings.Contains(h.Command, Marker)
}

// groupHandlers returns the spans of the handlers of one matcher group.
func groupHandlers(src []byte, group span) (hs span, els []span, ok bool) {
	ms, err := members(src, group)
	if err != nil {
		return span{}, nil, false
	}
	m, found := find(ms, "hooks")
	if !found {
		return span{}, nil, false
	}
	els, err = elements(src, m.val)
	return m.val, els, err == nil
}

func eventHasOurs(src []byte, arr span) bool {
	groups, err := elements(src, arr)
	if err != nil {
		return false
	}
	for _, g := range groups {
		if _, hs, ok := groupHandlers(src, g); ok {
			for _, h := range hs {
				if ours(src[h.s:h.e]) {
					return true
				}
			}
		}
	}
	return false
}

// hooksSection locates root.hooks; found is false when the file has none.
func hooksSection(src []byte, root span, path string) (ms []member, hooks member, found bool, err error) {
	ms, err = members(src, root)
	if err != nil {
		return nil, member{}, false, fmt.Errorf("%s: %w", path, err)
	}
	hooks, found = find(ms, "hooks")
	if found && src[hooks.val.s] != '{' {
		return nil, member{}, false, fmt.Errorf("%s: \"hooks\" is not an object", path)
	}
	return ms, hooks, found, nil
}

func readSettings(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return b, nil
}

// Render returns the settings text Install would write and whether it differs
// from the current file. A missing or empty file counts as {}.
func Render(path, bin string) (out []byte, changed bool, err error) {
	src, err := readSettings(path)
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(src)) == 0 {
		src = []byte("{}\n")
	}
	d := newDoc(src)
	for _, spec := range Specs {
		root, err := rootObject(d.src, path)
		if err != nil {
			return nil, false, err
		}
		_, hooks, found, err := hooksSection(d.src, root, path)
		if err != nil {
			return nil, false, err
		}
		rendered := func(depth int) string { return d.render([]group{entry(spec, bin)}, depth) }
		if !found {
			if err := d.appendMember(root, 0, "hooks", d.render(orderedOne{spec.Event, []group{entry(spec, bin)}}, 1)); err != nil {
				return nil, false, fmt.Errorf("%s: %w", path, err)
			}
			changed = true
			continue
		}
		evs, err := members(d.src, hooks.val)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
		ev, ok := find(evs, spec.Event)
		if !ok {
			if err := d.appendMember(hooks.val, 1, spec.Event, rendered(2)); err != nil {
				return nil, false, fmt.Errorf("%s: %w", path, err)
			}
			changed = true
			continue
		}
		if d.src[ev.val.s] != '[' {
			return nil, false, fmt.Errorf("%s: hooks.%s is not an array", path, spec.Event)
		}
		if eventHasOurs(d.src, ev.val) {
			continue
		}
		if err := d.appendElement(ev.val, 2, d.render(entry(spec, bin), 3)); err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
		changed = true
	}
	if _, err := rootObject(d.src, path); err != nil {
		return nil, false, fmt.Errorf("internal error: the edited settings are not valid JSON: %w", err)
	}
	return d.src, changed, nil
}

// RenderUninstall returns the settings text with our entries removed (and only
// those: a handler of ours inside a group that holds other handlers is removed
// alone) and whether anything was removed.
func RenderUninstall(path string) (out []byte, changed bool, err error) {
	src, err := readSettings(path)
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(src)) == 0 {
		return src, false, nil
	}
	d := newDoc(src)
	for _, spec := range Specs {
		for { // one removal per pass: offsets change after each
			root, err := rootObject(d.src, path)
			if err != nil {
				return nil, false, err
			}
			_, hooks, found, err := hooksSection(d.src, root, path)
			if err != nil {
				return nil, false, err
			}
			if !found {
				break
			}
			evs, _ := members(d.src, hooks.val)
			ev, ok := find(evs, spec.Event)
			if !ok || d.src[ev.val.s] != '[' {
				break
			}
			if !d.removeOneOurs(ev.val) {
				break
			}
			changed = true
			// drop an event array that is now empty, and an empty hooks object
			evs, _ = members(d.src, hooks.val)
			ev, _ = find(evs, spec.Event)
			if els, _ := elements(d.src, ev.val); len(els) == 0 {
				starts, ends := make([]int, len(evs)), make([]int, len(evs))
				idx := 0
				for i, m := range evs {
					starts[i], ends[i] = m.keyStart, m.val.e
					if m.key == spec.Event {
						idx = i
					}
				}
				d.removeChild(hooks.val.s, idx, starts, ends)
				ms, _ := members(d.src, root)
				if h, ok := find(ms, "hooks"); ok {
					if rest, _ := members(d.src, h.val); len(rest) == 0 {
						starts, ends := make([]int, len(ms)), make([]int, len(ms))
						idx := 0
						for i, m := range ms {
							starts[i], ends[i] = m.keyStart, m.val.e
							if m.key == "hooks" {
								idx = i
							}
						}
						d.removeChild(root.s, idx, starts, ends)
					}
				}
			}
		}
	}
	if changed {
		if _, err := rootObject(d.src, path); err != nil {
			return nil, false, fmt.Errorf("internal error: the edited settings are not valid JSON: %w", err)
		}
	}
	return d.src, changed, nil
}

// removeOneOurs removes the first handler of ours from the event array at
// arr (the whole group when that was its only handler) and says whether it
// found one.
func (d *doc) removeOneOurs(arr span) bool {
	groups, err := elements(d.src, arr)
	if err != nil {
		return false
	}
	for gi, g := range groups {
		hsSpan, hs, ok := groupHandlers(d.src, g)
		if !ok {
			continue
		}
		for hi, h := range hs {
			if !ours(d.src[h.s:h.e]) {
				continue
			}
			if len(hs) == 1 {
				starts, ends := spansOf(groups)
				d.removeChild(arr.s, gi, starts, ends)
			} else {
				starts, ends := spansOf(hs)
				d.removeChild(hsSpan.s, hi, starts, ends)
			}
			return true
		}
	}
	return false
}

func spansOf(sp []span) (starts, ends []int) {
	for _, s := range sp {
		starts = append(starts, s.s)
		ends = append(ends, s.e)
	}
	return
}

// Active reports which of our events carry the hook in the settings file at
// path (nil when none, or the file is missing or unreadable).
func Active(path string) []string {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	root, err := rootObject(src, path)
	if err != nil {
		return nil
	}
	_, hooks, found, err := hooksSection(src, root, path)
	if err != nil || !found {
		return nil
	}
	evs, _ := members(src, hooks.val)
	var out []string
	for _, spec := range Specs {
		if ev, ok := find(evs, spec.Event); ok && src[ev.val.s] == '[' && eventHasOurs(src, ev.val) {
			out = append(out, spec.Event)
		}
	}
	return out
}

// Write replaces the settings file with out: through a symlink rather than
// over it, by a temp file in the same directory and a rename, keeping the file
// mode, after copying an existing file once to <path>.bak-code-index.
func Write(path string, out []byte) error {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if old, err := os.ReadFile(path); err == nil {
		bak := path + ".bak-code-index"
		if _, err := os.Stat(bak); err != nil {
			if err := os.WriteFile(bak, old, 0o600); err != nil {
				return err
			}
		}
	}
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".settings-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(out); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Diff writes a unified diff of before to after to w (file names for the
// header); it writes nothing when they are equal.
func Diff(w io.Writer, name string, before, after []byte) {
	a, b := splitLines(before), splitLines(after)
	if bytes.Equal(before, after) {
		return
	}
	fmt.Fprintf(w, "--- %s\n+++ %s (after)\n", name, name)
	// longest common subsequence table
	n, m := len(a), len(b)
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[i] == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type op struct {
		c byte
		s string
	}
	var ops []op
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && a[i] == b[j]:
			ops = append(ops, op{' ', a[i]})
			i++
			j++
		case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
			ops = append(ops, op{'+', b[j]})
			j++
		default:
			ops = append(ops, op{'-', a[i]})
			i++
		}
	}
	const ctx = 3
	keep := make([]bool, len(ops))
	for i, o := range ops {
		if o.c != ' ' {
			for k := max(0, i-ctx); k <= min(len(ops)-1, i+ctx); k++ {
				keep[k] = true
			}
		}
	}
	skipped := false
	for i, o := range ops {
		if !keep[i] {
			skipped = true
			continue
		}
		if skipped {
			fmt.Fprintln(w, "...")
			skipped = false
		}
		fmt.Fprintf(w, "%c%s\n", o.c, o.s)
	}
}

func splitLines(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// PluginPrefix starts the key of the code-index plugin in enabledPlugins
// ("code-index@<marketplace>").
const PluginPrefix = "code-index@"

// LegacyPluginPrefix starts the key the plugin had in v0.7.0, when it was named
// code-index-search. Such an install still runs the automatic index runs, so
// every check treats it like the current name.
const LegacyPluginPrefix = "code-index-search@"

// IsPluginKey reports whether an enabledPlugins key names the code-index plugin
// under its current or its legacy name.
func IsPluginKey(k string) bool {
	return strings.HasPrefix(k, PluginPrefix) || IsLegacyPluginKey(k)
}

// IsLegacyPluginKey reports whether an enabledPlugins key uses the old plugin name.
func IsLegacyPluginKey(k string) bool { return strings.HasPrefix(k, LegacyPluginPrefix) }

// LegacyPluginMessage says that id carries the old plugin name and prints the
// two commands that move to the new one.
func LegacyPluginMessage(id string) string {
	return fmt.Sprintf("%s is the old plugin name (now code-index); move with `claude plugin uninstall %s` then `claude plugin install code-index@wammy-plugins`", id, id)
}

// PluginEnabled reports whether any of the settings files enables the code-index
// plugin. The plugin starts the same automatic index runs, so with it enabled
// the command hooks must not also be written to settings.json. Files that are
// missing or not valid JSON count as not enabling it.
func PluginEnabled(settingsPaths ...string) bool {
	for _, sp := range settingsPaths {
		b, err := os.ReadFile(sp)
		if err != nil {
			continue
		}
		var root struct {
			Enabled map[string]any `json:"enabledPlugins"`
		}
		if json.Unmarshal(b, &root) != nil {
			continue
		}
		for k, v := range root.Enabled {
			if on, _ := v.(bool); on && IsPluginKey(k) {
				return true
			}
		}
	}
	return false
}
