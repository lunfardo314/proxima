package snapshot_restore

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dgraph-io/badger/v4"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
	"github.com/lunfardo314/unitrie/common"
	"github.com/lunfardo314/unitrie/immutable"
)

const (
	trieCacheSize    = 10_000
	defaultBatchSize = 4_000
)

// RestoreStats holds statistics about the restore operation
type RestoreStats struct {
	TotalRecords    int
	TxCount         int
	UTXOCount       int
	ChainCount      int
	AccountsCount   int
	Duration        time.Duration
	LedgerConstants *txbuildercore.Constants // constants from restored snapshot
}

// RestoreOptions configures the restore operation
type RestoreOptions struct {
	BatchSize int
	Console   io.Writer // optional output for progress
}

// DefaultRestoreOptions returns sensible defaults
func DefaultRestoreOptions() RestoreOptions {
	return RestoreOptions{
		BatchSize: defaultBatchSize,
		Console:   io.Discard,
	}
}

// CheckPermissions verifies the process can perform cleanup operations
func CheckPermissions(dbPath string, snapshotPath string) error {
	// Check snapshot is readable
	if _, err := os.Stat(snapshotPath); err != nil {
		return fmt.Errorf("cannot access snapshot file %s: %w", snapshotPath, err)
	}

	// Check we can write to db parent directory
	parentDir := "."
	if dbPath != "" {
		parentDir = dbPath
	}

	// Try to create a test file
	testFile := parentDir + "/.write_test"
	f, err := os.Create(testFile)
	if err != nil {
		return fmt.Errorf("cannot write to directory %s: %w", parentDir, err)
	}
	_ = f.Close()
	_ = os.Remove(testFile)

	return nil
}

// DeleteDatabase removes the multistate database directory
func DeleteDatabase(dbPath string) error {
	if dbPath == "" {
		dbPath = global.MultiStateDBName
	}

	// Check if exists
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return nil // already gone
	}

	return os.RemoveAll(dbPath)
}

// RestoreKeepingOld restores the multistate database from the snapshot with the existing database, if
// any, set aside: it is deleted only once the restored state is verified, and put back if the restore
// fails. Both take disk space meanwhile.
func RestoreKeepingOld(snapshotFile string, opts RestoreOptions) (*RestoreStats, error) {
	aside := global.MultiStateDBName + ".old"
	hasOld := false
	if _, err := os.Stat(global.MultiStateDBName); err == nil {
		// one left by a restore the process did not survive
		if err = os.RemoveAll(aside); err != nil {
			return nil, fmt.Errorf("failed to delete %s: %w", aside, err)
		}
		if err = os.Rename(global.MultiStateDBName, aside); err != nil {
			return nil, fmt.Errorf("failed to set the database aside: %w", err)
		}
		hasOld = true
	}
	stats, err := RestoreFromSnapshot(snapshotFile, opts)
	if err != nil && hasOld {
		if errBack := DeleteDatabase(global.MultiStateDBName); errBack != nil {
			return nil, fmt.Errorf("%w; the previous database is kept in %s: %v", err, aside, errBack)
		}
		if errBack := os.Rename(aside, global.MultiStateDBName); errBack != nil {
			return nil, fmt.Errorf("%w; the previous database is kept in %s: %v", err, aside, errBack)
		}
	}
	if err != nil {
		return nil, err
	}
	if err = os.RemoveAll(aside); err != nil {
		return nil, fmt.Errorf("failed to delete %s: %w", aside, err)
	}
	return stats, nil
}

// GetDirectorySize returns the total size of a directory in bytes
func GetDirectorySize(path string) (int64, error) {
	var size int64
	err := filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			size += info.Size()
		}
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	return size, nil
}

// FormatBytes formats bytes as human-readable string (KB, MB, GB)
func FormatBytes(bytes int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)
	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.2f GB", float64(bytes)/float64(GB))
	case bytes >= MB:
		return fmt.Sprintf("%.2f MB", float64(bytes)/float64(MB))
	case bytes >= KB:
		return fmt.Sprintf("%.2f KB", float64(bytes)/float64(KB))
	default:
		return fmt.Sprintf("%d bytes", bytes)
	}
}

// openDBReadOnly opens the multistate DB for inspection before the node starts. It falls back to a
// read-write open, safe because nothing else holds the DB at this stage, in two cases where a
// healthy DB would otherwise be taken for a corrupted one: badger refuses read-only mode on Windows,
// and refuses it for a DB whose memtable log was not flushed (ErrTruncateNeeded), as after any
// unclean exit. The read-write open replays that log and the close flushes it. Badger wraps
// errors without %w outside its debug mode, so ErrTruncateNeeded is recognised by its message.
func openDBReadOnly(dbPath string) (*badger.DB, error) {
	db, err := badger_adaptor.OpenBadgerDB(dbPath, badger.DefaultOptions(dbPath).WithReadOnly(true))
	if errors.Is(err, badger.ErrWindowsNotSupported) ||
		(err != nil && strings.Contains(err.Error(), badger.ErrTruncateNeeded.Error())) {
		db, err = badger_adaptor.OpenBadgerDB(dbPath, badger.DefaultOptions(dbPath))
	}
	return db, err
}

