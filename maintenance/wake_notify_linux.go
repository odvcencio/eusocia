//go:build linux

package main

import (
	"context"

	"os"
	"path/filepath"

	"strings"

	"github.com/fsnotify/fsnotify"
)

func watchChanges(ctx context.Context) (<-chan struct{}, <-chan error, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, nil, err
	}
	repo, err := filepath.Abs(".")
	if err != nil {
		w.Close()
		return nil, nil, err
	}
	dirs := make(map[string]bool)
	addDir := func(path string) error {
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		path = filepath.Clean(abs)
		if dirs[path] {
			return nil
		}
		if err := w.Add(path); err != nil {
			return err
		}
		dirs[path] = true
		return nil
	}
	under := func(path, root string) (string, bool) {
		rel, err := filepath.Rel(root, path)
		return rel, err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	excluded := map[string]bool{".git": true, ".eusocia": true, ".buckley": true, "dist": true, "vendor": true, "node_modules": true}
	addWorkspace := func(root string) error {
		return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				return nil
			}
			if path != root && excluded[d.Name()] {
				return filepath.SkipDir
			}
			return addDir(path)
		})
	}
	addTree := func(root string) error {
		return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return addDir(path)
			}
			return nil
		})
	}
	if err := addWorkspace(repo); err != nil {
		w.Close()
		return nil, nil, err
	}
	gitDir := filepath.Join(repo, ".git")
	refsDir := filepath.Join(gitDir, "refs")
	for _, path := range []string{gitDir, refsDir} {
		if _, err := os.Stat(path); err == nil {
			if path == refsDir {
				err = addTree(path)
			} else {
				err = addDir(path)
			}
			if err != nil {
				w.Close()
				return nil, nil, err
			}
		} else if !os.IsNotExist(err) {
			w.Close()
			return nil, nil, err
		}
	}
	runsDir := filepath.Join(repo, ".eusocia", "runs")
	if err := addDir(runsDir); err != nil {
		w.Close()
		return nil, nil, err
	}
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		w.Close()
		return nil, nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := addDir(filepath.Join(runsDir, entry.Name())); err != nil {
				w.Close()
				return nil, nil, err
			}
		}
	}
	wake := filepath.Join(repo, wakeDir)
	links := filepath.Join(wake, "links")
	for _, path := range []string{wake, links} {
		if err := addDir(path); err != nil {
			w.Close()
			return nil, nil, err
		}
	}
	changes := make(chan struct{}, 1)
	errs := make(chan error, 1)
	go func() {
		defer close(changes)
		defer close(errs)
		defer w.Close()
		notify := func() {
			select {
			case changes <- struct{}{}:
			default:
			}
		}
		fail := func(err error) { errs <- err }
		for {
			select {
			case <-ctx.Done():
				return
			case err, ok := <-w.Errors:
				if !ok {
					fail(os.ErrClosed)
					return
				}
				fail(err)
				return
			case ev, ok := <-w.Events:
				if !ok {
					fail(os.ErrClosed)
					return
				}
				mask := fsnotify.Write | fsnotify.Create | fsnotify.Remove | fsnotify.Rename
				if ev.Op&mask == 0 {
					continue
				}
				path, err := filepath.Abs(ev.Name)
				if err != nil {
					fail(err)
					return
				}
				path = filepath.Clean(path)
				relevant := false
				if dirs[path] && ev.Op&(fsnotify.Remove|fsnotify.Rename) != 0 {
					for dir := range dirs {
						if _, ok := under(dir, path); ok {
							delete(dirs, dir)
							_ = w.Remove(dir)
						}
					}
					relevant = true
				}
				if ev.Op&fsnotify.Create != 0 {
					if st, err := os.Lstat(path); err == nil && st.IsDir() {
						if rel, ok := under(path, repo); ok {
							workspace := true
							for _, part := range strings.Split(rel, string(filepath.Separator)) {
								if excluded[part] {
									workspace = false
									break
								}
							}
							if workspace {
								err = addWorkspace(path)
								relevant = true
							}
						}
						if rel, ok := under(path, refsDir); ok && rel != "" {
							err = addTree(path)
							relevant = true
						}
						if rel, ok := under(path, runsDir); ok && rel != "" && !strings.Contains(rel, string(filepath.Separator)) {
							err = addDir(path)
							relevant = true
						}
						if err != nil && !os.IsNotExist(err) {
							fail(err)
							return
						}
					}
				}

				rel, inRepo := under(path, repo)
				if inRepo {
					parts := strings.Split(rel, string(filepath.Separator))
					switch {
					case rel == ".git/HEAD", rel == ".git/packed-refs":
						relevant = true
					case len(parts) >= 3 && parts[0] == ".git" && parts[1] == "refs":
						relevant = true
					case len(parts) == 4 && parts[0] == ".eusocia" && parts[1] == "runs" && parts[3] == "state.json":
						relevant = true
					case rel == wakeDir+"/request", rel == wakeDir+"/hooks.notify", rel == wakeDir+"/hooks.json":
						relevant = true
					case filepath.Dir(path) == links && (filepath.Ext(path) == ".json" || strings.HasSuffix(path, ".json.failed")):
						relevant = true
					default:
						switch filepath.Ext(path) {
						case ".go", ".arb", ".eus", ".grammar", ".ebnf", ".bin":
							relevant = relevant || (len(parts) > 0 && !excluded[parts[0]])
						}
						if rel == "go.mod" || rel == "go.sum" {
							relevant = true
						}
					}
				}
				if relevant {
					notify()
				}
			}
		}
	}()
	return changes, errs, nil
}
