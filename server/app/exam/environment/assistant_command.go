// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package environment

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
)

// AssistantTagPrefix starts the tag of every process the assistant runs. The
// assistant never types into a candidate's terminal: its commands run apart,
// so the record always shows who ran what, and harvest attributes the files
// they change to the tag.
const AssistantTagPrefix = "assistant:"

// AssistantCommand is one non-interactive command: no terminal, input closed,
// run from the workspace root. OutputLimit bounds each stream's evidence
// prefix. A small trailing buffer lets the model still see how it ended.
type AssistantCommand struct {
	Tag         model.AttemptEnvironmentProcessTag
	Argv        []string
	Timeout     time.Duration
	OutputLimit int
}

// AssistantStream holds the captured prefix and tail of one stream. Dropped
// marks a gap between them, including history that expired before attachment.
type AssistantStream struct {
	Head    []byte
	Tail    []byte
	Bytes   uint64
	Dropped bool
}

// AssistantCommandResult is how an assistant command ended. TimedOut means
// the host ended it at its timeout, or the turn was stopped first.
type AssistantCommandResult struct {
	Stdout   AssistantStream
	Stderr   AssistantStream
	Exit     *ProcessExit
	TimedOut bool
	Duration time.Duration
}

// ErrAssistantCommandInvalid refuses a command the assistant may not run.
var ErrAssistantCommandInvalid = errors.New("the assistant command is invalid")

// RunAssistantCommand runs one command for the assistant under the
// candidate's live access and waits for it to end. Canceling ctx kills it.
func (t *Terminals) RunAssistantCommand(
	ctx context.Context,
	inv invocation.Invocation,
	access CandidateAccess,
	command AssistantCommand,
) (AssistantCommandResult, error) {
	candidate, err := t.verify(ctx, inv, access)
	if err != nil {
		return AssistantCommandResult{}, err
	}
	if !command.Tag.IsValid() || !strings.HasPrefix(string(command.Tag), AssistantTagPrefix) || len(command.Argv) == 0 ||
		command.Timeout <= 0 || command.Timeout > model.AssistantCommandMaximumTimeout || command.OutputLimit < 1 ||
		command.OutputLimit > model.AssistantCallResultMaximumBytes {
		return AssistantCommandResult{}, ErrAssistantCommandInvalid
	}
	at, err := t.deps.Access.reach(ctx, candidate.AttemptID)
	if err != nil {
		return AssistantCommandResult{}, terminalFailure(err)
	}
	started := t.deps.Now()
	var process ProcessInfo
	err = t.deps.Access.fenced(ctx, &at, func(fence Fence) error {
		var startErr error
		process, startErr = at.machine.StartProcess(ctx, fence, ProcessSpec{Tag: command.Tag, Argv: command.Argv,
			Streams: ProcessStreamsPipes, Timeout: command.Timeout})
		return startErr
	})
	if errors.Is(err, ErrMachineBusy) {
		return AssistantCommandResult{}, terminalFailure(ErrTerminalLimit)
	}
	if err != nil {
		return AssistantCommandResult{}, terminalFailure(terminalError(err))
	}
	attachment, err := at.machine.AttachProcess(ctx, command.Tag, 0)
	if err != nil {
		t.killAssistantCommand(at, command.Tag)
		return AssistantCommandResult{}, terminalFailure(terminalError(err))
	}
	closeAttachment := sync.OnceValue(attachment.Close)
	defer func() { _ = closeAttachment() }()
	result := AssistantCommandResult{}
	for {
		output, nextErr := attachment.Next(ctx)
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			if ctx.Err() != nil {
				t.killAssistantCommand(at, command.Tag)
				result.TimedOut = true
				result.Duration = t.deps.Now().Sub(started)
				return result, nil
			}
			t.killAssistantCommand(at, command.Tag)
			return result, terminalFailure(terminalError(nextErr))
		}
		switch output.Kind {
		case OutputData:
			stream := &result.Stdout
			if output.Stream == ProcessStreamStderr {
				stream = &result.Stderr
			}
			stream.add(output.Data, command.OutputLimit)
		case OutputTruncated:
			stream := &result.Stdout
			if output.Stream == ProcessStreamStderr {
				stream = &result.Stderr
			}
			stream.Tail = nil
			stream.Dropped = true
			stream.Bytes += output.To - output.Offset
		case OutputExit:
			result.Exit = &ProcessExit{Code: output.ExitCode, Signal: SignalName(output.ExitSignal)}
		}
		if output.Kind == OutputExit {
			break
		}
	}
	if result.Exit == nil {
		t.killAssistantCommand(at, command.Tag)
		return result, terminalFailure(ErrTerminalEnded)
	}
	result.Duration = t.deps.Now().Sub(started)
	// The output is read, so the process need not hold one of the machine's
	// slots. An attached reader makes the release busy, hence the close.
	_ = closeAttachment()
	t.releaseAssistantProcess(at, process)
	// The host ends a timed-out command with TERM, then KILL, but a program
	// that traps TERM exits with its own code, so the elapsed time decides.
	result.TimedOut = result.Exit != nil && result.Duration >= command.Timeout
	return result, nil
}

// killAssistantCommand outlives a canceled turn: the process must not run on
// after the assistant stopped waiting for it.
func (t *Terminals) killAssistantCommand(at reached, tag model.AttemptEnvironmentProcessTag) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = t.deps.Access.fenced(ctx, &at, func(fence Fence) error { return at.machine.SignalProcess(ctx, fence, tag, SignalKill) })
}

// releaseAssistantProcess frees an exited command's slot on the machine. A
// failure is left to the owner, which releases finished assistant processes
// on its next checks.
func (t *Terminals) releaseAssistantProcess(at reached, process ProcessInfo) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = t.deps.Access.fenced(ctx, &at, func(fence Fence) error { return at.machine.ReleaseProcess(ctx, fence, process) })
}

func (s *AssistantStream) add(data []byte, limit int) {
	s.Bytes += uint64(len(data))
	if room := limit - len(s.Head); !s.Dropped && room > 0 {
		take := min(room, len(data))
		s.Head = append(s.Head, data[:take]...)
		data = data[take:]
	}
	if len(data) == 0 {
		return
	}
	tailLimit := min(limit, 64<<10)
	if len(data) >= tailLimit {
		s.Dropped = s.Dropped || len(s.Tail)+len(data) > tailLimit
		s.Tail = append(s.Tail[:0], data[len(data)-tailLimit:]...)
		return
	}
	if excess := len(s.Tail) + len(data) - tailLimit; excess > 0 {
		s.Dropped = true
		copy(s.Tail, s.Tail[excess:])
		s.Tail = s.Tail[:len(s.Tail)-excess]
	}
	s.Tail = append(s.Tail, data...)
}
