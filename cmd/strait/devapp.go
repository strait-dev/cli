package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/strait-dev/cli/internal/api"
	"github.com/strait-dev/cli/internal/app"
)

// The files of the app that `strait dev --detach` starts, next to dev.json in the state folder. Only the
// log is read back for people, and always through the redaction.
const (
	devAppRecordFile  = "dev-app.json"
	devAppLogFile     = "dev-app.log"
	devAppExitFile    = "dev-app.exit"
	devAppRecordVer   = 1
	devAppFileMode    = 0o600
	devAppDirMode     = 0o700
	defaultAppSettle  = 300 * time.Millisecond
	appSettlePoll     = 20 * time.Millisecond
	logFollowInterval = 200 * time.Millisecond
	logChunk          = 32 << 10

	// codeDevNoApp is the error of a command that needs the app of the stack when none was started.
	codeDevNoApp = "dev_no_app"
)

// devAppRecord is what dev-app.json holds: the process group of the app and how it was started. It holds
// no secret: the environment of the app is never written down.
type devAppRecord struct {
	Version   int       `json:"version"`
	PID       int       `json:"pid"`
	Script    string    `json:"script"`
	Command   string    `json:"command"`
	Dir       string    `json:"dir"`
	StartedAt time.Time `json:"started_at"`
	// AppURL is where the app's serve() answers, for `strait dev sync`.
	AppURL *devAppURL `json:"app_url,omitempty"`
	// Worker is an app that runs on a worker, which connects to the stack itself: it has no URL to sync.
	Worker bool `json:"worker,omitempty"`
}

