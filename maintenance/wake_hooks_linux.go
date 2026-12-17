//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type hookConfig struct {
	Sources map[string]string `json:"sources"`
	GitHub  bool              `json:"github"`
}

type hookEvent struct {
	Source   string    `json:"source"`
	ID       string    `json:"id"`
	Route    string    `json:"route"`
	Body     string    `json:"body"`
	Status   string    `json:"status"`
	Evidence string    `json:"evidence"`
	Received time.Time `json:"received"`
}

func hookToken(s string) bool {
	if s == "" || len(s) > 192 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || strings.ContainsRune("._:-", c)) {
			return false
		}
	}
	return true
}

func hookKey(source, id string) string {
	return digest([]byte(source + "\x00" + id))
}

func readHooks() (hookConfig, error) {
	path := filepath.Join(wakeDir, "hooks.json")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return hookConfig{Sources: map[string]string{}}, nil
	}
	if err != nil {
		return hookConfig{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return hookConfig{}, errors.New("hooks configuration must be a private regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return hookConfig{}, err
	}
	var cfg hookConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return hookConfig{}, err
	}
	if cfg.Sources == nil {
		cfg.Sources = map[string]string{}
	}
	for source, route := range cfg.Sources {
		if !hookToken(source) || route != "astra" && route != "wake" {
			return hookConfig{}, errors.New("invalid hook source or route")
		}
	}
	if cfg.GitHub {
		if _, ok := cfg.Sources["github"]; !ok {
			return hookConfig{}, errors.New("github watcher requires an approved github source")
		}
	}
	return cfg, nil
}

func hookFileLock() (func(), error) {
	path := filepath.Join(wakeDir, "hooks.lock")
	if err := os.MkdirAll(wakeDir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func submitHook(source, id string, input io.Reader) error {
	if !hookToken(source) || !hookToken(id) || input == nil {
		return errors.New("invalid hook source, ID, or input")
	}
	cfg, err := readHooks()
	if err != nil {
		return err
	}
	route, ok := cfg.Sources[source]
	if !ok {
		return errors.New("unknown hook source")
	}
	body, err := io.ReadAll(io.LimitReader(input, 4097))
	if err != nil {
		return err
	}
	if len(body) > 4096 || !utf8.Valid(body) {
		return errors.New("hook input must be valid UTF-8 of at most 4096 bytes")
	}
	unlock, err := hookFileLock()
	if err != nil {
		return err
	}
	defer unlock()

	key := hookKey(source, id)
	path := filepath.Join(wakeDir, "hooks", key+".json")
	if _, err := os.Lstat(path); err == nil {
		var prior hookEvent
		if err := readJSON(path, &prior); err != nil {
			return err
		}
		if prior.Status == "pending" {
			return durableWrite(wakeDir+"/hooks.notify", key)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	ev := hookEvent{
		Source: source, ID: id, Route: route, Body: string(body),
		Status: "pending", Received: time.Now().UTC(),
	}
	if err := durableWrite(path, ev); err != nil {
		return err
	}
	if err := durableWrite(filepath.Join(wakeDir, "hooks.notify"), key); err != nil {
		return err
	}
	return nil
}

func validHookEvent(key string, ev hookEvent, cfg hookConfig) bool {
	return hookToken(ev.Source) && hookToken(ev.ID) &&
		hookKey(ev.Source, ev.ID) == key &&
		cfg.Sources[ev.Source] == ev.Route &&
		(ev.Route == "wake" || ev.Route == "astra") &&
		(ev.Status == "pending" || ev.Status == "done" || ev.Status == "uncertain" || ev.Status == "declined") &&
		utf8.ValidString(ev.Body) && len(ev.Body) <= 4096
}

func pendingHooks() (map[string]hookEvent, error) {
	result := make(map[string]hookEvent)
	cfg, err := readHooks()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(wakeDir, "hooks")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		key := strings.TrimSuffix(name, ".json")
		if len(key) != 64 {
			return nil, errors.New("invalid hook event filename")
		}
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("hook event must be a private regular file")
		}
		var ev hookEvent
		if err := readJSON(filepath.Join(dir, name), &ev); err != nil {
			return nil, err
		}
		if ev.Status != "pending" || cfg.Sources[ev.Source] != ev.Route {
			continue
		}
		if !validHookEvent(key, ev, cfg) {
			return nil, errors.New("hook event does not match approved configuration")
		}
		result[key] = ev
	}
	return result, nil
}

func saveHook(key string, ev hookEvent) error {
	cfg, err := readHooks()
	if err != nil {
		return err
	}
	if len(key) != 64 || !validHookEvent(key, ev, cfg) {
		return errors.New("invalid hook event")
	}
	return durableWrite(filepath.Join(wakeDir, "hooks", key+".json"), ev)
}
