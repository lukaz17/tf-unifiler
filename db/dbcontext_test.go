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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/tforce-io/tf-golib/multiarch"
	"github.com/tforce-io/tf-golib/opx"
	"gorm.io/gorm"
)

const (
	// sqliteBusy is SQLite's SQLITE_BUSY result code: another connection holds a lock on the database file.
	sqliteBusy = 5
	// sqliteConstraintTrigger is SQLite's SQLITE_CONSTRAINT_TRIGGER extended result code: a trigger aborted the statement with RAISE.
	sqliteConstraintTrigger = 1811
)

func TestOpen(t *testing.T) {
	ctx := getTestDB("DbContext", "Open")
	if ctx == nil {
		t.Error("cannot open database")
	}
}

func TestConnectClosesDatabaseWhenMigrationFails(t *testing.T) {
	dbFile := filepath.Join(t.TempDir(), "unifiler.db")
	// A view named like a table makes the migration fail after the database is opened.
	blocker, err := gorm.Open(sqlite.Open(dbFile), &gorm.Config{})
	if err != nil {
		t.Fatalf("creating database: %v", err)
	}
	if err := blocker.Exec("CREATE VIEW archives AS SELECT 1 AS id").Error; err != nil {
		t.Fatalf("creating view: %v", err)
	}
	blockerDB, err := blocker.DB()
	if err != nil {
		t.Fatalf("getting connection: %v", err)
	}
	if err := blockerDB.Close(); err != nil {
		t.Fatalf("closing database: %v", err)
	}

	_, err = Connect(dbFile, zerolog.Nop())

	if err == nil {
		t.Fatalf("Connect succeeded with a view in place of a table, want an error")
	}
	// Windows refuses to delete a file that is still open.
	if err := os.Remove(dbFile); err != nil {
		t.Errorf("deleting database after failed Connect: %v", err)
	}
}

func TestSaveReturnsCommitError(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dbFile := openDBWithoutBusyWait(t)
			holdReadLock(t, dbFile)

			err := tt.save(ctx)

			var sqliteErr interface{ Code() int }
			if !errors.As(err, &sqliteErr) {
				t.Fatalf("save returned %v, want the SQLite error of the failed commit", err)
			}
			if sqliteErr.Code() != sqliteBusy {
				t.Errorf("save returned SQLite code %d, want %d (SQLITE_BUSY)", sqliteErr.Code(), sqliteBusy)
			}
		})
	}
}

func TestSaveReturnsNilWhenCommitSucceeds(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, _ := openDBWithoutBusyWait(t)

			err := tt.save(ctx)

			if err != nil {
				t.Errorf("save returned %v, want nil", err)
			}
		})
	}
}

func TestSaveLeavesNoRowsWhenCommitFails(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dbFile := openDBWithoutBusyWait(t)
			release := holdReadLock(t, dbFile)
			if err := tt.save(ctx); err == nil {
				t.Fatalf("save succeeded while another connection held a read lock, want a failed commit")
			}
			release()

			count, err := ctx.Count(tt.model, nil, nil)

			if err != nil {
				t.Fatalf("counting rows: %v", err)
			}
			if count != 0 {
				t.Errorf("found %d rows after the commit failed, want 0", count)
			}
		})
	}
}

func TestSaveSucceedsAfterFailedCommit(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dbFile := openDBWithoutBusyWait(t)
			release := holdReadLock(t, dbFile)
			if err := tt.save(ctx); err == nil {
				t.Fatalf("save succeeded while another connection held a read lock, want a failed commit")
			}
			release()

			err := tt.save(ctx)

			if err != nil {
				t.Errorf("save after the failed commit returned %v, want nil", err)
			}
		})
	}
}

func TestTruncateDeletesAllRows(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, _ := openDBWithoutBusyWait(t)
			if err := tt.save(ctx); err != nil {
				t.Fatalf("saving: %v", err)
			}

			err := ctx.Truncate(tt.model)

			if err != nil {
				t.Fatalf("Truncate returned %v, want nil", err)
			}
			count, err := ctx.Count(tt.model, nil, nil)
			if err != nil {
				t.Fatalf("counting rows: %v", err)
			}
			if count != 0 {
				t.Errorf("found %d rows after Truncate, want 0", count)
			}
		})
	}
}

