// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package notification keeps each user's inbox of news about the work they
// look after. Items store a kind, a subject and IDs; the title and body are
// rendered when read, in the reader's language, and an item the reader may
// no longer see is withdrawn from their inbox at that moment.
package notification
