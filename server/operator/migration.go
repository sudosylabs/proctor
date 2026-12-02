// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package operator

import (
	"context"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

// MigrateUp applies every pending database migration for the configured
// database and returns the resulting schema version.
func MigrateUp(ctx context.Context, dataSource string) (int, error) {
	migrator, closeMigrator, err := openMigrator(ctx, dataSource)
	if err != nil {
		return 0, err
	}
	defer closeMigrator()

	if err := migrator.Up(); err != nil {
		return 0, err
	}
	return migrator.SchemaVersion(ctx)
}

// MigrationStatus describes the migration state of the configured database.
type MigrationStatus struct {
	// DatabaseVersion is the schema version currently applied.
	DatabaseVersion int
	// ServerVersion is the schema version this server build expects.
	ServerVersion int
	// PendingMigrations is the number of migrations not yet applied.
	PendingMigrations int
}

// MigrateStatus reports the migration state of the configured database. It
// only reads, through a read-only session: it neither takes the migration
// lock nor creates tables.
func MigrateStatus(ctx context.Context, dataSource string) (MigrationStatus, error) {
	database, closeDatabase, err := openReadOnlyDatabase(ctx, dataSource)
	if err != nil {
		return MigrationStatus{}, err
	}
	defer func() { _ = closeDatabase() }()
	return readMigrationStatus(ctx, database)
}

// openMigrator's closer ignores close failures on purpose: the command's
// result is already decided by then.
func openMigrator(
	ctx context.Context,
	dataSource string,
) (*sqlstore.Migrator, func(), error) {
	if err := config.ValidateDatabaseAddress(dataSource); err != nil {
		return nil, nil, err
	}
	migrator, err := sqlstore.NewMigrator(ctx, sqlstore.BootstrapSettings(dataSource))
	if err != nil {
		return nil, nil, err
	}
	return migrator, func() { _ = migrator.Close() }, nil
}