// devAppStatus is the app as `dev --detach` and `dev status` report it.
type devAppStatus struct {
	Running   bool      `json:"running"`
	PID       int       `json:"pid"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	Script    string    `json:"script"`
	Command   string    `json:"command"`
	Dir       string    `json:"dir"`
	Log       string    `json:"log"`
	StartedAt time.Time `json:"started_at"`
}

// devAppFiles are the paths of the app of the stack whose state folder is dir.
type devAppFiles struct{ dir string }

func (f devAppFiles) record() string { return filepath.Join(f.dir, devAppRecordFile) }
func (f devAppFiles) log() string    { return filepath.Join(f.dir, devAppLogFile) }
func (f devAppFiles) exit() string   { return filepath.Join(f.dir, devAppExitFile) }

// read returns nil, nil when no app was started.
func (f devAppFiles) read() (*devAppRecord, error) {
	raw, err := os.ReadFile(f.record())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil //nolint:nilnil // no record is a normal answer: no app was started
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.record(), err)
	}
	var rec devAppRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.Version != devAppRecordVer {
		return nil, fmt.Errorf("read %s: not a record this CLI wrote", f.record())
	}
	return &rec, nil
}

func (f devAppFiles) write(rec devAppRecord) error {
	rec.Version = devAppRecordVer
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the app record: %w", err)
	}
	if err := os.WriteFile(f.record(), append(raw, '\n'), devAppFileMode); err != nil {
		return fmt.Errorf("write %s: %w", f.record(), err)
	}
	return nil
}

// remove deletes the record, the log and the exit file. A missing file is fine.
func (f devAppFiles) remove() error {
	var errs []error
	for _, p := range []string{f.record(), f.log(), f.exit()} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("remove the files of the app: %w", err)
	}
	return nil
}

// openLog opens the log of the app for appending, mode 0600.
func (f devAppFiles) openLog() (*os.File, error) {
	if err := os.MkdirAll(f.dir, devAppDirMode); err != nil {
		return nil, fmt.Errorf("create the state folder: %w", err)
	}
	log, err := os.OpenFile(f.log(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, devAppFileMode)
	if err != nil {
		return nil, fmt.Errorf("open the app log: %w", err)
	}
	if err := log.Chmod(devAppFileMode); err != nil && !errors.Is(err, fs.ErrPermission) {
		_ = log.Close()
		return nil, fmt.Errorf("restrict the app log: %w", err)
	}
	return log, nil
}

// start runs the script in the background and records it. It waits settle for the app to end at once (a
// package manager that is not installed does), so the answer already says so.
func (f devAppFiles) start(ctx context.Context, project app.App, script string, env []string, settle time.Duration) (devAppRecord, error) {
	log, err := f.openLog()
	if err != nil {
		return devAppRecord{}, err
	}
	defer func() { _ = log.Close() }()
	if err := os.Remove(f.exit()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return devAppRecord{}, fmt.Errorf("remove the old exit file: %w", err)
	}
	pid, err := project.Start(ctx, script, env, log, f.exit())
	if err != nil {
		return devAppRecord{}, err
	}
	rec := devAppRecord{
		PID: pid, Script: script, Command: string(project.PackageManager) + " run " + script,
		Dir: project.Dir, StartedAt: time.Now().UTC(),
	}
	if err := f.write(rec); err != nil {
		_ = app.StopGroup(ctx, pid, time.Second)
		return devAppRecord{}, err
	}
	deadline := time.Now().Add(settle)
	for app.GroupAlive(ctx, pid) && time.Now().Before(deadline) {
		time.Sleep(appSettlePoll)
	}
	return rec, nil
}

// status reads how the app is doing now.
func (f devAppFiles) status(ctx context.Context, rec devAppRecord) devAppStatus {
	st := devAppStatus{
		PID: rec.PID, Script: rec.Script, Command: rec.Command, Dir: rec.Dir, Log: f.log(), StartedAt: rec.StartedAt,
		Running: app.GroupAlive(ctx, rec.PID),
	}
	if !st.Running {
		if raw, err := os.ReadFile(f.exit()); err == nil {
			if code, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				st.ExitCode = &code
			}
		}
	}
	return st
}

// stop ends the app of the stack, if one was started, and removes its files. It reports whether there
// was an app to stop.
func (f devAppFiles) stop(ctx context.Context, grace time.Duration) (bool, error) {
	rec, err := f.read()
	if err != nil {
		return false, err
	}
	if rec == nil {
		return false, nil
	}
	if err := app.StopGroup(ctx, rec.PID, grace); err != nil {
		return true, &api.Error{
			Code: "dev_app_stop_failed", Message: "the app could not be stopped: " + err.Error(),
			Hint: "stop process group " + strconv.Itoa(rec.PID) + " yourself, then run `strait dev stop` again",
		}
	}
	return true, f.remove()
}

// copyLog writes the log at path to w. With follow it keeps reading what the app appends until ctx ends
// or the app has ended and its log is drained. Nothing is written for a log that does not exist.
func copyLog(ctx context.Context, path string, w io.Writer, follow bool, alive func() bool) error {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open the app log: %w", err)
	}
	defer func() { _ = file.Close() }()
	buf := make([]byte, logChunk)
	ended := false
	for {
		n, err := file.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
		}
		switch {
		case err == nil:
			continue
		case !errors.Is(err, io.EOF):
			return fmt.Errorf("read the app log: %w", err)
		case !follow || ended:
			return nil
		case !alive():
			// One more read: the app may have written its last lines before it ended.
			ended = true
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(logFollowInterval):
		}
	}
}

// prefixWriter puts a label before every whole line it writes to w. Two of them can share one w: each
// writes a line in one Write call, so lines of the two streams never mix.
type prefixWriter struct {
	mu      sync.Mutex
	w       io.Writer
	prefix  string
	pending []byte
}

func newPrefixWriter(w io.Writer, prefix string) *prefixWriter {
	return &prefixWriter{w: w, prefix: prefix}
}

// Write implements io.Writer.
func (p *prefixWriter) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending = append(p.pending, b...)
	for {
		i := bytes.IndexByte(p.pending, '\n')
		if i < 0 {
			break
		}
		p.emit(p.pending[:i+1])
		p.pending = p.pending[i+1:]
	}
	return len(b), nil
}

// Flush writes the last line, which may have no line break.
func (p *prefixWriter) Flush() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.pending) > 0 {
		p.emit(append(p.pending, '\n'))
		p.pending = nil
	}
}

func (p *prefixWriter) emit(line []byte) {
	_, _ = p.w.Write(append([]byte(p.prefix), line...))
}
