// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TerminalTagPrefix starts the tag of every terminal a candidate opens:
// terminal:1, terminal:2 and so on. execenv's tag alphabet includes ':'.
const TerminalTagPrefix = "terminal:"

// MaxTerminalOpens bounds how many terminals one machine opens over its
// life. Tags are never reused on a machine, so a terminal's input offsets,
// and the input evidence numbered by them, belong to exactly one process.
//
// Finished terminals stay on the machine, which keeps at most
// execenv.MaxRetainedProcesses (64) processes. The rest leaves room for the
// assistant: at most three of its processes run at once, and finished ones
// wait for release.
const MaxTerminalOpens = 56

// DefaultTerminalWindow is a new terminal's size when the client names none.
var DefaultTerminalWindow = Window{Cols: 80, Rows: 24}

// The refusals of the terminal use cases.
var (
	// ErrTerminalLimit means the candidate has as many terminals open as the
	// policy allows, or the machine opened as many as it may.
	ErrTerminalLimit = errors.New("the terminal limit is reached")
	// ErrTerminalNotFound means no terminal has that tag on the current
	// machine.
	ErrTerminalNotFound = errors.New("no such terminal")
	// ErrTerminalExited means the terminal has exited.
	ErrTerminalExited = errors.New("the terminal has exited")
	// ErrTerminalNotAuthor means the caller is not the terminal's author and
	// may only read it.
	ErrTerminalNotAuthor = errors.New("only the terminal's author writes to it")
	// ErrTerminalEnded means the machine the terminal ran on has ended or been
	// replaced; nothing more comes from it.
	ErrTerminalEnded = errors.New("the terminal's machine has ended")
)

// InputAheadError refuses input written past what the terminal has taken.
// Input is where the terminal's input stands.
type InputAheadError struct{ Input uint64 }

func (e *InputAheadError) Error() string {
	return "terminal input offset is past the terminal's input at " + strconv.FormatUint(e.Input, 10)
}

// IsTerminalTag reports whether tag names a terminal a candidate opened.
func IsTerminalTag(tag model.AttemptEnvironmentProcessTag) bool {
	_, ok := terminalNumber(tag)
	return ok
}

func terminalNumber(tag model.AttemptEnvironmentProcessTag) (int, bool) {
	digits, ok := strings.CutPrefix(string(tag), TerminalTagPrefix)
	if !ok || digits == "" || digits[0] == '0' {
		return 0, false
	}
	number, err := strconv.Atoi(digits)
	if err != nil || number < 1 || number > MaxTerminalOpens || strconv.Itoa(number) != digits {
		return 0, false
	}
	return number, true
}

// TerminalTag is the tag of the terminal numbered n.
func TerminalTag(n int) model.AttemptEnvironmentProcessTag {
	return model.AttemptEnvironmentProcessTag(TerminalTagPrefix + strconv.Itoa(n))
}

// Terminal describes one terminal on the environment's current machine.
// Output is how many bytes it has written and Input how many it has taken.
type Terminal struct {
	Tag        model.AttemptEnvironmentProcessTag
	Running    bool
	Started    time.Time
	ExitCode   int
	ExitSignal int
	Output     uint64
	Input      uint64
}

func terminalOf(info ProcessInfo) Terminal {
	terminal := Terminal{Tag: info.Tag, Running: info.Running, Started: info.Started,
		Output: info.Output[ProcessStreamPTY], Input: info.Input}
	if info.Exit != nil {
		terminal.ExitCode, terminal.ExitSignal = info.Exit.Code, info.Exit.SignalNumber()
	}
	return terminal
}

// TerminalsDependencies configures NewTerminals. Access and Evidence are required.
type TerminalsDependencies struct {
	Access *Access
	// Evidence stores recorded terminal input.
	Evidence store.ExamAttemptWorkspaceStore
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// Report receives failures a terminal survives, such as input that
	// could not be recorded. Nil drops them.
	Report func(attemptID model.ExamAttemptID, err error)
	// InputFlush and InputChunkBytes bound one input record: what arrived
	// within InputFlush, up to InputChunkBytes. Zero takes the defaults.
	InputFlush      time.Duration
	InputChunkBytes int
}

// The input recording's default bounds.
const (
	DefaultInputFlush      = time.Second
	DefaultInputChunkBytes = 16 << 10
)

