// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package settings

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
)

var (
	ErrSettingsKeyMismatch = errors.New("settings key does not match this database")
	errSettingsSecret      = errors.New("sealed settings secret is invalid or unavailable")
)

// SettingsKey wraps and unwraps copies of the installation's data key.
type SettingsKey struct{ sealer *secretseal.Sealer }

// NewSettingsKey validates and prepares a wrapping key.
func NewSettingsKey(key string) (*SettingsKey, error) {
	sealer, err := newSettingsSealer(key)
	if err != nil {
		return nil, errors.New("settings key must be canonical base64 of 32 bytes")
	}
	return &SettingsKey{sealer: sealer}, nil
}

// ID identifies the wrapping key without exposing its material.
func (k *SettingsKey) ID() string { return k.sealer.PrimaryKeyID() }

func newSettingsSealer(key string) (*secretseal.Sealer, error) {
	return secretseal.New(secretseal.Settings{EncryptionKey: key, MaximumPlaintext: secretseal.MaximumPlaintextBytes})
}

// GenerateSettingsSecret returns an independent 256-bit key.
func GenerateSettingsSecret() (string, error) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", errors.New("could not generate settings key material")
	}
	return base64.StdEncoding.EncodeToString(key[:]), nil
}

// SettingsSealer opens and seals the secret fields in category documents.
type SettingsSealer struct {
	dataKey     atomic.Pointer[secretseal.Sealer]
	wrappingKey *SettingsKey
	reload      sync.Mutex
}

// SettingsKeyID identifies the key protecting the installation data-key copies.
func (s *SettingsSealer) SettingsKeyID() string { return s.wrappingKey.ID() }

// DataKeyID identifies the key used for new seals.
func (s *SettingsSealer) DataKeyID() string { return s.dataKey.Load().PrimaryKeyID() }

func makeSettingsSealer(wrappingKey *SettingsKey, ring *secretseal.Sealer) *SettingsSealer {
	sealer := &SettingsSealer{wrappingKey: wrappingKey}
	sealer.dataKey.Store(ring)
	return sealer
}

// Reload replaces the key ring atomically and orders concurrent refreshes.
func (s *SettingsSealer) Reload(read func(*SettingsKey) (*SettingsSealer, error)) error {
	s.reload.Lock()
	defer s.reload.Unlock()
	next, err := read(s.wrappingKey)
	if err != nil {
		return err
	}
	s.dataKey.Store(next.dataKey.Load())
	return nil
}

// WrappedDataKey identifies a sealed copy and the logical key it contains.
type WrappedDataKey struct {
	CopyID    string
	DataKeyID string
	Envelope  []byte
}

// OpenKeyRing opens the primary key and its older decryption keys.
func (k *SettingsKey) OpenKeyRing(primary WrappedDataKey, fallbacks []WrappedDataKey) (*SettingsSealer, error) {
	read := func(copy WrappedDataKey) (string, error) {
		material, err := k.openKeyMaterial(copy.CopyID, copy.Envelope)
		if err != nil {
			return "", err
		}
		defer clear(material)
		key := string(material)
		opened, err := newSettingsSealer(key)
		if err != nil || opened.PrimaryKeyID() != copy.DataKeyID {
			return "", ErrSettingsKeyMismatch
		}
		return key, nil
	}
	material, err := read(primary)
	if err != nil {
		return nil, err
	}
	older := make([]string, 0, len(fallbacks))
	for _, copy := range fallbacks {
		key, readErr := read(copy)
		if readErr != nil {
			return nil, readErr
		}
		older = append(older, key)
	}
	ring, err := secretseal.New(secretseal.Settings{
		EncryptionKey: material, DecryptionKeys: older, MaximumPlaintext: secretseal.MaximumPlaintextBytes,
	})
	if err != nil {
		return nil, ErrSettingsKeyMismatch
	}
	return makeSettingsSealer(k, ring), nil
}