func TestTruncateReturnsCommitError(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dbFile := openDBWithoutBusyWait(t)
			if err := tt.save(ctx); err != nil {
				t.Fatalf("saving: %v", err)
			}
			holdReadLock(t, dbFile)

			err := ctx.Truncate(tt.model)

			var sqliteErr interface{ Code() int }
			if !errors.As(err, &sqliteErr) {
				t.Fatalf("Truncate returned %v, want the SQLite error of the failed commit", err)
			}
			if sqliteErr.Code() != sqliteBusy {
				t.Errorf("Truncate returned SQLite code %d, want %d (SQLITE_BUSY)", sqliteErr.Code(), sqliteBusy)
			}
		})
	}
}

func TestTruncateKeepsRowsWhenCommitFails(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dbFile := openDBWithoutBusyWait(t)
			if err := tt.save(ctx); err != nil {
				t.Fatalf("saving: %v", err)
			}
			release := holdReadLock(t, dbFile)
			if err := ctx.Truncate(tt.model); err == nil {
				t.Fatalf("Truncate succeeded while another connection held a read lock, want a failed commit")
			}
			release()

			count, err := ctx.Count(tt.model, nil, nil)

			if err != nil {
				t.Fatalf("counting rows: %v", err)
			}
			if count != 1 {
				t.Errorf("found %d rows after the commit failed, want 1", count)
			}
		})
	}
}

func TestTruncateSucceedsAfterFailedCommit(t *testing.T) {
	for _, tt := range saveOneRecordCases() {
		t.Run(tt.name, func(t *testing.T) {
			ctx, dbFile := openDBWithoutBusyWait(t)
			if err := tt.save(ctx); err != nil {
				t.Fatalf("saving: %v", err)
			}
			release := holdReadLock(t, dbFile)
			if err := ctx.Truncate(tt.model); err == nil {
				t.Fatalf("Truncate succeeded while another connection held a read lock, want a failed commit")
			}
			release()

			err := ctx.Truncate(tt.model)

			if err != nil {
				t.Errorf("Truncate after the failed commit returned %v, want nil", err)
			}
		})
	}
}

func TestResetDeletesAllRows(t *testing.T) {
	ctx, _ := openDBWithoutBusyWait(t)
	saveOneRecordPerTable(t, ctx)

	err := ctx.Reset()

	if err != nil {
		t.Fatalf("Reset returned %v, want nil", err)
	}
	for _, tt := range saveOneRecordCases() {
		count, err := ctx.Count(tt.model, nil, nil)
		if err != nil {
			t.Fatalf("counting rows of %T: %v", tt.model, err)
		}
		if count != 0 {
			t.Errorf("found %d rows of %T after Reset, want 0", count, tt.model)
		}
	}
}

func TestResetReturnsCommitError(t *testing.T) {
	ctx, dbFile := openDBWithoutBusyWait(t)
	saveOneRecordPerTable(t, ctx)
	holdReadLock(t, dbFile)

	err := ctx.Reset()

	var sqliteErr interface{ Code() int }
	if !errors.As(err, &sqliteErr) {
		t.Fatalf("Reset returned %v, want the SQLite error of the failed commit", err)
	}
	if sqliteErr.Code() != sqliteBusy {
		t.Errorf("Reset returned SQLite code %d, want %d (SQLITE_BUSY)", sqliteErr.Code(), sqliteBusy)
	}
}

func TestResetTruncatesOtherTablesWhenOneFails(t *testing.T) {
	ctx, _ := openDBWithoutBusyWait(t)
	saveOneRecordPerTable(t, ctx)
	blockDeletes(t, ctx, "hashes")

	err := ctx.Reset()

	if err == nil {
		t.Fatalf("Reset succeeded while deletes from hashes were blocked, want an error")
	}
	for _, tt := range saveOneRecordCases() {
		if _, isHash := tt.model.(*Hash); isHash {
			continue
		}
		count, err := ctx.Count(tt.model, nil, nil)
		if err != nil {
			t.Fatalf("counting rows of %T: %v", tt.model, err)
		}
		if count != 0 {
			t.Errorf("found %d rows of %T after Reset, want 0", count, tt.model)
		}
	}
}