// Terminals serves candidates' terminals from any node. It holds no lease:
// it reaches the machine the environment row names itself and writes under
// the row's current control fence. Terminal bytes never travel over cluster
// peer delivery. A nil Terminals means the installation runs no execution
// environments.
type Terminals struct {
	deps TerminalsDependencies
}

// NewTerminals returns Terminals, defaulting Now and the input bounds.
func NewTerminals(deps TerminalsDependencies) (*Terminals, error) {
	if deps.Access == nil || deps.Evidence == nil {
		return nil, errors.New("terminals require environment access and evidence storage")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.InputFlush <= 0 {
		deps.InputFlush = DefaultInputFlush
	}
	if deps.InputChunkBytes <= 0 {
		deps.InputChunkBytes = DefaultInputChunkBytes
	}
	return &Terminals{deps: deps}, nil
}

func terminalError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrMachineNotFound):
		return ErrTerminalNotFound
	case errors.Is(err, ErrProcessExited):
		return ErrTerminalExited
	case errors.Is(err, ErrMachineRevoked), errors.Is(err, ErrMachineLost):
		return ErrTerminalEnded
	case errors.Is(err, ErrMachineFrozen), errors.Is(err, ErrHostUnavailable):
		return fmt.Errorf("%w: %w", ErrEnvironmentNotRunning, err)
	}
	return err
}

// terminals lists a machine's candidate terminals in tag order.
func terminals(ctx context.Context, machine Machine) ([]ProcessInfo, error) {
	processes, err := machine.ListProcesses(ctx)
	if err != nil {
		return nil, terminalError(err)
	}
	var result []ProcessInfo
	for _, info := range processes {
		if IsTerminalTag(info.Tag) {
			result = append(result, info)
		}
	}
	slices.SortFunc(result, func(a, b ProcessInfo) int {
		left, _ := terminalNumber(a.Tag)
		right, _ := terminalNumber(b.Tag)
		return cmp.Compare(left, right)
	})
	return result, nil
}

// open starts a terminal running the image's login shell and answers with
// its tag: the number after the highest the machine has opened. It refuses
// once the candidate has the policy's number of terminals running, and when
// the environment is not running.
func (t *Terminals) open(ctx context.Context, candidate CandidateAttempt, window Window) (Terminal, error) {
	if window == (Window{}) {
		window = DefaultTerminalWindow
	}
	if !window.Valid() {
		return Terminal{}, errors.New("the terminal window is out of bounds")
	}
	at, err := t.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return Terminal{}, err
	}
	for range 4 {
		open, err := terminals(ctx, at.machine)
		if err != nil {
			return Terminal{}, err
		}
		running, highest := 0, 0
		for _, info := range open {
			if info.Running {
				running++
			}
			number, _ := terminalNumber(info.Tag)
			highest = max(highest, number)
		}
		if running >= at.row.Terminals || highest >= MaxTerminalOpens {
			return Terminal{}, ErrTerminalLimit
		}
		var started ProcessInfo
		err = t.deps.Access.fenced(ctx, &at, func(fence Fence) error {
			var startErr error
			started, startErr = at.machine.StartProcess(ctx, fence, ProcessSpec{Tag: TerminalTag(highest + 1),
				Streams: ProcessStreamsPTY, PTY: &window})
			return startErr
		})
		switch {
		case err == nil:
			return terminalOf(started), nil
		case errors.Is(err, ErrMachineConflict):
			// Another request took the tag: count again.
			continue
		case errors.Is(err, ErrMachineBusy):
			return Terminal{}, ErrTerminalLimit
		default:
			return Terminal{}, terminalError(err)
		}
	}
	return Terminal{}, ErrTerminalLimit
}

// TerminalList is the candidate's terminals on the current machine, running
// or exited, in tag order, and how many may run at once.
type TerminalList struct {
	Terminals []Terminal
	Limit     int
}

func (t *Terminals) list(ctx context.Context, candidate CandidateAttempt) (TerminalList, error) {
	at, err := t.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return TerminalList{}, err
	}
	open, err := terminals(ctx, at.machine)
	if err != nil {
		return TerminalList{}, err
	}
	result := TerminalList{Terminals: make([]Terminal, len(open)), Limit: at.row.Terminals}
	for index, info := range open {
		result.Terminals[index] = terminalOf(info)
	}
	return result, nil
}

