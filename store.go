package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Entry struct {
	ChatID    int64  `json:"tg_chat_id"`
	MessageID int64  `json:"tg_message_id"`
	Label     string `json:"label"`
	TS        int64  `json:"ts"`
}
type State struct {
	Version    int               `json:"version"`
	Entries    map[string]Entry  `json:"entries"`
	Offset     int64             `json:"tg_offset,omitempty"`
	Marker     json.RawMessage   `json:"max_marker,omitempty"`
	PendingTG  []json.RawMessage `json:"pending_tg,omitempty"`
	PendingMAX []json.RawMessage `json:"pending_max,omitempty"`
}
type Store struct {
	mu    sync.Mutex
	path  string
	state State
}

func openStore(path string) (*Store, error) {
	s := &Store{path: path, state: State{Version: 1, Entries: map[string]Entry{}}}
	b, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return s, nil
	}
	if e != nil {
		return nil, e
	}
	if e = json.Unmarshal(b, &s.state); e != nil {
		return nil, fmt.Errorf("повреждён файл состояния: %w", e)
	}
	if s.state.Version != 1 {
		return nil, fmt.Errorf("неподдерживаемая версия состояния")
	}
	if s.state.Entries == nil {
		s.state.Entries = map[string]Entry{}
	}
	return s, nil
}
func (s *Store) snapshot() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.state)
	var v State
	_ = json.Unmarshal(b, &v)
	return v
}

// Изменение памяти подтверждается только после атомарной записи на диск.
func (s *Store) change(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, _ := json.Marshal(s.state)
	fn(&s.state)
	b, e := json.Marshal(s.state)
	if e == nil {
		e = atomicWrite(s.path, b)
	}
	if e != nil {
		s.state = State{}
		_ = json.Unmarshal(old, &s.state)
	}
	return e
}
func atomicWrite(path string, b []byte) error {
	dir := filepath.Dir(path)
	if e := os.MkdirAll(dir, 0700); e != nil {
		return e
	}
	f, e := os.CreateTemp(dir, ".store-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(f.Name(), path); e != nil {
		return e
	}
	d, e := os.Open(dir)
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func (s *Store) remember(mid string, entry Entry) error {
	return s.change(func(v *State) {
		entry.TS = time.Now().Unix()
		v.Entries[mid] = entry
		for len(v.Entries) > 5000 {
			var oldest string
			var ts int64
			for k, e := range v.Entries {
				if oldest == "" || e.TS < ts {
					oldest = k
					ts = e.TS
				}
			}
			delete(v.Entries, oldest)
		}
	})
}