func TestResetReportsTheFailedTable(t *testing.T) {
	ctx, _ := openDBWithoutBusyWait(t)
	saveOneRecordPerTable(t, ctx)
	blockDeletes(t, ctx, "hashes")

	err := ctx.Reset()

	var resetErr *ResetError
	if !errors.As(err, &resetErr) {
		t.Fatalf("Reset returned %v, want a *ResetError", err)
	}
	if len(resetErr.Failures) != 1 {
		t.Fatalf("ResetError lists %d failures, want 1: %v", len(resetErr.Failures), resetErr)
	}
	failure := resetErr.Failures[0]
	if failure.Table != "hashes" {
		t.Errorf("ResetError lists table %q, want %q", failure.Table, "hashes")
	}
	var sqliteErr interface{ Code() int }
	if !errors.As(failure.Err, &sqliteErr) {
		t.Fatalf("failure of hashes holds %v, want the SQLite error of the blocked delete", failure.Err)
	}
	if sqliteErr.Code() != sqliteConstraintTrigger {
		t.Errorf("failure of hashes holds SQLite code %d, want %d (SQLITE_CONSTRAINT_TRIGGER)", sqliteErr.Code(), sqliteConstraintTrigger)
	}
}

func TestResetReportsEveryFailedTable(t *testing.T) {
	ctx, dbFile := openDBWithoutBusyWait(t)
	saveOneRecordPerTable(t, ctx)
	holdReadLock(t, dbFile)

	err := ctx.Reset()

	var resetErr *ResetError
	if !errors.As(err, &resetErr) {
		t.Fatalf("Reset returned %v, want a *ResetError", err)
	}
	var tables []string
	for _, failure := range resetErr.Failures {
		tables = append(tables, failure.Table)
	}
	want := []string{"archives", "archive_contents", "hashes", "mappings", "sessions", "sets", "set_hashes"}
	if !slices.Equal(tables, want) {
		t.Errorf("ResetError lists tables %v, want %v", tables, want)
	}
}

func TestResetErrorNamesEachFailedTable(t *testing.T) {
	resetErr := &ResetError{Failures: []TruncateFailure{
		{Table: "hashes", Err: errors.New("database is locked")},
		{Table: "sets", Err: errors.New("disk I/O error")},
	}}

	message := resetErr.Error()

	want := "truncating hashes: database is locked\ntruncating sets: disk I/O error"
	if message != want {
		t.Errorf("ResetError message is %q, want %q", message, want)
	}
}

func TestResetErrorUnwrapsEachTableError(t *testing.T) {
	errHashes := errors.New("database is locked")
	errSets := errors.New("disk I/O error")
	resetErr := &ResetError{Failures: []TruncateFailure{
		{Table: "hashes", Err: errHashes},
		{Table: "sets", Err: errSets},
	}}

	for _, cause := range []error{errHashes, errSets} {
		if !errors.Is(resetErr, cause) {
			t.Errorf("errors.Is(ResetError, %q) is false, want true", cause)
		}
	}
}

// Make every delete from table fail with SQLITE_CONSTRAINT_TRIGGER.
func blockDeletes(t *testing.T, ctx *DbContext, table string) {
	t.Helper()
	trigger := fmt.Sprintf("CREATE TRIGGER block_deletes_%[1]s BEFORE DELETE ON %[1]s BEGIN SELECT RAISE(ABORT, 'deletes blocked'); END", table)
	if err := ctx.db.Exec(trigger).Error; err != nil {
		t.Fatalf("blocking deletes from %s: %v", table, err)
	}
}

// Save one record in each table, through the cases of saveOneRecordCases.
func saveOneRecordPerTable(t *testing.T, ctx *DbContext) {
	t.Helper()
	for _, tt := range saveOneRecordCases() {
		if err := tt.save(ctx); err != nil {
			t.Fatalf("saving through %s: %v", tt.name, err)
		}
	}
}

type saveOneRecordCase struct {
	name  string
	model interface{}
	save  func(ctx *DbContext) error
}

