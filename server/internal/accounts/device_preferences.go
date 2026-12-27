package accounts

import (
	"context"
	"errors"
	"strings"
)

// ListIgnoredDevices returns the shared administrator display preferences.
func (s *Store) ListIgnoredDevices(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT device_id FROM device_preferences WHERE ignored=1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result[id] = true
	}
	return result, rows.Err()
}

func (s *Store) SetDeviceIgnored(ctx context.Context, deviceID string, ignored bool) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return errors.New("设备 ID 不能为空")
	}
	value := 0
	if ignored {
		value = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_preferences(device_id,ignored) VALUES(?,?) ON CONFLICT(device_id) DO UPDATE SET ignored=excluded.ignored`, deviceID, value)
	return err
}
