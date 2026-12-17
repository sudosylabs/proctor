// ---------------------------------------------------------------------------------------------
// Copyright (c) 2015-present Mattermost, Inc. All Rights Reserved.
// Modifications Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------
//
// Adapted from Mattermost server/channels/store/sqlstore/migrate.go. Proctor
// uses the same Morph embedded-source and PostgreSQL-driver pattern. Normal
// startup applies pending forward migrations under Morph's named lock;
// deliberate rollback remains available only through operator tooling.

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"github.com/mattermost/morph"
	"github.com/mattermost/morph/drivers"
	postgresdriver "github.com/mattermost/morph/drivers/postgres"
	"github.com/mattermost/morph/models"
	embeddedsrc "github.com/mattermost/morph/sources/embedded"

	"github.com/sudosylabs/proctor/server/migrations"
)

// Migrator owns a store and a Morph engine for explicit migration commands and
// tests. Close releases both; normal startup uses ApplyPendingMigrations on the
// bootstrap store instead.
type Migrator struct {
	store  *SQLStore
	engine *migrationEngine
}

type migrationEngine struct {
	*morph.Morph
	driver            drivers.Driver
	cancelLockContext context.CancelCauseFunc
}

func (e *migrationEngine) Close() error {
	if e == nil {
		return nil
	}
	err := e.Morph.Close()
	// Morph's refresh goroutine has stopped in Close, so the acquisition
	// context can now be canceled without allowing the lock to expire while a
	// migration statement is still running.
	e.cancelLockContext(context.Canceled)
	return err
}

// schemaVersion reads on Morph's own connection so the migration engine and
// its lock can run with a two-connection bootstrap pool.
func (e *migrationEngine) schemaVersion(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	applied, err := e.driver.AppliedMigrations()
	if err != nil {
		return 0, err
	}
	var newest uint32
	for _, migration := range applied {
		newest = max(newest, migration.Version)
	}
	return int(newest), nil
}

// MigrationResult describes the schema convergence performed during normal
// startup. Applied is zero when the database was already current.
type MigrationResult struct {
	Applied       int
	SchemaVersion int
}

// ApplyPendingMigrations converges an already-open operational store to the
// embedded schema under Morph's named PostgreSQL migration lock. Closing the
// engine releases only its dedicated connection; the supplied store remains
// open for normal application use.
func (ss *SQLStore) ApplyPendingMigrations(ctx context.Context) (result MigrationResult, resultErr error) {
	if ss == nil {
		return result, errors.New("apply database migrations: SQL store is nil")
	}
	engine, err := newMigrationEngine(ctx, ss, io.Discard)
	if err != nil {
		return result, err
	}
	defer func() {
		resultErr = errors.Join(resultErr, engine.Close())
	}()

	pending, err := engine.Diff(models.Up)
	if err != nil {
		return result, fmt.Errorf("inspect pending migrations: %w", err)
	}
	if applyAllErr := engine.ApplyAll(); applyAllErr != nil {
		return result, fmt.Errorf("apply database migrations: %w", applyAllErr)
	}
	result.Applied = len(pending)
	result.SchemaVersion, err = engine.schemaVersion(ctx)
	if err != nil {
		return MigrationResult{}, fmt.Errorf("read database schema version after migration: %w", err)
	}
	return result, nil
}

// NewMigrator opens a dedicated store from settings and prepares the migration
// engine on it. It closes the store again if the engine cannot be prepared.
func NewMigrator(ctx context.Context, settings Settings) (*Migrator, error) {
	store, err := New(ctx, settings)
	if err != nil {
		return nil, err
	}
	engine, err := newMigrationEngine(ctx, store, io.Discard)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	return &Migrator{store: store, engine: engine}, nil
}

