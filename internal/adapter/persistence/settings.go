package persistence

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/domain/meeting"
)

// AppSettings reads the settings of an app without locking it.
func (s *Store) AppSettings(ctx context.Context, appID string) (meeting.AppSettings, error) {
	var out meeting.AppSettings
	err := s.q(ctx).QueryRow(ctx, `SELECT max_participants,max_invitations,settings_revision FROM parley_apps WHERE id=$1`, appID).
		Scan(&out.MaxParticipants, &out.MaxInvitations, &out.Revision)
	return out, mapErr(err)
}

// SaveAppSettings stores the settings and who changed them. Call it in a
// transaction that holds the app's lock.
func (s *Store) SaveAppSettings(ctx context.Context, appID, actor, via string, old, next meeting.AppSettings) error {
	if _, err := s.q(ctx).Exec(ctx, `UPDATE parley_apps SET max_participants=$2,max_invitations=$3,settings_revision=$4 WHERE id=$1`,
		appID, next.MaxParticipants, next.MaxInvitations, next.Revision); err != nil {
		return err
	}
	_, err := s.q(ctx).Exec(ctx, `INSERT INTO parley_setting_changes(app_id,revision,actor,old_participants,new_participants,old_invitations,new_invitations,via)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
		appID, next.Revision, actor, old.MaxParticipants, next.MaxParticipants, old.MaxInvitations, next.MaxInvitations, via)
	return err
}

// SettingsChanges lists the latest changes of an app's settings, newest first.
func (s *Store) SettingsChanges(ctx context.Context, appID string, limit int) ([]meeting.SettingsChange, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT revision,changed_at,actor,old_participants,new_participants,old_invitations,new_invitations,via
 FROM parley_setting_changes WHERE app_id=$1 ORDER BY revision DESC LIMIT $2`, appID, limit)
	if err != nil {
		return nil, err
	}
	changes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.SettingsChange])
	if err != nil {
		return nil, err
	}
	if changes == nil {
		changes = []meeting.SettingsChange{}
	}
	return changes, nil
}
