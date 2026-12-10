// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sudosylabs/proctor/server/model"
)

// CommandAuth is the credential assurance a registered command requires.
type CommandAuth uint8

const (
	CommandSession CommandAuth = iota + 1
	CommandStrongSession
)

// Command declares a bounded operation installed when the hub is constructed.
type Command struct {
	Name      string
	Auth      CommandAuth
	MaxBytes  int
	Execution ExecutionPolicy
	Handle    func(context.Context, *Conn, Request) Reply
}

// Reply carries the command outcome; the transport adds the request sequence.
type Reply struct {
	Data  json.RawMessage
	Error *Error
}

// ExecutionPolicy controls whether a command runs on the reader or its worker.
// The zero value is Inline.
type ExecutionPolicy struct {
	serial bool
	busy   func(*Conn) Reply
}

// Inline runs a command on the reader.
func Inline() ExecutionPolicy { return ExecutionPolicy{} }

// Serial shares one worker and one waiting slot per connection. busy returns
// the command's refusal when that slot is occupied, without calling Handle.
func Serial(busy func(*Conn) Reply) ExecutionPolicy {
	return ExecutionPolicy{serial: true, busy: busy}
}

var builtinCommands = map[string]func(*Conn, context.Context, *Request){
	"ping":        (*Conn).handlePing,
	"subscribe":   (*Conn).handleSubscribe,
	"unsubscribe": (*Conn).handleUnsubscribe,
}

type commandRegistry map[string]Command

func newCommandRegistry(commands []Command) (commandRegistry, error) {
	registry := make(commandRegistry, len(commands))
	for _, command := range commands {
		if command.Name == "" || len(command.Name) > MaxActionBytes || !validName(command.Name) {
			return nil, fmt.Errorf("invalid WebSocket command name %q", command.Name)
		}
		if _, exists := builtinCommands[command.Name]; exists {
			return nil, fmt.Errorf("WebSocket command %q is built in", command.Name)
		}
		if _, exists := registry[command.Name]; exists {
			return nil, fmt.Errorf("duplicate WebSocket command %q", command.Name)
		}
		if command.Handle == nil || command.MaxBytes <= 0 || command.MaxBytes > MaxMessageBytes {
			return nil, fmt.Errorf("invalid WebSocket command declaration for %q", command.Name)
		}
		if command.Auth != CommandSession && command.Auth != CommandStrongSession {
			return nil, fmt.Errorf("WebSocket command %q requires a credential declaration", command.Name)
		}
		if command.Execution.serial && command.Execution.busy == nil {
			return nil, fmt.Errorf("serial WebSocket command %q requires a busy reply", command.Name)
		}
		registry[command.Name] = command
	}
	return registry, nil
}

func (r commandRegistry) metricAction(name string) string {
	if _, exists := builtinCommands[name]; exists {
		return name
	}
	if _, exists := r[name]; exists {
		return name
	}
	return "unknown"
}

func (c *Conn) runCommand(ctx context.Context, command Command, request Request) {
	if len(request.Data) > command.MaxBytes {
		c.enqueueError(request.Sequence, "websocket.request.invalid", websocketErrorRequestInvalid)
		return
	}
	if c.principal.CredentialType != model.CredentialSessionAccess ||
		(command.Auth == CommandStrongSession && !c.principal.HasStrongAuthentication()) {
		c.enqueueError(request.Sequence, "authorization.denied", websocketErrorCommandDenied)
		return
	}
	c.enqueueReply(request.Sequence, command.Handle(ctx, c, request))
}

// CommandNames returns every accepted command name, including the built-ins.
func (h *Hub) CommandNames() []string {
	names := make([]string, 0, len(builtinCommands)+len(h.commands))
	for name := range builtinCommands {
		names = append(names, name)
	}
	for name := range h.commands {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}
