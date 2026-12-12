// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package memberlist

import (
	"context"
	"encoding/json"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	hashimemberlist "github.com/hashicorp/memberlist"

	"github.com/sudosylabs/proctor/server/cluster"
)

type delegate struct {
	transport *Transport
}

func (d *delegate) NodeMeta(limit int) []byte {
	meta, err := json.Marshal(localNodeMeta(d.transport.cfg))
	if err != nil {
		return nil
	}
	if len(meta) > limit {
		return nil
	}
	return meta
}

func (d *delegate) NotifyMsg(message []byte) {
	if len(message) == 0 || len(message) > maxWireBytes {
		d.observeMessage("unknown", "invalid_size", len(message))
		return
	}

	var envelope wireEnvelope
	if err := json.Unmarshal(message, &envelope); err != nil {
		d.observeMessage("unknown", "invalid_envelope", len(message))
		return
	}

	if envelope.Version != wireProtocolVersion ||
		envelope.Message == nil ||
		envelope.Source == "" ||
		envelope.Source == d.transport.cfg.NodeID {
		d.observeMessage("unknown", "rejected", len(message))
		return
	}

	if envelope.Target != "" && envelope.Target != d.transport.cfg.NodeID {
		d.observeMessage("unknown", "wrong_target", len(message))
		return
	}

	if err := envelope.Message.Validate(); err != nil {
		d.observeMessage("unknown", "invalid_message", len(message))
		return
	}

	// NotifyMsg runs on Memberlist's receive path. The decoded message owns
	// its bytes and can safely outlive the callback.
	select {
	case d.transport.incoming <- receivedMessage{envelope.Message, len(message)}:
	default:
		d.observeMessage("unknown", "dropped", len(message))
	}
}

type receivedMessage struct {
	message *cluster.Message
	size    int
}

func (t *Transport) receive(ctx context.Context) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case item := <-t.incoming:
			bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := t.dispatchLocal(bounded, item.message)
			cancel()
			result := "success"
			if err != nil {
				result = "error"
			}
			if t.cfg.Metrics != nil {
				t.cfg.Metrics.ObserveClusterMessage("receive", t.metricEvent(item.message.Event), result, item.size)
			}
		}
	}
}

func (d *delegate) observeMessage(event, outcome string, bytes int) {
	if d.transport.cfg.Metrics != nil {
		d.transport.cfg.Metrics.ObserveClusterMessage("receive", event, outcome, bytes)
	}
}

func (d *delegate) GetBroadcasts(overhead, limit int) [][]byte { return nil }
func (d *delegate) LocalState(join bool) []byte                { return nil }
func (d *delegate) MergeRemoteState(buf []byte, join bool)     {}

// Memberlist mutates the nodes returned by Members and LocalNode after
// dropping its lock. Its event callbacks run under that lock. Publish a new
// immutable copy there so even a queued TCP send can safely retain the old one.
// The transport may hold its own lock across Join, so use a separate lock here.
type eventDelegate struct {
	transport *Transport
	mu        sync.RWMutex
	nodes     map[string]*hashimemberlist.Node
}

func (e *eventDelegate) store(node *hashimemberlist.Node) {
	snapshot := *node
	snapshot.Addr = slices.Clone(node.Addr)
	snapshot.Meta = slices.Clone(node.Meta)
	e.mu.Lock()
	e.nodes[node.Name] = &snapshot
	e.mu.Unlock()
}

func (e *eventDelegate) lookup(name string) *hashimemberlist.Node {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.nodes[name]
}

func (e *eventDelegate) members() []*hashimemberlist.Node {
	e.mu.RLock()
	defer e.mu.RUnlock()
	nodes := make([]*hashimemberlist.Node, 0, len(e.nodes))
	for _, node := range e.nodes {
		nodes = append(nodes, node)
	}
	return nodes
}

func (e *eventDelegate) NotifyJoin(node *hashimemberlist.Node) {
	if node == nil {
		return
	}
	e.store(node)
	if node.Name == e.transport.cfg.NodeID {
		return
	}
	if e.transport.cfg.Metrics != nil {
		e.transport.cfg.Metrics.ObserveClusterMembership("join")
	}
	meta, err := decodeNodeMeta(node.Meta)
	if err != nil {
		return
	}
	if meta.NodeID == e.transport.cfg.NodeID {
		e.transport.cfg.Logger.ErrorContext(
			context.Background(),
			"duplicate cluster node identity observed",
			cluster.ErrNodeIDInUse,
		)
	}
}

func (e *eventDelegate) NotifyLeave(node *hashimemberlist.Node) {
	if node == nil {
		return
	}
	e.mu.Lock()
	delete(e.nodes, node.Name)
	e.mu.Unlock()
	if node.Name != e.transport.cfg.NodeID && e.transport.cfg.Metrics != nil {
		e.transport.cfg.Metrics.ObserveClusterMembership("leave")
	}
}

func (e *eventDelegate) NotifyUpdate(node *hashimemberlist.Node) {
	if node == nil {
		return
	}
	e.store(node)
	if node.Name != e.transport.cfg.NodeID && e.transport.cfg.Metrics != nil {
		e.transport.cfg.Metrics.ObserveClusterMembership("update")
	}
}

type memberlistLogWriter struct {
	logger cluster.Logger
}

func (w memberlistLogWriter) Write(payload []byte) (int, error) {
	message := strings.TrimSpace(string(payload))
	if message != "" && w.logger != nil {
		w.logger.ErrorContext(context.Background(), "memberlist: "+message, nil)
	}
	return len(payload), nil
}

func newMemberlistLogger(logger cluster.Logger) *log.Logger {
	return log.New(memberlistLogWriter{logger: logger}, "", 0)
}
