package stdio

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/odvcencio/eusocia"
	"github.com/odvcencio/eusocia/internal/stepenv"
)

const maxIdleSessionsPerKey = 4

type sessionPoolKey struct {
	command string
	args    string
	sha256  string
	dir     string
	envHash string
}

type sessionFileInfo struct {
	info    os.FileInfo
	size    int64
	modTime int64
	digest  string
}

type preparedSession struct {
	release func()
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  *bufio.Reader
}

type SessionPool struct {
	mu       sync.Mutex
	closed   bool
	idle     map[sessionPoolKey][]*preparedSession
	verified map[string]sessionFileInfo
}

func NewSessionPool() *SessionPool {
	return &SessionPool{
		idle:     make(map[sessionPoolKey][]*preparedSession),
		verified: make(map[string]sessionFileInfo),
	}
}

// VerifiedCommand resolves the executable and checks its pin without starting
// the adapter. Cache lookup and invocation must use the same executable.
func (p *SessionPool) VerifiedCommand(entry eusocia.AdapterLockEntry) (string, error) {
	resolved, err := resolveSessionCommand(entry.Command)
	if err != nil {
		return "", fmt.Errorf("eusocia stdio: resolve adapter %q: %w", adapterDisplayName(entry), err)
	}
	if err := p.verifyEntry(entry, resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

func (p *SessionPool) Run(
	ctx context.Context,
	entry eusocia.AdapterLockEntry,
	dir string,
	env []string,
	req eusocia.AdapterInvokeRequest,
	onEvent func(eusocia.AdapterEvent),
	stderr io.Writer,
) (eusocia.AdapterResult, eusocia.StepDiagnostic, error) {
	var diagnostic eusocia.StepDiagnostic
	if ctx == nil {
		ctx = context.Background()
	}

	runCtx := ctx
	cancel := func() {}
	if req.TimeoutMS > 0 {
		runCtx, cancel = context.WithTimeout(ctx, time.Duration(req.TimeoutMS)*time.Millisecond)
	}
	defer cancel()

	if err := runCtx.Err(); err != nil {
		return eusocia.AdapterResult{}, diagnostic, fmt.Errorf("eusocia stdio: adapter %q: %w", adapterDisplayName(entry), err)
	}

	resolved, err := p.VerifiedCommand(entry)
	if err != nil {
		return eusocia.AdapterResult{}, diagnostic, err
	}

	key := sessionPoolKey{
		command: resolved,
		args:    strings.Join(entry.Args, "\x00"),
		sha256:  normalizeSHA256(entry.SHA256),
		dir:     dir,
		envHash: hashEnvironment(env),
	}

	session := p.takeIdle(key)
	if session == nil {
		if stderr == nil {
			stderr = io.Discard
		}
		session, err = startPreparedSession(runCtx, resolved, entry.Args, dir, env, stderr)
		if err != nil {
			if runCtx.Err() != nil {
				return eusocia.AdapterResult{}, diagnostic, fmt.Errorf("eusocia stdio: adapter %q: %w", adapterDisplayName(entry), runCtx.Err())
			}
			return eusocia.AdapterResult{}, diagnostic, fmt.Errorf("eusocia stdio: start adapter %q: %w", adapterDisplayName(entry), err)
		}
	}

	stopWatch := watchSession(runCtx, session)
	result, runErr := invokeSession(runCtx, session, req, onEvent)
	stopWatch()

	if runCtx.Err() != nil {
		discardSession(session)
		return eusocia.AdapterResult{}, diagnostic, fmt.Errorf("eusocia stdio: adapter %q: %w", adapterDisplayName(entry), runCtx.Err())
	}
	if runErr != nil {
		discardSession(session)
		return eusocia.AdapterResult{}, diagnostic, fmt.Errorf("eusocia stdio: adapter %q: %w", adapterDisplayName(entry), runErr)
	}

	if result.Status != "ok" && result.Status != "domain_failed" {
		discardSession(session)
		return result, diagnostic, fmt.Errorf("eusocia stdio: adapter %q: unexpected result status %q", adapterDisplayName(entry), result.Status)
	}

	p.putIdle(key, session)
	return result, diagnostic, nil
}

func (p *SessionPool) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	var sessions []*preparedSession
	for key, list := range p.idle {
		sessions = append(sessions, list...)
		delete(p.idle, key)
	}
	p.mu.Unlock()

	for _, session := range sessions {
		closeIdleSession(session)
	}
}

func (p *SessionPool) verifyEntry(entry eusocia.AdapterLockEntry, resolved string) error {
	info, err := os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("eusocia stdio: verify adapter %q (%s): %w", adapterDisplayName(entry), resolved, err)
	}
	expected := normalizeSHA256(entry.SHA256)

	p.mu.Lock()
	defer p.mu.Unlock()

	cached, ok := p.verified[resolved]
	if ok &&
		cached.size == info.Size() &&
		cached.modTime == info.ModTime().UnixNano() &&
		os.SameFile(cached.info, info) &&
		cached.digest == expected {
		return nil
	}

	pinned := entry
	pinned.Command = resolved
	if err := VerifyEntrySHA256(pinned); err != nil {
		return err
	}
	info, err = os.Stat(resolved)
	if err != nil {
		return fmt.Errorf("eusocia stdio: stat verified adapter %q: %w", adapterDisplayName(entry), err)
	}
	p.verified[resolved] = sessionFileInfo{
		info:    info,
		size:    info.Size(),
		modTime: info.ModTime().UnixNano(),
		digest:  expected,
	}
	return nil
}