// Return one case per Save function, each saving one record that an empty database doesn't hold yet.
func saveOneRecordCases() []saveOneRecordCase {
	archiveID := uuid.MustParse("0194d4fd-2ca9-7356-9c26-f289b32cdd9a")
	sessionID := uuid.MustParse("0194d651-0882-771e-ae5e-b179750127d0")
	setID := uuid.MustParse("0194d7e9-14f4-76b9-ab96-bb335dd97619")
	hashID := Bytes32{1}
	return []saveOneRecordCase{
		{"SaveArchives", &Archive{}, func(ctx *DbContext) error {
			return ctx.SaveArchives([]*Archive{NewArchive("backup")})
		}},
		{"SaveArchiveContents", &ArchiveContent{}, func(ctx *DbContext) error {
			return ctx.SaveArchiveContents([]*ArchiveContent{NewArchiveContent(archiveID, "docs", "readme", ".txt", hashID)})
		}},
		{"SaveHashes", &Hash{}, func(ctx *DbContext) error {
			return ctx.SaveHashes([]*Hash{{Sha256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}})
		}},
		{"SaveMappings", &Mapping{}, func(ctx *DbContext) error {
			return ctx.SaveMappings([]*Mapping{NewMapping(hashID, "docs", "readme", ".txt")})
		}},
		{"SaveSessions", &Session{}, func(ctx *DbContext) error {
			return ctx.SaveSessions([]*Session{NewSession(sessionID, time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC))})
		}},
		{"SaveSets", &Set{}, func(ctx *DbContext) error {
			return ctx.SaveSets([]*Set{NewSet("photos")})
		}},
		{"SaveSetHashes", &SetHash{}, func(ctx *DbContext) error {
			return ctx.SaveSetHashes([]*SetHash{NewSetHash(setID, hashID)})
		}},
	}
}

// Open a fresh database whose lock waits fail at once with SQLITE_BUSY instead of retrying.
func openDBWithoutBusyWait(t *testing.T) (*DbContext, string) {
	t.Helper()
	dbFile := filepath.Join(t.TempDir(), "unifiler.db")
	ctx, err := Connect(dbFile+"?_pragma=busy_timeout(0)", zerolog.Nop())
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() {
		if err := ctx.Disconnect(); err != nil {
			t.Errorf("disconnecting: %v", err)
		}
	})
	return ctx, dbFile
}

// Hold a shared lock on the database file until release is called or the test ends, so no other connection can commit a write meanwhile.
func holdReadLock(t *testing.T, dbFile string) (release func()) {
	t.Helper()
	reader, err := gorm.Open(sqlite.Open(dbFile), &gorm.Config{})
	if err != nil {
		t.Fatalf("opening reader: %v", err)
	}
	readerDB, err := reader.DB()
	if err != nil {
		t.Fatalf("getting reader connection: %v", err)
	}
	t.Cleanup(func() {
		if err := readerDB.Close(); err != nil {
			t.Errorf("closing reader: %v", err)
		}
	})
	tx := reader.Begin()
	if tx.Error != nil {
		t.Fatalf("beginning reader transaction: %v", tx.Error)
	}
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		if err := tx.Rollback().Error; err != nil {
			t.Errorf("rolling back reader transaction: %v", err)
		}
	}
	t.Cleanup(release)
	// A read inside a transaction keeps its shared lock until the transaction ends.
	var count int64
	if err := tx.Model(&Set{}).Count(&count).Error; err != nil {
		t.Fatalf("reading through reader: %v", err)
	}
	return release
}

func getTestDB(entity, function string) *DbContext {
	hasher := sha256.New()
	featSign := fmt.Sprintf("%s/%s/v%d", entity, function, SchemaVersion)
	hasher.Write([]byte(featSign))
	hashBuf := hasher.Sum(nil)
	hash := hex.EncodeToString(hashBuf[:])
	fileName := fmt.Sprintf("unifiler_%s.db", hash)
	tmpDir := opx.Ternary(
		multiarch.IsWindows(),
		os.Getenv("TEMP"),
		"/tmp",
	)
	dbFile := filepath.Join(tmpDir, fileName)
	ctx, err := Connect(dbFile, zerolog.Nop())
	if err != nil {
		panic(err)
	}
	return ctx
}