// Migrations run before a node can read the installation's settings, which
// live in this database, so their limits are fixed here rather than
// configured.
const (
	// migrationLockWait bounds how long a starting node waits while another
	// node migrates. A peer's migration may run for minutes; a node that gives
	// up exits, and its supervisor starts it again.
	migrationLockWait = 5 * time.Minute
	// migrationStatementTimeoutSeconds of zero gives a migration statement no
	// deadline. An index build on a large table takes as long as it takes, and
	// a migration cut off rolls back and would be cut off again at every start.
	// Morph runs statements without the caller's context, so a graceful stop
	// signal does not interrupt one: the supervisor's forced kill does, which
	// closes the connection and rolls the migration's transaction back.
	migrationStatementTimeoutSeconds = 0
)

func newMigrationEngine(ctx context.Context, store *SQLStore, output io.Writer) (*migrationEngine, error) {
	names, err := migrationNames()
	if err != nil {
		return nil, fmt.Errorf("list embedded migrations: %w", err)
	}

	source, err := embeddedsrc.WithInstance(&embeddedsrc.AssetSource{
		Names: names,
		AssetFunc: func(name string) ([]byte, error) {
			return migrations.Assets.ReadFile(migrationPath(name))
		},
	})
	if err != nil {
		return nil, fmt.Errorf("construct migration source: %w", err)
	}

	driver, err := postgresdriver.WithInstance(store.GetMaster().DB().DB)
	if err != nil {
		return nil, fmt.Errorf("construct PostgreSQL migration driver: %w", err)
	}
	if output == nil {
		output = io.Discard
	}

	lockCtx, finishAcquisition, cancelLockContext := newMigrationLockContext(ctx, migrationLockWait)
	engine, err := morph.New(
		lockCtx,
		driver,
		source,
		morph.WithLogger(log.New(output, "", 0)),
		morph.WithLock("proctor-schema-migrations"),
		morph.SetStatementTimeoutInSeconds(migrationStatementTimeoutSeconds),
	)
	acquisitionErr := finishAcquisition()
	if err != nil {
		cancelLockContext(context.Canceled)
		_ = driver.Close()
		return nil, fmt.Errorf("construct migration engine: %w", err)
	}

	if acquisitionErr != nil {
		closeErr := engine.Close()
		cancelLockContext(context.Canceled)
		return nil, errors.Join(
			fmt.Errorf("acquire migration lock: %w", acquisitionErr),
			closeErr,
		)
	}

	return &migrationEngine{
		Morph:             engine,
		driver:            driver,
		cancelLockContext: cancelLockContext,
	}, nil
}

// newMigrationLockContext bounds only lock acquisition. Once acquisition has
// completed, it deliberately detaches from the caller so Morph can refresh the
// database mutex until migrationEngine.Close stops the refresh goroutine and
// releases the lock. Migration statements have no deadline; see
// migrationStatementTimeoutSeconds.
func newMigrationLockContext(
	parent context.Context,
	timeout time.Duration,
) (context.Context, func() error, context.CancelCauseFunc) {
	lockCtx, cancelLockContext := context.WithCancelCause(context.Background())
	acquired := make(chan struct{})
	watcherDone := make(chan struct{})
	timer := time.NewTimer(timeout)
	go func() {
		defer close(watcherDone)
		select {
		case <-parent.Done():
			cancelLockContext(context.Cause(parent))
		case <-timer.C:
			cancelLockContext(context.DeadlineExceeded)
		case <-acquired:
		}
	}()
	finishAcquisition := func() error {
		timer.Stop()
		close(acquired)
		<-watcherDone
		return context.Cause(lockCtx)
	}
	return lockCtx, finishAcquisition, cancelLockContext
}

func (m *Migrator) Up() error {
	if err := m.engine.ApplyAll(); err != nil {
		return fmt.Errorf("apply database migrations: %w", err)
	}
	return nil
}

func (m *Migrator) SchemaVersion(ctx context.Context) (int, error) {
	return m.engine.schemaVersion(ctx)
}

func (m *Migrator) Close() error {
	if m == nil {
		return nil
	}
	var engineErr error
	if m.engine != nil {
		engineErr = m.engine.Close()
	}
	return errors.Join(engineErr, m.store.Close())
}
