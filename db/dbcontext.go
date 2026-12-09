// Copyright (C) 2025  T-Force I/O
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package db

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/glebarez/sqlite"
	"github.com/rs/zerolog"
	"github.com/tforceaio/tf-unifiler/filesys"
	"gorm.io/gorm"
)

const SchemaVersion = 2

// ResetError lists the tables Reset failed to truncate, in the order Reset tried them.
type ResetError struct {
	Failures []TruncateFailure
}

// Error reports each failed table on a line of its own.
func (e *ResetError) Error() string {
	lines := make([]string, len(e.Failures))
	for i, failure := range e.Failures {
		lines[i] = fmt.Sprintf("truncating %s: %v", failure.Table, failure.Err)
	}
	return strings.Join(lines, "\n")
}

// Unwrap lets errors.Is and errors.As reach the error of each table.
func (e *ResetError) Unwrap() []error {
	errs := make([]error, len(e.Failures))
	for i, failure := range e.Failures {
		errs[i] = failure.Err
	}
	return errs
}

// TruncateFailure is the error Truncate returned for one table.
type TruncateFailure struct {
	Table string
	Err   error
}

// DbContext encapsulate all actions related to reading from and writing to database.
type DbContext struct {
	db  *gorm.DB
	uri string
}

// Return new DbContext if the connection is successful.
// Target database will be migrated to match database models.
func Connect(uri string, log zerolog.Logger) (*DbContext, error) {
	parentDir := filepath.Dir(uri)
	if !filesys.IsDirectoryExist(parentDir) {
		err := filesys.CreateDirectoryRecursive(parentDir)
		if err != nil {
			return nil, err
		}
	}
	db, err := gorm.Open(sqlite.Open(uri), &gorm.Config{
		Logger: newZerologAdapter(log),
	})
	if err != nil {
		return nil, err
	}
	c := &DbContext{db, uri}
	if err := c.Migrate(); err != nil {
		return nil, errors.Join(err, c.Disconnect())
	}
	return c, nil
}

// Disconnect from database, releasing the underlying connection.
func (c *DbContext) Disconnect() error {
	sqlDB, err := c.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// Migrate database schema to match database models.
func (c *DbContext) Migrate() error {
	return c.db.AutoMigrate(
		&Archive{},
		&ArchiveContent{},
		&Hash{},
		&Mapping{},
		&Session{},
		&Set{},
		&SetHash{},
	)
}

// Count number of records in a single table that satisfy provided condition.
func (c *DbContext) Count(model interface{}, query, args interface{}) (int64, error) {
	var count int64
	if query == nil {
		result := c.db.Model(model).Count(&count)
		return count, result.Error
	}
	result := c.db.Model(model).
		Where(query, args).
		Count(&count)
	return count, result.Error
}

// Truncate all tables, one at a time, going on past a table that fails.
// Return a *ResetError listing the tables that failed, if any.
func (c *DbContext) Reset() error {
	var failures []TruncateFailure
	for _, model := range []interface{}{&Archive{}, &ArchiveContent{}, &Hash{}, &Mapping{}, &Session{}, &Set{}, &SetHash{}} {
		if err := c.Truncate(model); err != nil {
			failures = append(failures, TruncateFailure{Table: c.tableName(model), Err: err})
		}
	}
	if len(failures) > 0 {
		return &ResetError{Failures: failures}
	}
	return nil
}

// Truncate specified table in one transaction.
func (c *DbContext) Truncate(model interface{}) error {
	return c.inTransaction(func(tx *gorm.DB) error {
		return tx.Where("1 = 1").Delete(model).Error
	})
}

// Run write in a transaction on a connection of its own: commit it if write returns nil, roll it back if write returns an error or panics.
// The connection of a failed transaction is closed instead of going back to the pool, because SQLite keeps a transaction open when its commit fails with SQLITE_BUSY.
func (c *DbContext) inTransaction(write func(tx *gorm.DB) error) error {
	return c.db.Connection(func(conn *gorm.DB) error {
		err := conn.Transaction(write)
		if err == nil {
			return nil
		}
		if discardErr := discardConnection(conn); discardErr != nil {
			return errors.Join(err, discardErr)
		}
		return err
	})
}

// Determine if the error is record not found. Specifically for Gorm.
func (c *DbContext) isEmptyResultError(err error) bool {
	return errors.Is(err, gorm.ErrRecordNotFound)
}

// Return the name of the table of model, or its Go type if Gorm cannot parse it.
func (c *DbContext) tableName(model interface{}) string {
	stmt := &gorm.Statement{DB: c.db}
	if err := stmt.Parse(model); err != nil {
		return fmt.Sprintf("%T", model)
	}
	return stmt.Schema.Table
}

// Close the connection that gorm's Connection pinned for conn instead of returning it to the pool.
// Closing it rolls back any transaction SQLite left open on it.
func discardConnection(conn *gorm.DB) error {
	sqlConn, ok := conn.Statement.ConnPool.(*sql.Conn)
	if !ok {
		return fmt.Errorf("discarding connection: unexpected connection type %T", conn.Statement.ConnPool)
	}
	// database/sql closes a connection released with driver.ErrBadConn instead of reusing it.
	err := sqlConn.Raw(func(interface{}) error { return driver.ErrBadConn })
	if errors.Is(err, driver.ErrBadConn) {
		return nil
	}
	return err
}
