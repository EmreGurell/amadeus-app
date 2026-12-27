package sessionlog

import (
	"context"
	"errors"
)

// ExpireLeasesForTest makes every lease be over now, as the clock of a machine
// that slept does. For tests of the worker; nothing in the gateway calls it.
func (s *Store) ExpireLeasesForTest(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("sessionlog: store is closed")
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE session_leases SET lease_until_ns = 1`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE command_inbox SET lease_until_ns = 1 WHERE status = 'running'`)
	return err
}
