// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package runtime

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/internal/autocert"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type certificateCache struct {
	persistence store.SettingsStore
	sealer      *settings.SettingsSealer
}

// NewCertificateCache stores ACME certificates, account keys and challenges
// under the data key. Other nodes can answer a challenge started by this node.
func NewCertificateCache(persistence store.SettingsStore, sealer *settings.SettingsSealer) autocert.Cache {
	return &certificateCache{persistence: persistence, sealer: sealer}
}

func (c *certificateCache) Get(ctx context.Context, name string) ([]byte, error) {
	envelope, err := c.persistence.GetCertificate(ctx, name)
	if store.IsNotFound(err) {
		return nil, autocert.ErrCacheMiss
	}
	if err != nil {
		return nil, err
	}
	value, err := c.sealer.OpenCertificate(name, envelope)
	if err == nil {
		return value, nil
	}
	if err := ReloadDataKey(ctx, c.persistence, c.sealer); err != nil {
		return nil, err
	}
	return c.sealer.OpenCertificate(name, envelope)
}

func (c *certificateCache) Put(ctx context.Context, name string, value []byte) error {
	err := c.put(ctx, name, value)
	if _, conflict := errors.AsType[*store.ErrConflict](err); !conflict {
		return err
	}
	if err := ReloadDataKey(ctx, c.persistence, c.sealer); err != nil {
		return err
	}
	return c.put(ctx, name, value)
}

func (c *certificateCache) put(ctx context.Context, name string, value []byte) error {
	envelope, err := c.sealer.SealCertificate(name, value)
	if err != nil {
		return err
	}
	return c.persistence.PutCertificate(ctx, &store.SettingsCertificate{Name: name, Envelope: envelope})
}

func (c *certificateCache) Delete(ctx context.Context, name string) error {
	return c.persistence.DeleteCertificate(ctx, name)
}
