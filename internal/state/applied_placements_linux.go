package state

import (
	"context"
	"database/sql"

	"kedgr/internal/scope"
)

// AppliedPlacements reads the hosted environment's currently applied apps and summarizes each app's data and
// placement without opening an owning Store. A copy that moved away and was cleared, or a target copy still
// arriving, has none.
func AppliedPlacements(ctx context.Context, stateDir string, id scope.ID) (AppliedPlacementsReply, error) {
	reply := AppliedPlacementsReply{Apps: []AppliedPlacement{}}
	err := readHostedState(ctx, stateDir, id, func(tx *sql.Tx) error {
		h, ok, err := probeHandoffRow(ctx, tx, id.Environment)
		if err != nil {
			return err
		}
		if ok && (h.Phase == HandoffCleared || h.Phase == HandoffParked && h.Side == HandoffTarget) {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT a.app, r.manifest FROM applied a JOIN releases r ON r.id = a.release_id WHERE a.environment = ? ORDER BY a.app`, id.Environment)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var app string
			var raw []byte
			if err := rows.Scan(&app, &raw); err != nil {
				return err
			}
			item, err := summarizeAppliedPlacement(app, raw)
			if err != nil {
				return err
			}
			reply.Apps = append(reply.Apps, item)
		}
		return rows.Err()
	})
	return reply, err
}
