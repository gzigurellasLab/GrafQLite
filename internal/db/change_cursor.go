package db

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const (
	captureDisabled   = "Neo.DatabaseError.ChangeDataCapture.Disabled"
	scanFailure       = "Neo.DatabaseError.ChangeDataCapture.ScanFailure"
	invalidIdentifier = "Neo.ClientError.ChangeDataCapture.InvalidIdentifier"
	futureIdentifier  = "Neo.TransientError.ChangeDataCapture.FutureIdentifier"
)

func captureError(code, status string, args ...any) error {
	described := gqlstatus.New(status, args...)
	return NewCommandError(code, described.Message, described)
}

// wholeTransaction is the sequence of a cursor that is after every change of
// its transaction.
const wholeTransaction = -1

// changeCursor is a place among the captured changes of a database: after one
// change of a transaction, or after the whole transaction.
type changeCursor struct {
	database, epoch string
	lsn             uint64
	sequence        int64
}

// String writes the cursor as the change identifier that programs get.
func (c changeCursor) String() string {
	text := c.database + ":" + c.epoch + ":" + strconv.FormatUint(c.lsn, 10)
	if c.sequence != wholeTransaction {
		text += ":" + strconv.FormatInt(c.sequence, 10)
	}
	return base64.RawURLEncoding.EncodeToString([]byte(text))
}

func parseChangeCursor(text string) (changeCursor, error) {
	invalid := captureError(invalidIdentifier, "52N26", text)
	decoded, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return changeCursor{}, invalid
	}
	parts := strings.Split(string(decoded), ":")
	if len(parts) != 3 && len(parts) != 4 || parts[0] == "" || parts[1] == "" {
		return changeCursor{}, invalid
	}
	cursor := changeCursor{database: parts[0], epoch: parts[1], sequence: wholeTransaction}
	if cursor.lsn, err = strconv.ParseUint(parts[2], 10, 64); err != nil {
		return changeCursor{}, invalid
	}
	if len(parts) == 4 {
		if cursor.sequence, err = strconv.ParseInt(parts[3], 10, 64); err != nil || cursor.sequence < 0 {
			return changeCursor{}, invalid
		}
	}
	return cursor, nil
}

// includes tells whether the change is the one of the cursor or an earlier one.
func (c changeCursor) includes(lsn uint64, sequence int64) bool {
	return lsn < c.lsn || lsn == c.lsn && (c.sequence == wholeTransaction || sequence <= c.sequence)
}
