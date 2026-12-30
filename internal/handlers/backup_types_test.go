package handlers

import "github.com/evbogdanov/finforme/internal/backup"

type backupImportID = backup.ImportID
type backupData = backup.Data
type backupAccount = backup.Account
type backupTransaction = backup.Transaction
type backupSplit = backup.Split
type backupRestoreResult = backup.RestoreResult
type backupCommodity = backup.Commodity
type backupReconciliation = backup.Reconciliation

const backupFormat = backup.Format
const backupFormatVersion = backup.FormatVersion

var parseBackupTime = backup.ParseTime
var normalizeSplitValue = backup.NormalizeSplitValue
var normalizeBackupMode = backup.NormalizeMode
