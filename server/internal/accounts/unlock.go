package accounts

import (
	"context"
	"database/sql"
	"errors"
	"remote-control/server/internal/deviceunlock"
	"time"
)

const unlockSchema = `CREATE TABLE IF NOT EXISTS unlock_guard (
 device_id TEXT PRIMARY KEY REFERENCES device_security(device_id) ON DELETE CASCADE,
 mode TEXT NOT NULL DEFAULT 'connect' CHECK(mode IN ('connect','continuous')),
 boot TEXT NOT NULL DEFAULT '', block TEXT NOT NULL DEFAULT '',
 attempted_at TEXT NOT NULL DEFAULT '', last_result TEXT NOT NULL DEFAULT '')`

func (s *Store) UnlockPolicy(ctx context.Context, id string) (p deviceunlock.Policy, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT auto_unlock,unlock_strategy, updated_at,
 COALESCE(mode,'connect'),COALESCE(boot,''),COALESCE(block,'')
 FROM device_security LEFT JOIN unlock_guard USING(device_id) WHERE device_id=?`, id).
		Scan(&p.Enabled, &p.Strategy, &p.Version, &p.Mode, &p.Boot, &p.Block)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

func (s *Store) BindBoot(ctx context.Context, id, version, boot string) error {
	if boot == "" {
		return errors.New("unknown boot")
	}
	// Keep an unresolved attempt across both process and phone restarts.
	return one(s.db.ExecContext(ctx, `INSERT INTO unlock_guard(device_id,boot)
 SELECT device_id,? FROM device_security WHERE device_id=? AND updated_at=? AND auto_unlock=1
 ON CONFLICT(device_id) DO UPDATE SET
 block=CASE WHEN boot<>'' AND boot<>excluded.boot THEN 'boot_changed' ELSE block END,
 boot=excluded.boot WHERE block=''`, boot, id, version))
}

func one(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) ClaimPIN(ctx context.Context, id, version, boot string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err = one(tx.ExecContext(ctx, `UPDATE unlock_guard SET block='result_unknown',last_result='result_unknown',attempted_at=?
 WHERE device_id=? AND boot=? AND boot<>'' AND block=''`, stamp(), id, boot)); err != nil {
		return "", err
	}
	var pin string
	err = tx.QueryRowContext(ctx, `SELECT pin FROM device_security WHERE device_id=? AND updated_at=? AND auto_unlock=1 AND pin<>''`, id, version).Scan(&pin)
	if err != nil {
		return "", err
	}
	if !deviceunlock.ValidPIN(pin) {
		return "", errors.New("invalid configured PIN")
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	return pin, nil
}

// ReleaseUnused is only called before the first dispatch. Recovery and
// configuration edits invalidate the version, preventing a stale release.
func (s *Store) ReleaseUnused(ctx context.Context, id, version, boot string) error {
	return one(s.db.ExecContext(ctx, `UPDATE unlock_guard SET block='',last_result='',attempted_at=''
 WHERE device_id=? AND boot=? AND block='result_unknown' AND EXISTS
 (SELECT 1 FROM device_security WHERE device_id=? AND updated_at=?)`, id, boot, id, version))
}

func (s *Store) CompleteUnlock(ctx context.Context, id, version, boot string) error {
	return one(s.db.ExecContext(ctx, `UPDATE unlock_guard SET block='',last_result='unlocked'
 WHERE device_id=? AND boot=? AND block='result_unknown' AND EXISTS
 (SELECT 1 FROM device_security WHERE device_id=? AND updated_at=? AND auto_unlock=1)`, id, boot, id, version))
}

func stamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ChangeUnlockGuard invalidates in-flight policy snapshots. A mode change
// never clears an outstanding claim. Recovery is an explicit admin action.
func (s *Store) ChangeUnlockGuard(ctx context.Context, id, mode string, resume bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = one(tx.ExecContext(ctx, `UPDATE device_security SET updated_at=? WHERE device_id=? AND pin<>''`, stamp(), id)); err != nil {
		return err
	}
	if resume {
		err = one(tx.ExecContext(ctx, `UPDATE unlock_guard SET block='' WHERE device_id=? AND block<>''`, id))
	} else {
		err = one(tx.ExecContext(ctx, `INSERT INTO unlock_guard(device_id,mode) VALUES(?,?) ON CONFLICT(device_id) DO UPDATE SET mode=excluded.mode`, id, mode))
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
