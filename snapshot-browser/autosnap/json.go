package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Reading and writing JSON.

// ---- Loosely typed JSON ----
// The file may be from an older version or edited by hand, and the page sends
// what its fields hold: a count can be a string, a tick 1 or true.

type object = map[string]any

func text(v any, none string) string {
	switch v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "1"
		}
		return ""
	}
	return none
}

func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case string:
		return v != "" && v != "0"
	case json.Number:
		f, _ := v.Float64()
		return f != 0
	case []any:
		return len(v) > 0
	case object:
		return len(v) > 0
	}
	return false
}

func keepOf(v any) Keep {
	var keep Keep
	counts, _ := v.(object)
	for _, p := range periods {
		n, _ := strconv.ParseFloat(strings.TrimSpace(text(counts[p], "0")), 64)
		*keep.count(p) = int(max(0, min(10000, n)))
	}
	return keep
}

// objects gives the objects in a list. PHP writes a list with gaps, and some
// lists with one entry, as an object: then those in it, in their order.
func objects(raw json.RawMessage) []object {
	list := []object{}
	for _, m := range members(raw) {
		if o, ok := decode(m.value).(object); ok {
			list = append(list, o)
		}
	}
	return list
}

type member struct {
	name  string
	value json.RawMessage
}

// members lists what is in a JSON object, in its order (a map would lose it),
// or in a list, named by place: PHP writes an empty object as [].
func members(raw json.RawMessage) []member {
	d := json.NewDecoder(bytes.NewReader(raw))
	open, _ := d.Token()
	if open != json.Delim('{') && open != json.Delim('[') {
		return nil
	}
	list := []member{}
	for i := 0; d.More(); i++ {
		m := member{name: strconv.Itoa(i)}
		if open == json.Delim('{') {
			t, err := d.Token()
			if err != nil {
				break
			}
			m.name, _ = t.(string)
		}
		if d.Decode(&m.value) != nil {
			break
		}
		list = append(list, m)
	}
	return list
}

func decode(raw json.RawMessage) any {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	_ = d.Decode(&v)
	return v
}

// ---- In order ----

// inOrder writes a list as a JSON object, in its order (a map would lose it).
func inOrder[T any](list []T, entry func(T) (key string, value any)) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, one := range list {
		if i > 0 {
			b.WriteByte(',')
		}
		key, value := entry(one)
		if err := e.Encode(key); err != nil {
			return nil, err
		}
		b.WriteByte(':')
		if err := e.Encode(value); err != nil {
			return nil, err
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// nullable is a text that is null in JSON when it is empty: where something is
// that isn't mounted.
type nullable string

func (p nullable) MarshalJSON() ([]byte, error) {
	if p == "" {
		return []byte("null"), nil
	}
	return json.Marshal(string(p))
}

// ---- Files ----

// writeJSON replaces a file in one step.
func writeJSON(file string, v any) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "    ")
	err := e.Encode(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o755)
	}
	if err == nil {
		err = os.WriteFile(file+".tmp", b.Bytes(), 0o644)
	}
	if err == nil {
		err = os.Rename(file+".tmp", file)
	}
	return err
}