// signal sends a terminal a signal; a candidate may only interrupt.
func (t *Terminals) signal(
	ctx context.Context,
	candidate CandidateAttempt,
	tag model.AttemptEnvironmentProcessTag,
	signal ProcessSignal,
) error {
	if !IsTerminalTag(tag) {
		return ErrTerminalNotFound
	}
	if signal != SignalInterrupt {
		return ErrTerminalNotAuthor
	}
	at, err := t.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return err
	}
	return terminalError(t.deps.Access.fenced(ctx, &at, func(fence Fence) error {
		return at.machine.SignalProcess(ctx, fence, tag, signal)
	}))
}

// attach opens a session on one terminal, and answers with the terminal as
// it found it. Any number of sessions may read a terminal; an author's
// sessions also write to it, resize it and record what they write. The
// caller closes the session.
func (t *Terminals) attach(
	ctx context.Context,
	candidate CandidateAttempt,
	tag model.AttemptEnvironmentProcessTag,
	author bool,
) (*terminalSession, ProcessInfo, error) {
	if !IsTerminalTag(tag) {
		return nil, ProcessInfo{}, ErrTerminalNotFound
	}
	at, err := t.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return nil, ProcessInfo{}, err
	}
	open, err := terminals(ctx, at.machine)
	if err != nil {
		return nil, ProcessInfo{}, err
	}
	index := slices.IndexFunc(open, func(info ProcessInfo) bool { return info.Tag == tag })
	if index < 0 {
		return nil, ProcessInfo{}, ErrTerminalNotFound
	}
	session := &terminalSession{terminals: t, at: at, tag: tag, author: author}
	if author && at.row.RecordInput {
		session.recorder = newInputRecorder(t, at.row.AttemptID, at.row.Incarnation, tag, open[index].Input)
	}
	return session, open[index], nil
}

// TerminalScreen is a terminal's screen as text, for a reader that draws
// nothing: each row trimmed of trailing blanks, the window it fills, and
// whether the terminal still runs. Exit is nil while it runs.
type TerminalScreen struct {
	Text    []string
	Cols    uint16
	Rows    uint16
	Running bool
	Exit    *ProcessExit
}

// view reads a terminal's screen through a session that is not its
// author's, so nothing it does can type, resize, signal or record.
func (t *Terminals) view(
	ctx context.Context,
	candidate CandidateAttempt,
	tag model.AttemptEnvironmentProcessTag,
) (TerminalScreen, error) {
	session, info, err := t.attach(ctx, candidate, tag, false)
	if err != nil {
		return TerminalScreen{}, err
	}
	defer session.Close(ctx)
	screen, err := session.Screen(ctx)
	if err != nil {
		return TerminalScreen{}, err
	}
	// The state is the one attach found, read before the screen: a terminal
	// that exits in between shows its last screen and is reported running.
	return TerminalScreen{Text: screen.Text, Cols: screen.Window.Cols, Rows: screen.Window.Rows,
		Running: info.Running, Exit: info.Exit}, nil
}

// terminalSession is one attachment to one terminal on the machine the
// environment row named when it was opened, by the candidate whose access
// opened it.
type terminalSession struct {
	terminals *Terminals
	at        reached
	tag       model.AttemptEnvironmentProcessTag
	author    bool
	recorder  *inputRecorder
	// inv and access are the candidate's, rechecked by Check.
	inv    invocation.Invocation
	access CandidateAccess
	// verifiedAt is when Check last passed, in Unix nanoseconds; zero after
	// a failed check.
	verifiedAt atomic.Int64
}

// terminalInputRecheck bounds how long input keeps reaching the machine
// after candidate access ends. A full check reads the database, so it runs
// at most this often instead of on every keystroke.
const terminalInputRecheck = time.Second

// recheck runs Check unless one passed within terminalInputRecheck.
func (s *terminalSession) recheck(ctx context.Context) error {
	now := s.terminals.deps.Now()
	if last := s.verifiedAt.Load(); last != 0 {
		if elapsed := now.Sub(time.Unix(0, last)); elapsed >= 0 && elapsed < terminalInputRecheck {
			return nil
		}
	}
	return s.Check(ctx)
}

// Output reads the terminal's output from offset, replaying what its
// history still holds.
func (s *terminalSession) Output(ctx context.Context, from uint64) (ProcessAttachment, error) {
	attachment, err := s.at.machine.AttachProcess(ctx, s.tag, from)
	if err != nil {
		return nil, terminalError(err)
	}
	return terminalOutput{attachment: attachment}, nil
}

