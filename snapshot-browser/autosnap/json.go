package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// Reading and writing JSON.

type object = map[string]any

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

// readInOrder reads one back, giving each entry to add. PHP, as older versions were
// written in, has [] for an empty one.
func readInOrder[T any](raw []byte, add func(key string, value T)) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return err
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return err
		}
		var value T
		if err := d.Decode(&value); err != nil {
			return err
		}
		add(key.(string), value)
	}
	return nil
}

// byName is a JSON object the pages show in the order people sort names.
type byName[T any] map[string]T

func (m byName[T]) sorted() []string { return slices.SortedFunc(maps.Keys(m), natural) }

func (m byName[T]) MarshalJSON() ([]byte, error) {
	return inOrder(m.sorted(), func(name string) (string, any) { return name, m[name] })
}

func (m *byName[T]) UnmarshalJSON(raw []byte) error {
	*m = byName[T]{}
	return readInOrder(raw, func(name string, value T) { (*m)[name] = value })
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

// checkSaved is asked before anything goes by the saved settings: one that is damaged
// must not count as empty, or the next save would wipe what was in it.
func checkSaved() error {
	for file, into := range map[string]any{settingsFile: &Settings{}, schedulesFile: &Schedules{}, remotesFile: &Remotes{}} {
		raw, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = json.Unmarshal(raw, into)
		}
		if err != nil {
			return fmt.Errorf("%s is damaged: put back a copy of it, or delete it to start over (%w)", file, err)
		}
	}
	return nil
}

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