func settingsKeyBinding(id string) secretseal.Binding {
	return secretseal.Binding{Purpose: "configuration-data-key", Owner: id}
}

// NewDataKey generates the installation's data key and seals its first copy.
func (k *SettingsKey) NewDataKey(copyID string) (*SettingsSealer, []byte, error) {
	key, err := GenerateSettingsSecret()
	if err != nil {
		return nil, nil, err
	}
	sealer, err := newSettingsSealer(key)
	if err != nil {
		return nil, nil, errSettingsSecret
	}
	document, err := k.wrapKeyMaterial(copyID, []byte(key))
	if err != nil {
		return nil, nil, err
	}
	return makeSettingsSealer(k, sealer), document, nil
}

// OpenDataKey opens one copy. A caller may try other copies after a mismatch.
func (k *SettingsKey) OpenDataKey(copyID string, document []byte) (*SettingsSealer, error) {
	key, err := k.openKeyMaterial(copyID, document)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	sealer, err := newSettingsSealer(string(key))
	if err != nil {
		return nil, ErrSettingsKeyMismatch
	}
	return makeSettingsSealer(k, sealer), nil
}

// RewrapDataKey seals the same data key under another settings key.
func (k *SettingsKey) RewrapDataKey(copyID string, document []byte, next *SettingsKey, nextCopyID string) ([]byte, error) {
	material, err := k.openKeyMaterial(copyID, document)
	if err != nil {
		return nil, err
	}
	defer clear(material)
	return next.wrapKeyMaterial(nextCopyID, material)
}

func (k *SettingsKey) openKeyMaterial(copyID string, document []byte) ([]byte, error) {
	var envelope secretseal.Envelope
	if json.Unmarshal(document, &envelope) != nil {
		return nil, ErrSettingsKeyMismatch
	}
	key, err := k.sealer.Open(settingsKeyBinding(copyID), envelope)
	if err != nil {
		return nil, ErrSettingsKeyMismatch
	}
	return key, nil
}

func (k *SettingsKey) wrapKeyMaterial(copyID string, key []byte) ([]byte, error) {
	envelope, err := k.sealer.Seal(settingsKeyBinding(copyID), key)
	if err != nil {
		return nil, errSettingsSecret
	}
	document, err := json.Marshal(envelope)
	if err != nil {
		return nil, errSettingsSecret
	}
	return document, nil
}

// SealCategory accepts only a typed configuration so undeclared fields cannot
// be written to the database through the sealing path.
func (s *SettingsSealer) SealCategory(category config.Category, cfg config.Config) (json.RawMessage, error) {
	raw, err := category.Document(cfg)
	if err != nil {
		return nil, err
	}
	sealer := s.dataKey.Load()
	return category.TransformSecrets(raw, func(value any, path []string, destination []any) (any, error) {
		return sealSetting(sealer, value, path, destination)
	})
}

// OpenCategory removes envelopes and decodes the resulting category into cfg.
func (s *SettingsSealer) OpenCategory(category config.Category, raw json.RawMessage, cfg *config.Config) error {
	sealer := s.dataKey.Load()
	document, err := category.TransformSecrets(raw, func(value any, path []string, destination []any) (any, error) {
		return openSetting(sealer, value, path, destination)
	})
	if err != nil {
		return err
	}
	return category.Decode(cfg, document)
}

// SealCertificate binds an ACME cache entry to the name used by autocert.
func (s *SettingsSealer) SealCertificate(name string, value []byte) ([]byte, error) {
	envelope, err := s.dataKey.Load().Seal(binding("configuration-certificate", []string{name}, nil), value)
	if err != nil {
		return nil, errSettingsSecret
	}
	return json.Marshal(envelope)
}

func (s *SettingsSealer) OpenCertificate(name string, document []byte) ([]byte, error) {
	var envelope secretseal.Envelope
	if json.Unmarshal(document, &envelope) != nil {
		return nil, errSettingsSecret
	}
	value, err := s.dataKey.Load().Open(binding("configuration-certificate", []string{name}, nil), envelope)
	if err != nil {
		return nil, errSettingsSecret
	}
	return value, nil
}