// CheckAndDeleteCorruptedDB checks if the database exists and has a restore-in-progress marker.
// If so, it deletes the corrupted database. Returns true if DB was deleted or doesn't exist.
func CheckAndDeleteCorruptedDB(dbPath string, console io.Writer) (bool, error) {
	if console == nil {
		console = io.Discard
	}

	// Check if database directory exists
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		fmt.Fprintf(console, "Database does not exist, will create fresh\n")
		return true, nil
	}

	// Try to open the database to check restore-in-progress flag
	stateDb, err := openDBReadOnly(dbPath)
	if err != nil && strings.Contains(err.Error(), syscall.EMFILE.Error()) {
		// not a corruption: the limit of open files of the process is too low for the DB
		return false, fmt.Errorf("cannot open database: %w", err)
	}
	if err != nil {
		// Cannot open DB - likely corrupted, delete it
		fmt.Fprintf(console, "Cannot open database (possibly corrupted): %v, deleting...\n", err)
		if err := os.RemoveAll(dbPath); err != nil {
			return false, fmt.Errorf("failed to delete corrupted database: %w", err)
		}
		return true, nil
	}

	stateStore := badger_adaptor.New(stateDb)
	restoreInProgress := multistate.IsRestoreInProgress(stateStore)
	_ = stateStore.Close()

	if restoreInProgress {
		fmt.Fprintf(console, "Previous restore was interrupted, deleting corrupted database...\n")
		if err := os.RemoveAll(dbPath); err != nil {
			return false, fmt.Errorf("failed to delete corrupted database: %w", err)
		}
		return true, nil
	}

	return false, nil
}