func (p *SessionPool) takeIdle(key sessionPoolKey) *preparedSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	list := p.idle[key]
	if len(list) == 0 {
		return nil
	}
	session := list[len(list)-1]
	if len(list) == 1 {
		delete(p.idle, key)
	} else {
		p.idle[key] = list[:len(list)-1]
	}
	return session
}

func (p *SessionPool) putIdle(key sessionPoolKey, session *preparedSession) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		closeIdleSession(session)
		return
	}
	if len(p.idle[key]) >= maxIdleSessionsPerKey {
		p.mu.Unlock()
		closeIdleSession(session)
		return
	}
	p.idle[key] = append(p.idle[key], session)
	p.mu.Unlock()
}

func resolveSessionCommand(command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", fmt.Errorf("empty command")
	}
	resolved := command
	if !strings.ContainsRune(command, os.PathSeparator) {
		path, err := exec.LookPath(command)
		if err != nil {
			return "", err
		}
		resolved = path
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	return absolute, nil
}

func hashEnvironment(env []string) string {
	h := sha256.New()
	for _, value := range env {
		_, _ = io.WriteString(h, value)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func startPreparedSession(
	ctx context.Context,
	command string,
	args []string,
	dir string,
	env []string,
	stderr io.Writer,
) (*preparedSession, error) {
	cmd := exec.Command(command, args...)
	cmd.Dir = dir
	cmd.Env = append(stepenv.Inherited(), env...)
	cmd.Stderr = stderr
	release, err := stepenv.TrackWorker(cmd)
	if err != nil {
		return nil, fmt.Errorf("track adapter: %w", err)
	}
	started := false
	defer func() {
		if !started {
			release()
		}
	}()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}

	started = true
	session := &preparedSession{
		release: release,
		cmd:     cmd,
		stdin:   stdin,
		stdout:  bufio.NewReader(stdout),
	}
	stopWatch := watchSession(ctx, session)
	err = writeEnvelope(session, eusocia.MessageEnvelope{
		Type:    "prepare",
		Prepare: &eusocia.AdapterPrepareRequest{Version: eusocia.AdapterVersion},
	})
	if err == nil {
		var line []byte
		line, err = readLine(session.stdout)
		if err == nil {
			var envelope eusocia.MessageEnvelope
			envelope, err = decodeEnvelope(line)
			if err == nil {
				var response eusocia.AdapterPrepareResponse
				response, err = extractPrepareResponse(envelope, line)
				if err == nil && !response.Ready {
					if response.Error != "" {
						err = fmt.Errorf("prepare failed: %s", response.Error)
					} else {
						err = fmt.Errorf("adapter is not ready")
					}
				}
			}
		}
	}
	stopWatch()
	if ctx.Err() != nil {
		discardSession(session)
		return nil, ctx.Err()
	}
	if err != nil {
		discardSession(session)
		return nil, err
	}
	return session, nil
}

func invokeSession(
	ctx context.Context,
	session *preparedSession,
	req eusocia.AdapterInvokeRequest,
	onEvent func(eusocia.AdapterEvent),
) (eusocia.AdapterResult, error) {
	if err := ctx.Err(); err != nil {
		return eusocia.AdapterResult{}, err
	}
	if err := writeEnvelope(session, eusocia.MessageEnvelope{
		Type:   "invoke",
		Invoke: &req,
	}); err != nil {
		return eusocia.AdapterResult{}, fmt.Errorf("write invoke: %w", err)
	}

	for {
		if err := ctx.Err(); err != nil {
			return eusocia.AdapterResult{}, err
		}
		line, err := readLine(session.stdout)
		if err != nil {
			return eusocia.AdapterResult{}, fmt.Errorf("read adapter response: %w", err)
		}
		envelope, err := decodeEnvelope(line)
		if err != nil {
			return eusocia.AdapterResult{}, fmt.Errorf("decode adapter response: %w", err)
		}
		switch envelopeType(envelope) {
		case "event":
			event, err := extractEvent(envelope)
			if err != nil {
				return eusocia.AdapterResult{}, fmt.Errorf("decode adapter event: %w", err)
			}
			if onEvent != nil {
				onEvent(event)
			}
		case "result":
			result, err := extractResult(envelope)
			if err != nil {
				return eusocia.AdapterResult{}, fmt.Errorf("decode adapter result: %w", err)
			}
			return result, nil
		case "infra_error":
			if envelope.Error != "" {
				return eusocia.AdapterResult{}, fmt.Errorf("adapter infrastructure error: %s", envelope.Error)
			}
			return eusocia.AdapterResult{}, fmt.Errorf("adapter infrastructure error")
		default:
			return eusocia.AdapterResult{}, fmt.Errorf("unexpected adapter message type %q", envelopeType(envelope))
		}
	}
}

func writeEnvelope(session *preparedSession, envelope eusocia.MessageEnvelope) error {
	data, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	for len(data) > 0 {
		n, err := session.stdin.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func watchSession(ctx context.Context, session *preparedSession) func() {
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			_ = session.cmd.Process.Kill()
		case <-done:
		}
	}()
	return func() {
		close(done)
		<-exited
	}
}

func discardSession(session *preparedSession) {
	if session == nil {
		return
	}
	defer session.release()
	_ = session.stdin.Close()
	if session.cmd != nil && session.cmd.Process != nil {
		_ = session.cmd.Process.Kill()
		_ = session.cmd.Wait()
	}
}

func closeIdleSession(session *preparedSession) {
	if session == nil {
		return
	}
	defer session.release()
	_ = session.stdin.Close()
	if session.cmd == nil || session.cmd.Process == nil {
		return
	}
	waited := make(chan struct{})
	go func() {
		_ = session.cmd.Wait()
		close(waited)
	}()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-waited:
	case <-timer.C:
		_ = session.cmd.Process.Kill()
		<-waited
	}
}
