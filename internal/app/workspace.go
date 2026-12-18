// Package app holds what the shale commands do, separate from flag parsing and
// output, so every command can be tested without a terminal.
package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/ssimpson89/shale/internal/lock"
	"github.com/ssimpson89/shale/internal/spec"
)

// ErrNoProject is wrapped by the error Open returns when dir has no shale.yml.
var ErrNoProject = errors.New("no shale.yml")

// ErrUnknownVariant is wrapped by every error about a variant name shale.yml
// does not define.
var ErrUnknownVariant = errors.New("unknown variant")

// Workspace is an opened project: its shale.yml (parsed, and as text) and its
// shale.lock (parsed, and as text) when there is one.
type Workspace struct {
	Dir      string
	File     *spec.File
	Text     []byte // shale.yml as read, edited by shale add and shale remove
	Lock     *lock.Lock
	LockText []byte // shale.lock as read; nil when there is none
}

// Open reads dir/shale.yml and dir/shale.lock (see Read) and refuses a shale.lock
// that shale.yml rules out (see lock.Verify), so nothing downloads or builds
// from a lock that was tampered with.
func Open(dir string) (*Workspace, error) {
	ws, err := Read(dir)
	if err != nil {
		return nil, err
	}
	if err := lock.Verify(ws.File, ws.Lock); err != nil {
		return nil, err
	}
	return ws, nil
}

// Read reads dir/shale.yml and dir/shale.lock without checking one against the
// other. shale.yml is validated here and nowhere else: a file with problems is a
// *spec.ValidationError (or a *spec.ParseError) whose text gives every
// problem as shale.yml:<line>: <path>: <message>.
func Read(dir string) (*Workspace, error) {
	data, err := os.ReadFile(filepath.Join(dir, "shale.yml"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w in %s (run shale init, or shale init --from ansible-builder)", ErrNoProject, dir)
	}
	if err != nil {
		return nil, err
	}
	f, err := parseAndValidate(data)
	if err != nil {
		return nil, err
	}
	lockText, err := readIfExists(filepath.Join(dir, "shale.lock"))
	if err != nil {
		return nil, err
	}
	var l *lock.Lock
	if lockText != nil {
		if l, err = lock.Parse(filepath.Join(dir, "shale.lock"), lockText); err != nil {
			return nil, err
		}
	}
	return &Workspace{Dir: dir, File: f, Text: data, Lock: l, LockText: lockText}, nil
}

// readIfExists returns the file's bytes, or nil when it does not exist.
func readIfExists(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if b == nil && err == nil {
		b = []byte{}
	}
	return b, err
}

// write writes shale.yml and shale.lock (nil leaves a file alone), but only when
// neither changed on disk since shale read it, so an edit made meanwhile by hand
// or by another shale is never lost. shale.yml goes first; a failure writing shale.lock
// after it says so.
func (ws *Workspace) write(yml, lockText []byte) error {
	for _, f := range []struct {
		name string
		read []byte
	}{{"shale.yml", ws.Text}, {"shale.lock", ws.LockText}} {
		now, err := readIfExists(filepath.Join(ws.Dir, f.name))
		if err != nil {
			return err
		}
		if (now == nil) != (f.read == nil) || !bytes.Equal(now, f.read) {
			return fmt.Errorf("%s changed while shale was resolving; nothing written, run again", f.name)
		}
	}
	if yml != nil {
		if err := writeFileAtomic(filepath.Join(ws.Dir, "shale.yml"), yml); err != nil {
			return err
		}
		ws.Text = yml
	}
	if lockText != nil {
		if err := writeFileAtomic(filepath.Join(ws.Dir, "shale.lock"), lockText); err != nil {
			if yml != nil {
				return fmt.Errorf("shale.yml was written but shale.lock was not (run shale check --fix): %w", err)
			}
			return err
		}
		ws.LockText = lockText
	}
	return nil
}

// Exclusive takes .shale/lock for a command that writes, so two shale commands in
// one project cannot write shale.yml, shale.lock or .shale/build at once. The second
// one stops at once rather than waiting. Call the returned func to release.
func (ws *Workspace) Exclusive() (func(), error) {
	if err := ensureShaleDir(ws.Dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(ws.Dir, ".shale", "lock"), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another shale command is running in this project; nothing written, run again when it finishes")
		}
		return nil, fmt.Errorf("lock .shale/lock: %w", err)
	}
	return func() { f.Close() }, nil
}

// parseAndValidate is the one place shale.yml is validated.
func parseAndValidate(data []byte) (*spec.File, error) {
	f, err := spec.Parse(data)
	if err != nil {
		return nil, err
	}
	if fs := spec.Validate(f); len(fs) > 0 {
		return nil, &spec.ValidationError{Findings: spec.WithLines(data, fs)}
	}
	return f, nil
}

// CheckVariant is the one place that says a variant name is unknown.
func (ws *Workspace) CheckVariant(name string) error {
	names := ws.File.VariantNames()
	if !slices.Contains(names, name) {
		return fmt.Errorf("%w %q (variants: %s)", ErrUnknownVariant, name, strings.Join(names, ", "))
	}
	return nil
}
