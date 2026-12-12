// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import "bytes"

// Optional preserves omitted, explicit-null, and present PATCH values.
type Optional[T any] struct {
	value T
	set   bool
	null  bool
}

// UnmarshalJSON records that the member was present, and whether it was null.
func (o *Optional[T]) UnmarshalJSON(encoded []byte) error {
	o.set = true
	if bytes.Equal(bytes.TrimSpace(encoded), []byte("null")) {
		o.null = true
		var zero T
		o.value = zero
		return nil
	}
	o.null = false
	// A custom unmarshaler does not inherit the outer decoder’s field checks.
	return decodeJSONValue(encoded, &o.value)
}

// ValuePointer returns the present, non-null value, or nil when the member was
// omitted or null.
func (o Optional[T]) ValuePointer() *T {
	if !o.set || o.null {
		return nil
	}
	value := o.value
	return &value
}

// IsSet reports whether the member was present, null included.
func (o Optional[T]) IsSet() bool { return o.set }

// IsNull reports whether the member was present and null.
func (o Optional[T]) IsNull() bool { return o.set && o.null }
