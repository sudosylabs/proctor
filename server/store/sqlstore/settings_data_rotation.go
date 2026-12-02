// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

var errSettingsSealsRemain = errors.New("cannot finish data-key rotation while stored settings or certificates still use an earlier key")

const settingsResealPageSize = 64

func settingsPrimaryDataKey(ctx context.Context, tx *sqlxTxWrapper) (string, error) {
	var identifiers []string
	if err := tx.Select(ctx, &identifiers, `SELECT DISTINCT data_key_id FROM key_settings WHERE is_primary`); err != nil {
		return "", err
	}
	if len(identifiers) != 1 {
		return "", errors.New("the installation must have exactly one primary data key")
	}
	return identifiers[0], nil
}

// PromoteSettingsDataKey makes a new primary or resumes an interrupted rotation.
func (s SQLSettingsStore) PromoteSettingsDataKey(ctx context.Context, input store.SettingsDataKeyRotation) error {
	return s.changeSettingsDataKey(ctx, input.Key, input.OSUser, false)
}

// FinishSettingsDataKey retires the previous data key after proving it is unused.
func (s SQLSettingsStore) FinishSettingsDataKey(ctx context.Context, input store.SettingsDataKeyRotation) error {
	return s.changeSettingsDataKey(ctx, input.Key, input.OSUser, true)
}

