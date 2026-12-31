#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
cd "$ROOT"

# This is the executable format-compatibility matrix. Each row names a
# fixture-backed behavior; an unlisted format transition is not implied.
go test ./internal/storage -count=1 -run 'Test(SingleFileV1MigratesToCurrentVersion|SingleFileV2MigratesToCurrentVersion|SingleFileFutureVersionFailsClosed|V1SnapshotMigratesToV2OnOpen|V1SnapshotMigrationFailureLeavesSourceUntouched|V1SnapshotMigrationPostRenameFailureLeavesValidV2|NativeBackupArchiveRoundTrip|VersionedNativeBackupFixtureRestores|NativeBackupArchiveRestoresLegacyNativeV1|BackupArchivesPublishFromUniqueStages|CreateBackupArchiveStageFailure|WriteBackupArchiveWriteFailureDoesNotPublishOrTouchTempSentinel|RestoreArchiveRejectsUnsafePaths|RestoreArchiveCleansStagingOnExtractionFailure|ArchiveOperationsRefuseExistingDestinations|RestoreArchiveRejectsUnsupportedVersionsWithoutOutput|RestoreArchiveRejectsManifestMismatch)$'
go test ./internal/db -count=1 -run 'Test(LegacySchemaCatalogsMigrateToVersionedEnvelope|FutureSchemaCatalogVersionFailsClosed|MigrateSingleFileSchemaAppliesDDLAndKeepsBackup|MigrateSingleFileSchemaFailureLeavesSourceUntouched|MigrateSingleFileSchemaRejectsDataWrites|RestoreSingleFileRoundTrip|DatabasesOfReleasedVersions)$'
go test ./internal/boltserver -count=1 -run '^TestServerDirectoryOfReleasedVersion$'

echo "version compatibility matrix: PASS"
