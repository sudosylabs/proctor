// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import "context"

// Publisher delivers committed changes to connected clients and peer nodes.
// Call every method only after the change it announces has committed.
type Publisher interface {
	// Publish delivers the event locally first, then to peers.
	Publish(ctx context.Context, event Event) error
	// Report records an effect that failed after commit. The use case that
	// calls it still succeeds; operation names what failed.
	Report(ctx context.Context, operation string, err error)
}

// BindingInvalidator clears an exact binding and leaves its socket open.
type BindingInvalidator interface {
	Unbind(context.Context, string, string) error
}