// terminalOutput is a terminal's output, reporting a machine that ended as
// ErrTerminalEnded.
type terminalOutput struct{ attachment ProcessAttachment }

func (a terminalOutput) Next(ctx context.Context) (ProcessOutput, error) {
	output, err := a.attachment.Next(ctx)
	if err != nil && (errors.Is(err, ErrMachineRevoked) || errors.Is(err, ErrMachineLost)) {
		return output, ErrTerminalEnded
	}
	return output, err
}

func (a terminalOutput) Close() error { return a.attachment.Close() }

// Screen is the terminal's screen now, for a client with no screen of its
// own: it draws Data, then reads output from Offset.
func (s *terminalSession) Screen(ctx context.Context) (Screen, error) {
	screen, err := s.at.machine.Screen(ctx, s.tag)
	return screen, terminalError(err)
}

// Write writes input at offset and returns the terminal's input offset
// after it. Bytes the terminal already took are dropped, so a resend after
// a lost connection types nothing twice; an offset past its input is an
// InputAheadError. When the policy records input, exactly the bytes the
// terminal took from this write are recorded, even when the write then
// failed: bytes another session typed first are that session's record.
func (s *terminalSession) Write(ctx context.Context, offset uint64, data []byte) (uint64, error) {
	if !s.author {
		return 0, ErrTerminalNotAuthor
	}
	if err := s.recheck(ctx); err != nil {
		return 0, err
	}
	var written InputWrite
	at := s.at
	err := s.terminals.deps.Access.fenced(ctx, &at, func(fence Fence) error {
		var writeErr error
		written, writeErr = at.machine.WriteInput(ctx, fence, s.tag, offset, data)
		return writeErr
	})
	if accepted, ok := written.Accepted(offset, data); !ok {
		return 0, fmt.Errorf("the execution host reported input [%d, %d) outside a write of %d bytes at %d",
			written.From, written.To, len(data), offset)
	} else if len(accepted) > 0 && s.recorder != nil {
		s.recorder.input(written.From, accepted)
	}
	if errors.Is(err, ErrMachineConflict) {
		// The fence is the row's, so the offset is past the input.
		input, inputErr := s.input(ctx)
		if inputErr != nil {
			return 0, inputErr
		}
		if offset > input {
			return input, &InputAheadError{Input: input}
		}
		return input, ErrEnvironmentNotRunning
	}
	if err != nil {
		return written.To, terminalError(err)
	}
	return written.To, nil
}

func (s *terminalSession) input(ctx context.Context) (uint64, error) {
	open, err := terminals(ctx, s.at.machine)
	if err != nil {
		return 0, err
	}
	for _, info := range open {
		if info.Tag == s.tag {
			return info.Input, nil
		}
	}
	return 0, ErrTerminalNotFound
}

// Resize changes the terminal's window. It is recorded with the input.
func (s *terminalSession) Resize(ctx context.Context, window Window) error {
	if !s.author {
		return ErrTerminalNotAuthor
	}
	if !window.Valid() {
		return errors.New("the terminal window is out of bounds")
	}
	if err := s.recheck(ctx); err != nil {
		return err
	}
	at := s.at
	err := s.terminals.deps.Access.fenced(ctx, &at, func(fence Fence) error {
		return at.machine.Resize(ctx, fence, s.tag, window)
	})
	if err != nil {
		return terminalError(err)
	}
	if s.recorder != nil {
		s.recorder.resize(window)
	}
	return nil
}

// ended rereads the environment row and reports ErrTerminalEnded once the
// machine the session is attached to is no longer the running one.
func (s *terminalSession) ended(ctx context.Context) error {
	row, err := s.terminals.deps.Access.environment(ctx, s.at.row.AttemptID)
	if err != nil {
		return err
	}
	if row.Desired == model.AttemptEnvironmentDesiredEnded || row.State == model.AttemptEnvironmentEnded ||
		row.Incarnation != s.at.row.Incarnation || row.GrantID != s.at.row.GrantID || row.Epoch != s.at.row.Epoch {
		return ErrTerminalEnded
	}
	return nil
}

// Close stores the input the session recorded and not yet stored.
func (s *terminalSession) Close(ctx context.Context) {
	if s.recorder != nil {
		s.recorder.close(ctx)
	}
}