func sealSetting(sealer *secretseal.Sealer, value any, path []string, destination []any) (any, error) {
	if value == config.SecretMask {
		return nil, errSettingsSecret
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, errSettingsSecret
	}
	envelope, err := sealer.Seal(binding("configuration-field", path, destination), raw)
	if err != nil {
		return nil, errSettingsSecret
	}
	return envelope, nil
}

func openSetting(sealer *secretseal.Sealer, value any, path []string, destination []any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, errSettingsSecret
	}
	var envelope secretseal.Envelope
	if json.Unmarshal(raw, &envelope) != nil {
		return nil, errSettingsSecret
	}
	plain, err := sealer.Open(binding("configuration-field", path, destination), envelope)
	if err != nil {
		return nil, errSettingsSecret
	}
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.UseNumber()
	var decoded any
	err = decoder.Decode(&decoded)
	clear(plain)
	if err != nil {
		return nil, errSettingsSecret
	}
	return decoded, nil
}

// ResealCategory re-encrypts only secrets still using an earlier data key.
func (s *SettingsSealer) ResealCategory(category config.Category, raw json.RawMessage) (json.RawMessage, []string, error) {
	sealer := s.dataKey.Load()
	var paths []string
	encoded, err := category.TransformSecrets(raw, func(value any, path []string, destination []any) (any, error) {
		id, err := settingEnvelopeKey(value)
		if err != nil {
			return nil, err
		}
		if id == sealer.PrimaryKeyID() {
			return value, nil
		}
		plain, err := openSetting(sealer, value, path, destination)
		if err != nil {
			return nil, err
		}
		paths = append(paths, strings.Join(path, "."))
		return sealSetting(sealer, plain, path, destination)
	})
	slices.Sort(paths)
	return encoded, paths, err
}

// CategoryUsesDataKey checks the envelopes at declared secret locations.
func CategoryUsesDataKey(category config.Category, document json.RawMessage, id string) (bool, error) {
	all := true
	_, err := category.TransformSecrets(document, func(value any, _ []string, _ []any) (any, error) {
		key, err := settingEnvelopeKey(value)
		all = all && key == id
		return value, err
	})
	return all, err
}

// VerifyPrimarySeals authenticates each envelope under the current primary key.
func (s *SettingsSealer) VerifyPrimarySeals(category config.Category, document json.RawMessage) error {
	sealer := s.dataKey.Load()
	_, err := category.TransformSecrets(document, func(value any, path []string, destination []any) (any, error) {
		id, err := settingEnvelopeKey(value)
		if err != nil || id != sealer.PrimaryKeyID() {
			return nil, errSettingsSecret
		}
		if _, err := openSetting(sealer, value, path, destination); err != nil {
			return nil, err
		}
		return value, nil
	})
	return err
}

func settingEnvelopeKey(value any) (string, error) {
	document, err := json.Marshal(value)
	if err != nil {
		return "", errSettingsSecret
	}
	return EnvelopeDataKey(document)
}

// EnvelopeDataKey returns the data-key identifier of a sealed record.
func EnvelopeDataKey(document []byte) (string, error) {
	var envelope secretseal.Envelope
	if json.Unmarshal(document, &envelope) != nil || !secretseal.ValidKeyID(envelope.KeyID) {
		return "", errSettingsSecret
	}
	return envelope.KeyID, nil
}

// A hash gives secretseal a bounded owner while keeping path segments and
// destination values distinct, including map keys that contain dots.
func binding(purpose string, path []string, destination []any) secretseal.Binding {
	owner, _ := json.Marshal([]any{path, destination})
	digest := sha256.Sum256(owner)
	return secretseal.Binding{Purpose: purpose, Owner: hex.EncodeToString(digest[:])}
}
