package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/adapter/stdio"
)

type adapterLockDocument struct {
	Version  string              `json:"version"`
	Adapters []adapterLockRecord `json:"adapters"`
}

type adapterLockRecord struct {
	Name    string   `json:"name"`
	Dialect string   `json:"dialect"`
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	SHA256  string   `json:"sha256"`
	Sandbox string   `json:"sandbox,omitempty"`
	Schema  string   `json:"schema,omitempty"`
}

func discoverAdapters(workDir, recipeFile, explicitLock string, explicitSchemas []string) (lockPath string, schemas []string) {
	if explicitLock != "" {
		lockPath = explicitLock
	} else {
		candidates := []string{
			filepath.Join(workDir, "eusocia.adapters.lock"),
			filepath.Join(filepath.Dir(recipeFile), "eusocia.adapters.lock"),
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				lockPath = candidate
				break
			}
		}
	}

	seen := make(map[string]bool)
	appendSchema := func(path string) {
		if path == "" {
			return
		}
		path = filepath.Clean(path)
		if !seen[path] {
			seen[path] = true
			schemas = append(schemas, path)
		}
	}
	for _, schema := range explicitSchemas {
		appendSchema(schema)
	}

	if lockPath != "" {
		// Loading through stdio validates the lockfile using the adapter package's
		// normal parser. Schema fields are read separately for compatibility with
		// lockfile versions whose Go entry type does not expose that field.
		if _, err := stdio.LoadLockfile(lockPath); err == nil {
			if data, readErr := os.ReadFile(lockPath); readErr == nil {
				var document adapterLockDocument
				if json.Unmarshal(data, &document) == nil {
					for _, entry := range document.Adapters {
						if entry.Schema != "" {
							schema := entry.Schema
							if !filepath.IsAbs(schema) {
								schema = filepath.Join(filepath.Dir(lockPath), schema)
							}
							appendSchema(schema)
						}
					}
				}
			}
		}
	}

	if matches, err := filepath.Glob(filepath.Join(workDir, ".eusocia", "adapters", "*.schema.json")); err == nil {
		sort.Strings(matches)
		for _, match := range matches {
			appendSchema(match)
		}
	}
	return lockPath, schemas
}

func cmdAdaptersList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("adapters list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lockPath := fs.String("lock", "eusocia.adapters.lock", "adapter lockfile")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: eusocia adapters list [--lock FILE] [FILE]")
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "eusocia adapters list: expected at most one lockfile")
		return exitUsage
	}
	if fs.NArg() == 1 {
		*lockPath = fs.Arg(0)
	}

	lockfile, err := stdio.LoadLockfile(*lockPath)
	if err != nil {
		fmt.Fprintf(stderr, "eusocia adapters list: %v\n", err)
		return exitError
	}
	data, err := os.ReadFile(*lockPath)
	if err != nil {
		fmt.Fprintf(stderr, "eusocia adapters list: %v\n", err)
		return exitError
	}
	var document adapterLockDocument
	if err := json.Unmarshal(data, &document); err != nil {
		fmt.Fprintf(stderr, "eusocia adapters list: %v\n", err)
		return exitError
	}

	// Use the standard parser's entries for the fields it owns, while reading
	// schema from the JSON document so older entry types remain supported.
	fmt.Fprintln(stdout, "name\tdialect\tcommand\targs\tschema\tsha256")
	for i, entry := range lockfile.Adapters {
		var schema string
		if i < len(document.Adapters) {
			schema = document.Adapters[i].Schema
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%s\n",
			entry.Name, entry.Dialect, entry.Command, strings.Join(entry.Args, " "),
			schema, entry.SHA256)
	}
	return exitOK
}

