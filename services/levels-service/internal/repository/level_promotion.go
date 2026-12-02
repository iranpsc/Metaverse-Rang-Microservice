package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	pb "metarang/shared/pb/levels"
	"metarang/shared/pkg/unseenevents"
)

type AwardPromotionPrize func(context.Context, *pb.LevelPrize, float64) (unseenevents.Reward, error)

// PromoteLevels serializes assignments with the admin panel on the citizen row.
// The reward callback must use retry-safe wallet operations.
func (r *LevelRepository) PromoteLevels(ctx context.Context, userID uint64, calculatedScore int32, award AwardPromotionPrize) (uint64, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	var score int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(score, ?) FROM users WHERE id = ? FOR UPDATE", calculatedScore, userID).Scan(&score); err != nil {
		return 0, err
	}

	var previous *unseenevents.Level
	var threshold int64 = -1
	var current unseenevents.Level
	err = tx.QueryRowContext(ctx, `
		SELECT l.id, l.name, CAST(l.score AS UNSIGNED)
		FROM level_user lu JOIN levels l ON l.id = lu.level_id
		WHERE lu.user_id = ? ORDER BY CAST(l.score AS UNSIGNED) DESC, l.id LIMIT 1`, userID).
		Scan(&current.ID, &current.Name, &threshold)
	if err == nil {
		previous = &current
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	levels, err := qualifyingLevels(ctx, tx, score, threshold)
	if err != nil {
		return 0, err
	}

	var latestID uint64
	var assigned []uint64
	occurredAt := time.Now()
	for _, level := range levels {
		if level.threshold <= threshold {
			continue
		}
		event := unseenevents.Promotion{PreviousLevel: previous, NewLevel: level.Level}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO level_user (user_id, level_id, created_at, updated_at)
			VALUES (?, ?, NOW(), NOW())`, userID, level.ID); err != nil {
			return 0, err
		}
		if err := unseenevents.Insert(ctx, tx, userID, unseenevents.LevelUp, level.ID, occurredAt, event); err != nil {
			return 0, err
		}

		latestID, threshold = level.ID, level.threshold
		previous = &level.Level
		assigned = append(assigned, level.ID)
	}

	// Stage every assignment and queue insert before touching wallets.
	for _, levelID := range assigned {
		if err := r.confirmPromotionReward(ctx, tx, userID, levelID, award); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return latestID, nil
}

type qualifyingLevel struct {
	unseenevents.Level
	threshold int64
}

func qualifyingLevels(ctx context.Context, tx *sql.Tx, score, threshold int64) ([]qualifyingLevel, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, CAST(score AS UNSIGNED) AS threshold
		FROM levels
		WHERE CAST(score AS SIGNED) > ? AND CAST(score AS SIGNED) <= ?
		ORDER BY threshold, id`, threshold, score)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var levels []qualifyingLevel
	for rows.Next() {
		var level qualifyingLevel
		if err := rows.Scan(&level.ID, &level.Name, &level.threshold); err != nil {
			return nil, err
		}
		levels = append(levels, level)
	}
	return levels, rows.Err()
}

func (r *LevelRepository) confirmPromotionReward(ctx context.Context, tx *sql.Tx, userID, levelID uint64, award AwardPromotionPrize) error {
	prize, err := r.getLevelPrize(ctx, tx, levelID)
	if err != nil || prize == nil {
		return err
	}
	received, err := hasUserReceivedPrize(ctx, tx, userID, prize.Id)
	if err != nil || received {
		return err
	}
	// A missing or invalid configured rate uses the service's existing default.
	pscRate, _ := getVariableRate(ctx, tx, "psc")
	reward, err := award(ctx, prize, pscRate)
	if err != nil {
		return err
	}
	if err := recordReceivedPrize(ctx, tx, userID, prize.Id); err != nil {
		return err
	}
	return unseenevents.ConfirmPromotionReward(ctx, tx, userID, levelID, reward)
}