// RestoreFromSnapshot restores the multistate database from a snapshot file
// This is the core restore logic extracted from proxi/snapshot_cmd/restore.go
// Note: Caller should ensure DB is deleted/absent before calling (use CheckAndDeleteCorruptedDB)
func RestoreFromSnapshot(snapshotPath string, opts RestoreOptions) (*RestoreStats, error) {
	if opts.BatchSize <= 0 {
		opts.BatchSize = defaultBatchSize
	}
	if opts.Console == nil {
		opts.Console = io.Discard
	}

	// Open snapshot file stream
	kvStream, err := multistate.OpenSnapshotFileStream(snapshotPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open snapshot file: %w", err)
	}
	defer kvStream.Close()

	fmt.Fprintf(opts.Console, "Restoring from snapshot: %s\n", snapshotPath)
	fmt.Fprintf(opts.Console, "Format version: %s\n", kvStream.Header.Version)
	fmt.Fprintf(opts.Console, "Branch ID: %s\n", kvStream.BranchID.String())
	fmt.Fprintf(opts.Console, "Upgrade libraries: %d\n", len(kvStream.UpgradeLibraries))

	// Get ledger identity from slot 0 library
	constants, err := kvStream.GetLedgerConstants()
	if err != nil {
		return nil, fmt.Errorf("failed to get ledger constants from snapshot: %w", err)
	}
	ledgerIdentity := ledger.NewLedgerIdentity(constants.GenesisTimeUnix, constants.Description)
	fmt.Fprintf(opts.Console, "Ledger identity: genesis=%d, description=%q\n",
		ledgerIdentity.GenesisTimeUnix, ledgerIdentity.Description)

	start := time.Now()

	// Create fresh database
	stateDb := badger_adaptor.MustCreateOrOpenBadgerDB(
		global.MultiStateDBName,
		badger.DefaultOptions(global.MultiStateDBName),
	)
	stateStore := badger_adaptor.New(stateDb)
	defer func() { _ = stateStore.Close() }()

	// Mark restore as in progress (will be cleared on successful completion)
	initBatch := stateStore.BatchedWriter()
	multistate.WriteRestoreInProgressRecord(initBatch)
	if err = initBatch.Commit(); err != nil {
		return nil, fmt.Errorf("failed to write restore-in-progress marker: %w", err)
	}

	// Store all upgrade libraries in DB partition
	for _, entry := range kvStream.UpgradeLibraries {
		err = multistate.WriteUpgradeLibrary(stateStore, entry.Slot, entry.LibraryJSON)
		if err != nil {
			return nil, fmt.Errorf("failed to write library for slot %d: %w", entry.Slot, err)
		}
		fmt.Fprintf(opts.Console, "  - wrote upgrade library slot %d: %d bytes\n", entry.Slot, len(entry.LibraryJSON))
	}

	// Initialize empty root with minimal ledger identity
	emptyRoot, err := multistate.WriteEmptyRootWithLedgerIdentity(ledgerIdentity, stateStore)
	if err != nil {
		return nil, fmt.Errorf("failed to commit empty root: %w", err)
	}

	// Create updatable trie
	trieUpdatable, err := immutable.NewTrieUpdatable(ledger.CommitmentModel, stateStore, emptyRoot, trieCacheSize)
	if err != nil {
		return nil, fmt.Errorf("failed to create trie: %w", err)
	}

	var batch common.KVBatchedWriter
	var inBatch int
	var lastRoot common.VCommitment

	stats := &RestoreStats{}

	// Process all KV pairs from snapshot
	for pair := range kvStream.InChan {
		// the file may come from another node: a read error or an empty key ends the restore
		if pair.Err != nil {
			return nil, fmt.Errorf("reading snapshot: %w", pair.Err)
		}
		// the trie refuses keys outside its bounds by a panic: a file from another node gets an error
		if len(pair.Key) < ledger.CommitmentModel.MinKeyLength() || len(pair.Key) > immutable.MaxKeyLength {
			return nil, fmt.Errorf("snapshot record with a %d-byte key, outside %d..%d",
				len(pair.Key), ledger.CommitmentModel.MinKeyLength(), immutable.MaxKeyLength)
		}
		if util.IsNil(batch) {
			batch = stateStore.BatchedWriter()
		}

		already := trieUpdatable.Update(pair.Key, pair.Value)
		if already {
			return nil, fmt.Errorf("repeating key %s", hex.EncodeToString(pair.Key))
		}
		inBatch++
		stats.TotalRecords++

		// Count by type
		switch pair.Key[0] {
		case multistate.TriePartitionLedgerState:
			if len(pair.Key[1:]) == base.TransactionIDLength {
				stats.TxCount++
			}
			if len(pair.Key[1:]) == base.OutputIDLength {
				stats.UTXOCount++
			}
		case multistate.TriePartitionControllers:
			stats.AccountsCount++
		case multistate.TriePartitionChainID:
			stats.ChainCount++
		}

		// Commit batch if full
		if inBatch == opts.BatchSize {
			lastRoot = trieUpdatable.Commit(batch)
			if err = batch.Commit(); err != nil {
				return nil, fmt.Errorf("failed to commit batch: %w", err)
			}
			inBatch = 0
			batch = nil
			trieUpdatable, err = immutable.NewTrieUpdatable(ledger.CommitmentModel, stateStore, lastRoot, trieCacheSize)
			if err != nil {
				return nil, fmt.Errorf("failed to create trie after batch: %w", err)
			}
			fmt.Fprintf(opts.Console, "Committed %d records...\n", stats.TotalRecords)
		}
	}

	// Commit remaining records
	if !util.IsNil(batch) {
		lastRoot = trieUpdatable.Commit(batch)
		if err = batch.Commit(); err != nil {
			return nil, fmt.Errorf("failed to commit final batch: %w", err)
		}
	}

	// The state must match the root record before the restore counts as complete: a mismatch leaves
	// the marker set, so the next start discards the database instead of opening it.
	if util.IsNil(lastRoot) || !ledger.CommitmentModel.EqualCommitments(lastRoot, kvStream.RootRecord.Root) {
		return nil, fmt.Errorf("inconsistency: final root %v != expected root %s", lastRoot, kvStream.RootRecord.Root.String())
	}

	// Write metadata records and clear restore-in-progress marker
	batch = stateStore.BatchedWriter()
	multistate.WriteLatestSlotRecord(batch, kvStream.BranchID.Slot())
	multistate.WriteEarliestSlotRecord(batch, kvStream.BranchID.Slot())
	multistate.WriteRootRecord(batch, kvStream.BranchID, kvStream.RootRecord)
	multistate.DeleteRestoreInProgressRecord(batch) // Clear marker - restore is complete

	if err = batch.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit metadata: %w", err)
	}

	stats.Duration = time.Since(start)
	stats.LedgerConstants, err = kvStream.GetLedgerConstants()
	if err != nil {
		return nil, fmt.Errorf("failed to get ledger constants: %w", err)
	}
	fmt.Fprintf(opts.Console, "Restore complete: %d records in %v\n", stats.TotalRecords, stats.Duration)

	return stats, nil
}