func cmdAdaptersPin(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("adapters pin", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dialect := fs.String("dialect", "", "adapter dialect")
	command := fs.String("command", "", "adapter executable")
	name := fs.String("name", "", "adapter name")
	schema := fs.String("schema", "", "adapter schema path")
	out := fs.String("out", "eusocia.adapters.lock", "output lockfile")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: eusocia adapters pin --command COMMAND [--dialect DIALECT] [--name NAME] [--schema FILE] [--out FILE] [-- ARGS...]")
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *command == "" {
		if fs.NArg() == 0 {
			fmt.Fprintln(stderr, "eusocia adapters pin: --command is required")
			return exitUsage
		}
		*command = fs.Arg(0)
		args = fs.Args()[1:]
	} else {
		args = fs.Args()
	}
	if *name == "" {
		*name = filepath.Base(*command)
	}

	resolved, err := exec.LookPath(*command)
	if err != nil {
		fmt.Fprintf(stderr, "eusocia adapters pin: cannot find command %q: %v\n", *command, err)
		return exitError
	}
	hash, err := hashExecutable(resolved)
	if err != nil {
		fmt.Fprintf(stderr, "eusocia adapters pin: %v\n", err)
		return exitError
	}

	entry := adapterLockRecord{
		Name:    *name,
		Dialect: *dialect,
		Command: *command,
		Args:    append([]string(nil), args...),
		SHA256:  hash,
		Schema:  *schema,
	}

	document := adapterLockDocument{}
	if data, readErr := os.ReadFile(*out); readErr == nil {
		if err := json.Unmarshal(data, &document); err != nil {
			fmt.Fprintf(stderr, "eusocia adapters pin: cannot read lockfile: %v\n", err)
			return exitError
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		fmt.Fprintf(stderr, "eusocia adapters pin: %v\n", readErr)
		return exitError
	}
	replaced := false
	for i, existing := range document.Adapters {
		if existing.Name == entry.Name {
			document.Adapters[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		document.Adapters = append(document.Adapters, entry)
	}
	if err := writeAdapterLockAtomic(*out, document); err != nil {
		fmt.Fprintf(stderr, "eusocia adapters pin: %v\n", err)
		return exitError
	}

	fmt.Fprintf(stdout, "pinned: %s\tdialect=%s\tcommand=%s\targs=%s\tschema=%s\tsha256=%s\n",
		entry.Name, entry.Dialect, entry.Command, strings.Join(entry.Args, " "),
		entry.Schema, entry.SHA256)
	return exitOK
}

func cmdAdaptersDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("adapters doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	lockPath := fs.String("lock", "eusocia.adapters.lock", "adapter lockfile")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: eusocia adapters doctor [--lock FILE] [FILE]")
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, "eusocia adapters doctor: expected at most one lockfile")
		return exitUsage
	}
	if fs.NArg() == 1 {
		*lockPath = fs.Arg(0)
	}

	lockfile, err := stdio.LoadLockfile(*lockPath)
	if err != nil {
		fmt.Fprintf(stderr, "eusocia adapters doctor: %v\n", err)
		return exitError
	}
	failed := false
	for _, entry := range lockfile.Adapters {
		name := adapterDisplayName(entry)
		if err := stdio.VerifyEntrySHA256(entry); err != nil {
			failed = true
			fmt.Fprintf(stderr, "eusocia adapters doctor: %s: SHA-256 verification failed: %v\n", name, err)
		} else {
			fmt.Fprintf(stdout, "ok: %s SHA-256\n", name)
		}

		runtimeVersion, err := adapterPrepareHandshake(entry)
		if err != nil {
			failed = true
			fmt.Fprintf(stderr, "eusocia adapters doctor: %s: prepare handshake failed: %v\n", name, err)
			continue
		}
		fmt.Fprintf(stdout, "ok: %s prepare runtime_version=%s\n", name, runtimeVersion)
	}
	if failed {
		return exitError
	}
	if len(lockfile.Adapters) == 0 {
		fmt.Fprintln(stdout, "ok: no adapters to check")
	} else {
		fmt.Fprintf(stdout, "all %d adapter(s) ready\n", len(lockfile.Adapters))
	}
	return exitOK
}

func hashExecutable(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func writeAdapterLockAtomic(path string, document adapterLockDocument) error {
	if document.Version == "" {
		document.Version = eusocia.AdapterVersion
	}
	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".eusocia-adapters-lock-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func adapterPrepareHandshake(entry eusocia.AdapterLockEntry) (string, error) {
	command, err := exec.LookPath(entry.Command)
	if err != nil {
		return "", fmt.Errorf("find command %q: %w", entry.Command, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, command, entry.Args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	request, _ := json.Marshal(eusocia.MessageEnvelope{
		Type:    eusocia.AdapterMessagePrepare,
		Prepare: &eusocia.AdapterPrepareRequest{Version: eusocia.AdapterVersion},
	})
	if _, err := stdin.Write(append(request, '\n')); err != nil {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", fmt.Errorf("write prepare request: %w", err)
	}

	line, readErr := bufio.NewReader(stdout).ReadBytes('\n')
	_ = stdin.Close()
	if readErr != nil && len(line) == 0 {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if ctx.Err() != nil {
			return "", fmt.Errorf("timed out waiting for prepare response")
		}
		if stderr.Len() > 0 {
			return "", fmt.Errorf("read prepare response: %w (stderr: %s)", readErr, strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("read prepare response: %w", readErr)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	var response struct {
		Type           string          `json:"type"`
		Ready          *bool           `json:"ready"`
		RuntimeVersion string          `json:"runtime_version"`
		Error          string          `json:"error"`
		Payload        json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(line), &response); err != nil {
		return "", fmt.Errorf("invalid prepare response: %w", err)
	}
	ready := false
	if response.Ready != nil {
		ready = *response.Ready
	}
	if len(response.Payload) > 0 {
		var payload eusocia.AdapterPrepareResponse
		if err := json.Unmarshal(response.Payload, &payload); err == nil {
			if response.Ready == nil {
				ready = payload.Ready
			}
			if response.RuntimeVersion == "" {
				response.RuntimeVersion = payload.RuntimeVersion
			}
			if response.Error == "" {
				response.Error = payload.Error
			}
		}
	}
	switch strings.ToLower(response.Type) {
	case "prepare", "ready", "prepared":
		if strings.ToLower(response.Type) == "prepare" && !ready {
			if response.Error != "" {
				return "", fmt.Errorf("prepare reported not ready: %s", response.Error)
			}
			return "", fmt.Errorf("adapter did not report readiness (ready=false)")
		}
	default:
		return "", fmt.Errorf("adapter did not report readiness (response type %q)", response.Type)
	}
	if response.RuntimeVersion == "" {
		return "", fmt.Errorf("prepare response omitted runtime_version")
	}
	return response.RuntimeVersion, nil
}