func (s SQLSettingsStore) changeSettingsDataKey(ctx context.Context, key *settings.SettingsKey, user string, finish bool) error {
	if key == nil || !validSettingsAuthor(store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: user}) {
		return store.NewErrInvalidInput("settings_key", "data key rotation", nil)
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "rotate settings data key", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if err := lockAdvisory(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return struct{}{}, err
		}
		copies, err := readSettingsKeys(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		for _, copy := range copies {
			if copy.SettingsKeyID != key.ID() {
				return struct{}{}, errors.New("finish the settings-key rollout with proctor keys rotate --finish before rotating the data key")
			}
		}
		decrypt, err := store.OpenSettingsKeyRing(copies, key)
		if err != nil {
			return struct{}{}, err
		}

		if finish {
			if len(copies) == 1 {
				return struct{}{}, nil
			}
			return struct{}{}, finishSettingsDataKey(ctx, tx, decrypt, user)
		}
		// If a previous command was interrupted, resume re-sealing with the
		// promoted key. Never replace that key until its rotation has finished.
		if len(copies) > 1 {
			return struct{}{}, nil
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		copyID := model.NewID()
		next, envelope, err := key.NewDataKey(copyID)
		if err != nil {
			return struct{}{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE key_settings SET is_primary = FALSE WHERE is_primary`); err != nil {
			return struct{}{}, err
		}
		if err := insertSettingsKey(ctx, tx, &store.SettingsKeyCopy{
			KeyID: copyID, SettingsKeyID: key.ID(), DataKeyID: next.DataKeyID(), Primary: true, Envelope: envelope,
		}, at); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, recordSettingsKeyRotation(ctx, tx, "rotate_data", user, at)
	})
	if err != nil {
		return err
	}
	s.notifySettings(ctx, "")
	return nil
}

func finishSettingsDataKey(ctx context.Context, tx *sqlxTxWrapper, keyring *settings.SettingsSealer, user string) error {
	var categories []settingsCategoryRow
	if err := tx.Select(ctx, &categories, `SELECT category, value FROM category_settings ORDER BY category`); err != nil {
		return err
	}
	primary := keyring.DataKeyID()
	for _, row := range categories {
		if err := proveSettingsSealed(keyring, config.Category(row.Category), row.Value); err != nil {
			return err
		}
	}
	if err := processPendingSeals(ctx, tx, keyring, true); err != nil {
		return err
	}
	if err := processHistoricalSeals(ctx, tx, keyring, true); err != nil {
		return err
	}
	if err := processCertificateSeals(ctx, tx, keyring, true); err != nil {
		return err
	}
	at, err := databaseWallTime(ctx, tx)
	if err != nil {
		return err
	}
	var outdated bool
	if readErr := tx.Get(ctx, &outdated, `SELECT EXISTS (
		SELECT 1 FROM serving_node_leases lease LEFT JOIN node_settings status ON status.node_id = lease.node_id
		WHERE lease.expires_at > ? AND status.data_key_id IS DISTINCT FROM ?
	)`, at, primary); readErr != nil {
		return readErr
	}
	if outdated {
		return errors.New("cannot finish data-key rotation while a live node uses an earlier data key or has not reported its key")
	}
	if _, deleteErr := tx.Exec(ctx, `DELETE FROM key_settings WHERE NOT is_primary`); deleteErr != nil {
		return deleteErr
	}
	return recordSettingsKeyRotation(ctx, tx, "rotate_data_finish", user, at)
}

func proveSettingsSealed(keyring *settings.SettingsSealer, category config.Category, value json.RawMessage) error {
	if err := keyring.VerifyPrimarySeals(category, value); err != nil {
		return errSettingsSealsRemain
	}
	return nil
}

// ResealSettingsHistoryAndCertificates preserves metadata while replacing old envelopes.
func (s SQLSettingsStore) ResealSettingsHistoryAndCertificates(ctx context.Context, input store.SettingsHistoryReseal) error {
	keyring := input.Ring
	if keyring == nil {
		return store.NewErrInvalidInput("settings_key", "re-seal", nil)
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "re-seal stored settings", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if err := lockAdvisoryShared(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return struct{}{}, err
		}
		primary, err := settingsPrimaryDataKey(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		if primary != keyring.DataKeyID() {
			return struct{}{}, store.NewErrConflict("settings", "data key", nil)
		}
		if err := processPendingSeals(ctx, tx, keyring, false); err != nil {
			return struct{}{}, err
		}
		if err := processHistoricalSeals(ctx, tx, keyring, false); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, processCertificateSeals(ctx, tx, keyring, false)
	})
	return err
}

func processHistoricalSeals(ctx context.Context, tx *sqlxTxWrapper, keyring *settings.SettingsSealer, proof bool) error {
	var category string
	var revision int64
	for {
		var rows []settingsCategoryRow
		if err := tx.Select(ctx, &rows, `SELECT category, revision, value FROM revision_settings
			WHERE (category, revision) > (?, ?) ORDER BY category, revision LIMIT ?`, category, revision, settingsResealPageSize); err != nil {
			return err
		}
		for _, row := range rows {
			category, revision = row.Category, row.Revision
			if proof {
				if err := proveSettingsSealed(keyring, config.Category(category), row.Value); err != nil {
					return err
				}
				continue
			}
			value, paths, err := keyring.ResealCategory(config.Category(category), row.Value)
			if err != nil {
				return err
			}
			if len(paths) == 0 {
				continue
			}
			// A second operator can resume the same generation. Avoid
			// overwriting their work or changing a revision's history metadata.
			if _, err := tx.Exec(ctx, `UPDATE revision_settings SET value = ?::jsonb
				WHERE category = ? AND revision = ? AND value = ?::jsonb`, string(value), category, revision, string(row.Value)); err != nil {
				return err
			}
		}
		if len(rows) < settingsResealPageSize {
			return nil
		}
	}
}

func processCertificateSeals(ctx context.Context, tx *sqlxTxWrapper, keyring *settings.SettingsSealer, proof bool) error {
	var name string
	for {
		var rows []struct {
			Name     string `db:"name"`
			Envelope []byte `db:"envelope"`
		}
		if err := tx.Select(ctx, &rows, `SELECT name, envelope FROM certificate_settings
			WHERE name > ? ORDER BY name LIMIT ?`, name, settingsResealPageSize); err != nil {
			return err
		}
		for _, row := range rows {
			name = row.Name
			id, err := settings.EnvelopeDataKey(row.Envelope)
			if err != nil {
				return errSettingsSealsRemain
			}
			if id == keyring.DataKeyID() {
				if proof {
					cleartext, openErr := keyring.OpenCertificate(name, row.Envelope)
					clear(cleartext)
					if openErr != nil {
						return errSettingsSealsRemain
					}
				}
				continue
			}
			if proof {
				return errSettingsSealsRemain
			}
			plain, err := keyring.OpenCertificate(name, row.Envelope)
			if err != nil {
				return err
			}
			envelope, err := keyring.SealCertificate(name, plain)
			clear(plain)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE certificate_settings SET envelope = ? WHERE name = ? AND envelope = ?`, envelope, name, row.Envelope); err != nil {
				return err
			}
		}
		if len(rows) < settingsResealPageSize {
			return nil
		}
	}
}