// FindLatestSnapshot finds the most recent snapshot file in the given directory.
// Uses "." (current working directory) if directory is empty.
func FindLatestSnapshot(directory string) (string, error) {
	if directory == "" {
		directory = "."
	}

	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", fmt.Errorf("cannot read snapshot directory %s: %w", directory, err)
	}

	var latestFile string
	var latestTime time.Time

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if len(name) < 9 || name[len(name)-9:] != ".snapshot" {
			continue
		}
		// Skip temporary snapshot files that are still being written
		if len(name) >= 7 && name[:7] == "__tmp__" {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		if info.ModTime().After(latestTime) {
			latestTime = info.ModTime()
			latestFile = directory + "/" + name
		}
	}

	if latestFile == "" {
		return "", fmt.Errorf("no snapshot files found in %s", directory)
	}

	return latestFile, nil
}

// FindLatestSnapshotInDirs searches for the latest snapshot across multiple directories.
// Directories are searched in order. Returns the most recent snapshot file found.
// This is useful for genesis bootstrap where snapshot may be in working dir or snapshot dir.
func FindLatestSnapshotInDirs(directories ...string) (string, error) {
	var latestFile string
	var latestTime time.Time

	for _, directory := range directories {
		if directory == "" {
			continue
		}

		entries, err := os.ReadDir(directory)
		if err != nil {
			// Directory doesn't exist or can't be read - skip it
			continue
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if len(name) < 9 || name[len(name)-9:] != ".snapshot" {
				continue
			}
			// Skip temporary snapshot files that are still being written
			if len(name) >= 7 && name[:7] == "__tmp__" {
				continue
			}

			info, err := entry.Info()
			if err != nil {
				continue
			}

			if info.ModTime().After(latestTime) {
				latestTime = info.ModTime()
				latestFile = filepath.Join(directory, name)
			}
		}
	}

	if latestFile == "" {
		return "", fmt.Errorf("no snapshot files found in directories: %v", directories)
	}

	return latestFile, nil
}

// ValidateSnapshot checks if a snapshot is compatible with the current ledger
func ValidateSnapshot(snapshotPath string) error {
	kvStream, err := multistate.OpenSnapshotFileStream(snapshotPath)
	if err != nil {
		return fmt.Errorf("cannot open snapshot: %w", err)
	}
	defer kvStream.Close()

	// Get constants from snapshot's slot 0 library
	constants, err := kvStream.GetLedgerConstants()
	if err != nil {
		return fmt.Errorf("cannot get ledger constants from snapshot: %w", err)
	}

	// Check ledger hash matches (both are [32]byte)
	if ledger.L(0).Hash != constants.Hash {
		return fmt.Errorf("snapshot ledger hash mismatch: snapshot is from a different network")
	}

	return nil
}

// GetLatestUpgradeSlotFromSnapshot returns the highest upgrade slot in the snapshot.
// Returns the slot and true if upgrades exist, 0 and false otherwise.
func GetLatestUpgradeSlotFromSnapshot(snapshotPath string) (uint32, bool, error) {
	kvStream, err := multistate.OpenSnapshotFileStream(snapshotPath)
	if err != nil {
		return 0, false, fmt.Errorf("cannot open snapshot: %w", err)
	}
	defer kvStream.Close()

	if len(kvStream.UpgradeLibraries) == 0 {
		return 0, false, nil
	}

	var maxSlot uint32
	for _, entry := range kvStream.UpgradeLibraries {
		if entry.Slot > maxSlot {
			maxSlot = entry.Slot
		}
	}
	return maxSlot, true, nil
}

// GetLatestUpgradeSlotFromDB returns the highest upgrade slot in the database.
// Returns the slot and true if DB exists and has upgrades, 0 and false otherwise.
func GetLatestUpgradeSlotFromDB(dbPath string) (uint32, bool, error) {
	// Check if database exists
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return 0, false, nil
	}

	// Try to open read-only
	stateDb, err := openDBReadOnly(dbPath)
	if err != nil {
		return 0, false, fmt.Errorf("cannot open database: %w", err)
	}
	defer stateDb.Close()

	stateStore := badger_adaptor.New(stateDb)
	latestSlot, found := multistate.GetLatestUpgradeSlot(stateStore)
	return latestSlot, found, nil
}

// CopyFile copies a file from src to dst
func CopyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("cannot open source file %s: %w", src, err)
	}
	defer srcFile.Close()

	// Skip if source and destination are the same
	srcAbs, _ := filepath.Abs(src)
	dstAbs, _ := filepath.Abs(dst)
	if srcAbs == dstAbs {
		return nil
	}

	dstFile, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("cannot create destination file %s: %w", dst, err)
	}
	defer dstFile.Close()

	if _, err = io.Copy(dstFile, srcFile); err != nil {
		return fmt.Errorf("cannot copy file: %w", err)
	}

	return nil
}
