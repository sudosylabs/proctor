// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import (
	"context"
	"errors"
	"sync/atomic"
)

// Binding owns one feature's authority and pinned subscriptions on a connection.
// Recheck returns nil while that authority holds and ErrAuthorityEnded once it
// does not. Any other error means that it could not be judged.
// Recheck may run concurrently with command handlers and after Close for replay.
type Binding interface {
	Key() string
	Pinned() []Subscription
	Recheck(context.Context) error
	Close(context.Context)
}

// ErrAuthorityEnded reports that a connection no longer has the authority it
// was bound or subscribed with.
var ErrAuthorityEnded = errors.New("websocket authority ended")

type bindingSlot struct {
	Binding
	key     string
	id      string
	pinned  map[string]Subscription
	unbound atomic.Bool
}

func (b *bindingSlot) Recheck(ctx context.Context) error {
	if b.unbound.Load() {
		return ErrAuthorityEnded
	}
	if err := b.Binding.Recheck(ctx); err != nil {
		return err
	}
	if b.unbound.Load() {
		return ErrAuthorityEnded
	}
	return nil
}

// Binding returns the current connection binding, if any.
func (c *Conn) Binding() Binding {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.binding == nil {
		return nil
	}
	return c.binding.Binding
}

// Bind installs a binding and its pinned subscriptions in the empty slot.
// The feature supplies the identifier used to unbind this particular instance.
func (c *Conn) Bind(id string, binding Binding) bool {
	if id == "" || binding == nil {
		return false
	}
	key := binding.Key()
	if key == "" {
		return false
	}
	pins := make(map[string]Subscription)
	for _, sub := range binding.Pinned() {
		if !sub.IsValid() {
			return false
		}
		pins[sub.Key()] = sub
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.binding != nil {
		return false
	}
	c.binding = &bindingSlot{Binding: binding, key: key, id: id, pinned: pins}
	added := 0
	for key, sub := range pins {
		if _, exists := c.subscriptions[key]; !exists {
			added++
		}
		c.subscriptions[key] = sub
	}
	if added != 0 && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(added)
	}
	return true
}

func (c *Conn) pinnedLocked(key string) bool {
	if c.binding == nil {
		return false
	}
	_, pinned := c.binding.pinned[key]
	return pinned
}

// Unbind clears the exact binding and its subscriptions. It is used when the
// feature has already ended the authority, so there is no Close to perform.
func (c *Conn) Unbind(key, id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	binding := c.binding
	if binding == nil || binding.key != key || binding.id != id {
		return false
	}
	binding.unbound.Store(true)
	c.clearBindingLocked()
	return true
}

func (c *Conn) clearBindingLocked() {
	var removed int
	for key := range c.binding.pinned {
		if _, exists := c.subscriptions[key]; exists {
			delete(c.subscriptions, key)
			removed++
		}
	}
	c.binding = nil
	if removed != 0 && c.recorder != nil {
		c.recorder.AddWebSocketSubscriptions(-removed)
	}
}

func (c *Conn) finalizeBinding(ctx context.Context) {
	c.bindingClose.Do(func() {
		c.mu.Lock()
		binding := c.binding
		if binding != nil {
			c.clearBindingLocked()
		}
		c.mu.Unlock()
		if binding != nil {
			closeCtx, cancel := c.finalizationContext(ctx)
			defer cancel()
			binding.Close(closeCtx)
		}
	})
}
